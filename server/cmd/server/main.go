// Command server - headless-сервер Inspired Kingdoms (MVP-0).
// Процесс грузит конфиги, восстанавливает мир (снапшот + повтор журнала
// команд) и крутит цикл актора симуляции: команды клиентов и события
// планировщика по таймеру ближайшего события (тика нет). Каждая команда,
// меняющая мир, пишется в журнал до выполнения; снапшоты пишет отдельная
// горутина.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"inspiredtk/server/internal/config"
	"inspiredtk/server/internal/persistence"
	"inspiredtk/server/internal/sim"
	"inspiredtk/server/internal/transport"
)

// main is the entry point for the game server.
func main() {
	configsDir := flag.String("configs", "configs", "каталог с файлами конфигов")
	clientDirFlag := flag.String("client", "", "каталог со статикой клиента (по умолчанию автопоиск ./client или ../client)")
	replayNewConfig := flag.Bool("replay-new-config", false,
		"повторить журнал команд, даже если конфиги изменились с последнего снапшота (мир может отличаться от того, что видели игроки)")
	flag.Parse()
	logger := log.New(os.Stdout, "inspiredtk ", log.LstdFlags)

	clientDir, err := resolveClientDir(*clientDirFlag)
	if err != nil {
		logger.Fatalf("client dir: %v", err)
	}

	cfg, err := config.Load(*configsDir)
	if err != nil {
		logger.Fatalf("configs: %v", err)
	}

	battles, err := persistence.OpenEventLog(cfg.World.EventLogPath)
	if err != nil {
		logger.Fatalf("battle log: %v", err)
	}
	defer func() {
		if err := battles.Close(); err != nil {
			logger.Printf("close battle log: %v", err)
		}
	}()

	journal, err := persistence.OpenJournal(cfg.World.JournalPath, persistence.DefaultJournalSyncInterval,
		func(err error) { logger.Printf("%v", err) })
	if err != nil {
		logger.Fatalf("journal: %v", err)
	}
	defer func() {
		if err := journal.Close(); err != nil {
			logger.Printf("close journal: %v", err)
		}
	}()

	// Сетевой край создаётся до restoreWorld, чтобы восстановление могло
	// предзагрузить память последних cmd_id игроков из хвоста журнала.
	wsServer := transport.NewServer()
	hub := transport.NewHub()

	engine, lastAt := restoreWorld(logger, cfg, battles, journal, wsServer, *replayNewConfig)

	// Часы сервера не идут назад: команды в журнале упорядочены по времени,
	// и повтор применяет события планировщика до времени каждой команды.
	// Перевод системных часов назад не должен это нарушить.
	nowUnix := func() int64 {
		lastAt = max(lastAt, time.Now().Unix())
		return lastAt
	}

	// Догон после простоя сервера: все просроченные события применяются по
	// порядку (fire_at, seq) до приёма соединений.
	if n := engine.Advance(nowUnix()); n > 0 {
		logger.Printf("scheduler: caught up %d overdue events", n)
	}
	engine.TakeTouched()

	// Снапшоты пишет отдельная горутина: симуляция только сериализует мир.
	snapshots := persistence.NewSnapshotWriter(cfg.World.SnapshotPath,
		func(err error) { logger.Printf("snapshot save: %v", err) })
	snapshots.SetAfterWrite(func() error {
		minSeq, ok := persistence.OldestSnapshotEventID(cfg.World.SnapshotPath)
		if !ok {
			return nil
		}
		removed, err := persistence.PruneJournal(cfg.World.JournalPath, minSeq)
		if removed > 0 {
			logger.Printf("journal pruned: removed %d segment(s) up to record %d", removed, minSeq)
		}
		return err
	})
	save := func() {
		started := time.Now()
		seq := journal.LastSeq()
		data, err := persistence.EncodeSnapshot(persistence.NewSnapshot(engine.World, nowUnix(), seq, cfg.Hash))
		if err != nil {
			logger.Printf("snapshot encode: %v", err)
			return
		}
		if err := journal.Rotate(); err != nil {
			logger.Printf("journal rotate: %v", err)
		}
		snapshots.Save(data)
		logger.Printf("snapshot queued: %d KiB, last journal record %d, encoded in %v",
			len(data)/1024, seq, time.Since(started).Round(time.Microsecond))
	}

	// Setup HTTP routes: WebSocket и статика клиента на одном порту.
	mux := newHTTPMux(wsServer, clientDir)

	// Start HTTP server in goroutine
	go func() {
		logger.Printf("HTTP/WebSocket server starting on http://localhost:8080 (client: %s)", clientDir)
		if err := http.ListenAndServe(":8080", mux); err != nil {
			logger.Fatalf("HTTP/WebSocket server failed: %v", err)
		}
	}()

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
		now := nowUnix()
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
			engine.Advance(nowUnix())
			flush()
			rearm()
		case ev := <-wsServer.Events():
			switch ev.Kind {
			case transport.EventJoin:
				now := nowUnix()
				engine.Advance(now)
				// В debugMode незнакомый игрок создаётся при входе: это
				// изменение мира, оно пишется в журнал.
				if !engine.HasPlayer(ev.Session.PlayerID) {
					if _, err := journal.Append(now, ev.Session.PlayerID, sim.CmdJoinPlayer, "", nil); err != nil {
						logger.Printf("session %d: join player %q: %v", ev.Session.ID, ev.Session.PlayerID, err)
						ev.Session.SendAndClose(transport.EncodeError(transport.CodeJoinFailed, "join: server storage error"))
						break
					}
				}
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
				// Инвариант: перед командой применены все события с fire_at <= now;
				// команда выполняется и пишется в журнал с тем же now.
				now := nowUnix()
				engine.Advance(now)
				// Ответ (ack, ошибка или данные) с cmd_id - только отправителю;
				// ответ меняющей мир команды запоминается для повторов cmd_id.
				replyType, reply, err := executeCommand(engine, journal, ev.Session.PlayerID, cmd, now)
				switch {
				case err != nil:
					logger.Printf("session %d: command %s failed: %v", ev.Session.ID, cmd.Name, err)
					ev.Reply(encodeWorldReply(cmd.ID, cmd.Name, err), !readOnlyCommands[cmd.Name])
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
			// Финальный снапшот: дождаться его записи на диск до выхода.
			save()
			snapshots.Close()
			logger.Printf("stopped, final snapshot saved")
			return
		}
	}
}

