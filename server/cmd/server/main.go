// Command server - headless-сервер Inspired Kingdoms (MVP-0).
// Процесс грузит конфиги, восстанавливает снапшот и крутит цикл актора
// симуляции: команды клиентов и события планировщика по таймеру ближайшего
// события (тика нет), периодически сохраняет состояние.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"inspiredtk/server/internal/config"
	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/persistence"
	"inspiredtk/server/internal/sim"
	"inspiredtk/server/internal/transport"
)

// main is the entry point for the game server.
func main() {
	configsDir := flag.String("configs", "configs", "каталог с файлами конфигов")
	flag.Parse()
	logger := log.New(os.Stdout, "inspiredtk ", log.LstdFlags)

	cfg, err := config.Load(*configsDir)
	if err != nil {
		logger.Fatalf("configs: %v", err)
	}

	events, err := persistence.OpenEventLog(cfg.World.EventLogPath)
	if err != nil {
		logger.Fatalf("event log: %v", err)
	}
	defer func() {
		if err := events.Close(); err != nil {
			logger.Printf("close event log: %v", err)
		}
	}()

	snap, err := persistence.LoadSnapshot(cfg.World.SnapshotPath)
	if err != nil {
		logger.Fatalf("snapshot: %v", err)
	}
	var world *domain.World
	if snap != nil {
		world = snap.World
		logger.Printf("snapshot restored: server time %d, %d scheduled events", snap.ServerTimeUnix, len(world.Events))
	} else {
		world = sim.NewWorld(cfg, time.Now().Unix())
		logger.Printf("new world generated: %dx%d, %d barbarian camps", world.MapSize, world.MapSize, len(world.Camps))
	}
	engine := sim.NewEngine(cfg, world, events)

	// Догон после простоя сервера: все просроченные события применяются по
	// порядку (fire_at, seq) до приёма соединений.
	if n := engine.Advance(time.Now().Unix()); n > 0 {
		logger.Printf("scheduler: caught up %d overdue events", n)
	}

	// Сетевой край: у каждого соединения свои горутины чтения и записи;
	// события сессий разбирает цикл ниже, реестр сессий принадлежит ему.
	wsServer := transport.NewServer()
	hub := transport.NewHub()

	// Setup HTTP routes
	http.HandleFunc("/ws", wsServer.HandleWebSocket)

	// Start HTTP server in goroutine
	go func() {
		logger.Printf("WebSocket server starting on :8080")
		if err := http.ListenAndServe(":8080", nil); err != nil {
			logger.Fatalf("WebSocket server failed: %v", err)
		}
	}()

	save := func() {
		s := persistence.NewSnapshot(engine.World, time.Now().Unix())
		if err := persistence.SaveSnapshot(cfg.World.SnapshotPath, s); err != nil {
			logger.Printf("snapshot save: %v", err)
		}
	}

	// Таймер планировщика: взводится на ближайшее событие кучи. Пока событий
	// нет, wakeC равен nil и цикл по нему не просыпается.
	wake := time.NewTimer(time.Hour)
	defer wake.Stop()
	var wakeC <-chan time.Time
	rearm := func() {
		wake.Stop()
		wakeC = nil
		if next, ok := engine.NextEventUnix(); ok {
			wake.Reset(max(time.Until(time.Unix(next, 0)), 0))
			wakeC = wake.C
		}
	}
	rearm()

	// Адресная рассылка: после обработки событий и команд каждый помеченный
	// онлайн-игрок получает своё состояние. Периодической рассылки нет.
	flush := func() {
		now := time.Now().Unix()
		for _, playerID := range engine.ChangedPlayers(now) {
			if hub.Online(playerID) {
				hub.SendState(playerID, engine.PlayerState(playerID, now))
			}
		}
	}

	snapTick := time.NewTicker(time.Duration(cfg.World.SnapshotIntervalSeconds) * time.Second)
	defer snapTick.Stop()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)

	logger.Printf("started: event scheduler, snapshot every %ds", cfg.World.SnapshotIntervalSeconds)
	for {
		select {
		case <-wakeC:
			engine.Advance(time.Now().Unix())
			flush()
			rearm()
		case ev := <-wsServer.Events():
			switch ev.Kind {
			case transport.EventJoin:
				now := time.Now().Unix()
				engine.Advance(now)
				// В debugMode незнакомый игрок создаётся при входе.
				info, err := engine.JoinPlayer(ev.Session.PlayerID, now)
				if err != nil {
					logger.Printf("session %d: join player %q: %v", ev.Session.ID, ev.Session.PlayerID, err)
					ev.Session.SendAndClose(transport.EncodeError(transport.CodeJoinFailed, fmt.Sprintf("join: %v", err)))
					flush()
					break
				}
				// Изменения до входа уходят уже подключённым; новой сессии
				// состояние отправляется отдельно после hello.
				flush()
				hub.Add(ev.Session)
				hub.Send(ev.Session, transport.MessageTypeHello, info)
				ev.Session.SendState(engine.PlayerState(info.PlayerID, now))
				rearm()
			case transport.EventLeave:
				hub.Remove(ev.Session)
			case transport.EventCommand:
				// Команда вынута из очереди: место игрока в лимите очереди свободно.
				ev.Taken()
				cmd := ev.Command
				// Инвариант: перед командой применены все события с fire_at <= now.
				engine.Advance(time.Now().Unix())
				// Ответ (ack, ошибка или данные) с cmd_id - только отправителю;
				// ответ меняющей мир команды запоминается для повторов cmd_id.
				replyType, reply, err := executeCommand(engine, ev.Session.PlayerID, cmd)
				switch {
				case err != nil:
					logger.Printf("session %d: command %s failed: %v", ev.Session.ID, cmd.Name, err)
					ev.Reply(transport.EncodeCommandError(cmd.ID, transport.CodeCommandFailed,
						fmt.Sprintf("command %s: %v", cmd.Name, err)), !readOnlyCommands[cmd.Name])
				case readOnlyCommands[cmd.Name]:
					// Данные - снимок; сериализует их горутина записи сессии.
					ev.ReplyLater(replyType, reply)
				default:
					ev.Reply(transport.EncodeReply(replyType, cmd.ID, reply), true)
				}
				flush()
				// Команда могла поставить событие раньше прежнего ближайшего
				// (или сдвинуть время в debug-режиме).
				rearm()
			}
		case <-snapTick.C:
			save()
		case <-sig:
			save()
			logger.Printf("stopped, final snapshot saved")
			return
		}
	}
}