// errStopHistory останавливает чтение истории журнала на границе текущего
// снапшота (дальше записи применяются к живому движку).
var errStopHistory = errors.New("stop history replay")

// encodeWorldReply формирует JSON-ответ для команды, меняющей мир. Используется
// и в живом цикле, и при восстановлении памяти cmd_id из журнала.
func encodeWorldReply(cmdID, cmdName string, err error) []byte {
	if err != nil {
		return transport.EncodeCommandError(cmdID, transport.CodeCommandFailed,
			fmt.Sprintf("command %s: %v", cmdName, err))
	}
	return transport.EncodeReply(transport.MessageTypeAck, cmdID, nil)
}

// restoreWorld поднимает мир: снапшот + повтор журнала команд после него;
// если данных нет совсем - новый мир и сразу его снапшот (журнал без
// снапшота не повторить: генерация мира зависит от времени старта).
// Останавливает сервер с подсказкой, если данные нельзя согласовать.
// Если передан wsServer, также восстанавливает память последних cmd_id игроков
// из хвоста журнала после самой старой хранимой копии снапшота.
//
// Returns: движок и серверное время последней повторённой команды (или
// снапшота), от которого часы сервера не идут назад.
func restoreWorld(logger *log.Logger, cfg *config.Config, battles *persistence.EventLog,
	journal *persistence.Journal, wsServer *transport.Server, replayNewConfig bool) (*sim.Engine, int64) {
	const resetHint = "игра в тестовом режиме: чтобы начать новый мир, остановите сервер и удалите файлы мира в server/data/ (snapshot*.json, journal*.jsonl, events.jsonl)"

	snap, from, skipped, err := persistence.LoadSnapshot(cfg.World.SnapshotPath)
	for _, e := range skipped {
		logger.Printf("snapshot skipped: %v", e)
	}
	if err != nil {
		logger.Fatalf("snapshot: %v; %s", err, resetHint)
	}

	if snap == nil {
		if journal.LastSeq() > 0 || !battles.Empty() {
			logger.Fatalf("snapshot %s is missing, but the journal or the battle log has records of a previous world; %s",
				cfg.World.SnapshotPath, resetHint)
		}
		now := time.Now().Unix()
		engine := sim.NewEngine(cfg, sim.NewWorld(cfg, now), battles)
		if err := persistence.SaveSnapshot(cfg.World.SnapshotPath, persistence.NewSnapshot(engine.World, now, 0, cfg.Hash)); err != nil {
			logger.Fatalf("initial snapshot: %v", err)
		}
		logger.Printf("new world generated: %dx%d, %d marauder camps", engine.World.MapSize, engine.World.MapSize, len(engine.World.Camps))
		return engine, now
	}

	engine := sim.NewEngine(cfg, snap.World, battles)
	logger.Printf("snapshot restored from %s: server time %d, last journal record %d, %d scheduled events",
		from, snap.ServerTimeUnix, snap.LastEventID, len(snap.World.Events))
	journal.SkipTo(snap.LastEventID)

	pending := journal.LastSeq() - snap.LastEventID
	if pending > 0 && snap.ConfigHash != cfg.Hash && !replayNewConfig {
		logger.Fatalf("configs changed since the snapshot, and the journal has %d commands after it: "+
			"replaying them with other configs gives another world. Restore the old configs, start and stop the server (Ctrl+C saves a final snapshot), "+
			"then change the configs; or start with -replay-new-config to replay with the new configs anyway", pending)
	}

	// Восстанавливаем память ответов по cmd_id из отрезка (oldest .. snap] на
	// временном движке, не затрагивая живой мир и журнал боёв.
	if wsServer != nil {
		filterHash := cfg.Hash
		if replayNewConfig {
			filterHash = ""
		}
		if oldest, oldestFrom := persistence.LoadOldestSnapshot(cfg.World.SnapshotPath, snap.LastEventID, filterHash); oldest != nil {
			histEngine := sim.NewEngine(cfg, oldest.World, persistence.NewEventLog(io.Discard))
			var histCount int
			_, histErr := persistence.ReadJournal(cfg.World.JournalPath, oldest.LastEventID, func(r persistence.JournalRecord) error {
				if r.Seq > snap.LastEventID {
					return errStopHistory
				}
				cmdErr := histEngine.ReplayRecord(r)
				if r.CmdID != "" {
					wsServer.RememberReply(r.Player, r.CmdID, encodeWorldReply(r.CmdID, r.Cmd, cmdErr))
					histCount++
				}
				return nil
			})
			if histErr != nil && !errors.Is(histErr, errStopHistory) {
				logger.Printf("cmd_id history replay from %s skipped: %v", oldestFrom, histErr)
			} else if histCount > 0 {
				logger.Printf("cmd_id history restored from %s: %d commands up to record %d", oldestFrom, histCount, snap.LastEventID)
			}
		}
	}

	lastAt := snap.ServerTimeUnix
	var replayed, failed int
	if _, err := persistence.ReadJournal(cfg.World.JournalPath, snap.LastEventID, func(r persistence.JournalRecord) error {
		cmdErr := engine.ReplayRecord(r)
		if cmdErr != nil {
			// Команда закончилась ошибкой и в живом мире; повтор это воспроизводит.
			failed++
		}
		if r.CmdID != "" && wsServer != nil {
			wsServer.RememberReply(r.Player, r.CmdID, encodeWorldReply(r.CmdID, r.Cmd, cmdErr))
		}
		replayed++
		lastAt = max(lastAt, r.At)
		return nil
	}); err != nil {
		logger.Fatalf("journal replay: %v; %s", err, resetHint)
	}
	engine.TakeTouched()
	if replayed > 0 {
		logger.Printf("journal replayed: %d commands after the snapshot (%d of them failed as they did live)", replayed, failed)
	}
	return engine, lastAt
}

// readOnlyCommands - команды, которые только читают мир: их ответ не
// запоминается (он большой), повтор cmd_id выполняет их заново.
var readOnlyCommands = map[string]bool{"get_map": true}

// executeCommand routes a queued client command to the engine on behalf of
// the session's player. Engine is not thread-safe, so this is called only
// from the main loop. Команда, меняющая мир, сначала пишется в журнал; если
// записать не удалось, она не выполняется (её не восстановить после падения).
//
// Returns: тип и данные ответа отправителю (ack без данных, если команде
// нечего вернуть) или ошибку команды.
func executeCommand(e *sim.Engine, journal *persistence.Journal, playerID string, cmd transport.Command, now int64) (transport.MessageType, interface{}, error) {
	if cmd.Name == "get_map" {
		area, err := mapArea(e, cmd.Data)
		return transport.MessageTypeMap, area, err
	}
	if !sim.IsWorldCommand(cmd.Name) {
		return "", nil, fmt.Errorf("unknown command: %s", cmd.Name)
	}
	if _, err := journal.Append(now, playerID, cmd.Name, cmd.ID, cmd.Data); err != nil {
		return "", nil, fmt.Errorf("server storage error, command not executed: %w", err)
	}
	return transport.MessageTypeAck, nil, e.ApplyCommand(playerID, cmd.Name, cmd.Data, now)
}