// readOnlyCommands - команды, которые только читают мир: их ответ не
// запоминается (он большой), повтор cmd_id выполняет их заново.
var readOnlyCommands = map[string]bool{"get_map": true}

// executeCommand routes a queued client command to the engine on behalf of
// the session's player. Engine is not thread-safe, so this is called only
// from the main loop.
//
// Returns: тип и данные ответа отправителю (ack без данных, если команде
// нечего вернуть) или ошибку команды.
func executeCommand(e *sim.Engine, playerID string, cmd transport.Command) (transport.MessageType, interface{}, error) {
	if cmd.Name == "get_map" {
		area, err := mapArea(e, cmd.Data)
		return transport.MessageTypeMap, area, err
	}
	return transport.MessageTypeAck, nil, mutateCommand(e, playerID, cmd)
}

// mapArea разбирает data команды get_map {x1, y1, x2, y2}.
func mapArea(e *sim.Engine, data map[string]interface{}) (*sim.MapArea, error) {
	var corners [4]int
	for i, name := range []string{"x1", "y1", "x2", "y2"} {
		n, ok := toInt64(data[name])
		if !ok {
			return nil, fmt.Errorf("missing or invalid %s parameter", name)
		}
		corners[i] = int(n)
	}
	return e.GetMapArea(corners[0], corners[1], corners[2], corners[3])
}

// mutateCommand выполняет команду, меняющую мир. Commands on a settlement
// carry data.settlementId; ownership is checked by the engine.
func mutateCommand(e *sim.Engine, playerID string, cmd transport.Command) error {
	settlementID := func() (string, error) {
		id, ok := cmd.Data["settlementId"].(string)
		if !ok || id == "" {
			return "", fmt.Errorf("missing settlementId parameter")
		}
		return id, nil
	}
	switch cmd.Name {
	case "add_resources":
		sid, err := settlementID()
		if err != nil {
			return err
		}
		amounts := make(map[string]int64, len(cmd.Data))
		for resID, raw := range cmd.Data {
			if resID == "settlementId" {
				continue
			}
			amount, ok := toInt64(raw)
			if !ok {
				return fmt.Errorf("add_resources: invalid amount for %q", resID)
			}
			amounts[resID] = amount
		}
		return e.AddResources(playerID, sid, amounts)
	case "upgrade_building":
		buildingID, ok := cmd.Data["building"].(string)
		if !ok || buildingID == "" {
			return fmt.Errorf("missing building parameter")
		}
		sid, err := settlementID()
		if err != nil {
			return err
		}
		return e.UpgradeBuilding(playerID, sid, buildingID)
	case "train_unit":
		unitType, ok := cmd.Data["unit"].(string)
		if !ok || unitType == "" {
			return fmt.Errorf("missing unit parameter")
		}
		count, ok := toInt64(cmd.Data["count"])
		if !ok || count <= 0 {
			return fmt.Errorf("invalid count parameter")
		}
		sid, err := settlementID()
		if err != nil {
			return err
		}
		return e.TrainUnits(playerID, sid, unitType, int(count))
	case "finish_now":
		sid, err := settlementID()
		if err != nil {
			return err
		}
		return e.InstantComplete(playerID, sid, time.Now().Unix())
	case "skip_time":
		seconds, ok := toInt64(cmd.Data["seconds"])
		if !ok || seconds <= 0 {
			return fmt.Errorf("skip_time: invalid seconds parameter")
		}
		return e.SkipTime(seconds)
	default:
		return fmt.Errorf("unknown command: %s", cmd.Name)
	}
}

// toInt64 приводит значение JSON (float64, string или int) к int64.
func toInt64(v interface{}) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case string:
		parsed, err := strconv.ParseInt(n, 10, 64)
		return parsed, err == nil
	case int:
		return int64(n), true
	case int64:
		return n, true
	default:
		return 0, false
	}
}