// resolveClientDir находит каталог со статикой клиента (index.html).
func resolveClientDir(explicit string) (string, error) {
	hasIndex := func(dir string) bool {
		info, err := os.Stat(filepath.Join(dir, "index.html"))
		return err == nil && !info.IsDir()
	}
	if explicit != "" {
		if !hasIndex(explicit) {
			return "", fmt.Errorf("index.html not found in %q", explicit)
		}
		return explicit, nil
	}
	candidates := []string{"client", filepath.Join("..", "client")}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "..", "client"),
			filepath.Join(exeDir, "..", "..", "client"),
		)
	}
	for _, dir := range candidates {
		if hasIndex(dir) {
			if abs, err := filepath.Abs(dir); err == nil {
				return abs, nil
			}
			return dir, nil
		}
	}
	return "", errors.New("client directory with index.html not found (pass -client)")
}

// newHTTPMux собирает HTTP-маршрутизатор сервера: /ws для WebSocket и / для
// раздачи статики клиента с заголовком Cache-Control: no-cache.
func newHTTPMux(wsServer *transport.Server, clientDir string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", wsServer.HandleWebSocket)
	if clientDir != "" {
		fs := http.FileServer(http.Dir(clientDir))
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			fs.ServeHTTP(w, r)
		})
	}
	return mux
}

// mapArea разбирает data команды get_map {x1, y1, x2, y2}.
func mapArea(e *sim.Engine, data map[string]interface{}) (*sim.MapArea, error) {
	var corners [4]int
	for i, name := range []string{"x1", "y1", "x2", "y2"} {
		n, ok := sim.ToInt64(data[name])
		if !ok {
			return nil, fmt.Errorf("missing or invalid %s parameter", name)
		}
		corners[i] = int(n)
	}
	return e.GetMapArea(corners[0], corners[1], corners[2], corners[3])
}
