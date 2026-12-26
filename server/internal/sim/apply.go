package sim

import (
	"fmt"
	"strconv"

	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/persistence"
)

// Команды, меняющие мир, в одном месте: их выполняет цикл сервера и их же
// повторяет восстановление из журнала команд. Время команды передаётся
// явно (серверное время записи журнала), внутри команд time.Now() нет.

// CmdJoinPlayer - запись журнала о создании игрока при первом входе
// (debugMode). От клиента такой команды нет: вход - отдельное событие сессии.
const CmdJoinPlayer = "join_player"

// worldCommands - команды клиента, которые меняют мир и пишутся в журнал.
var worldCommands = map[string]bool{
	"add_resources":        true,
	"upgrade_building":     true,
	"train_unit":           true,
	"finish_now":           true,
	"skip_time":            true,
	"send_march":           true,
	"cancel_march":         true,
	"recall_reinforcement": true,
}

// IsWorldCommand сообщает, что команда клиента меняет мир: её нужно
// записать в журнал до выполнения.
func IsWorldCommand(name string) bool {
	return worldCommands[name]
}

// HasPlayer сообщает, что игрок уже есть в мире.
func (e *Engine) HasPlayer(playerID string) bool {
	_, ok := e.World.Players[playerID]
	return ok
}

// ApplyCommand выполняет команду клиента, меняющую мир. Команды над
// поселением несут data.settlementId; владение проверяет движок. Команда,
// закончившаяся ошибкой, тоже может изменить мир (досчёт ресурсов перед
// проверкой), поэтому в журнал пишутся и неудачные команды.
// Parameters:
//   - playerID: игрок, от которого команда
//   - name: имя команды (IsWorldCommand)
//   - data: параметры как пришли от клиента (числа JSON - float64)
//   - now: серверное время команды
//
// Returns: ошибка команды.
func (e *Engine) ApplyCommand(playerID, name string, data map[string]any, now int64) error {
	settlementID := func() (string, error) {
		id, ok := data["settlementId"].(string)
		if !ok || id == "" {
			return "", fmt.Errorf("missing settlementId parameter")
		}
		return id, nil
	}
	switch name {
	case "add_resources":
		sid, err := settlementID()
		if err != nil {
			return err
		}
		amounts := make(map[string]int64, len(data))
		for resID, raw := range data {
			if resID == "settlementId" {
				continue
			}
			amount, ok := ToInt64(raw)
			if !ok {
				return fmt.Errorf("add_resources: invalid amount for %q", resID)
			}
			amounts[resID] = amount
		}
		return e.AddResources(playerID, sid, amounts, now)
	case "upgrade_building":
		buildingID, ok := data["building"].(string)
		if !ok || buildingID == "" {
			return fmt.Errorf("missing building parameter")
		}
		sid, err := settlementID()
		if err != nil {
			return err
		}
		return e.UpgradeBuilding(playerID, sid, buildingID, now)
	case "train_unit":
		unitType, ok := data["unit"].(string)
		if !ok || unitType == "" {
			return fmt.Errorf("missing unit parameter")
		}
		count, ok := ToInt64(data["count"])
		if !ok || count <= 0 {
			return fmt.Errorf("invalid count parameter")
		}
		sid, err := settlementID()
		if err != nil {
			return err
		}
		return e.TrainUnits(playerID, sid, unitType, int(count), now)
	case "finish_now":
		sid, err := settlementID()
		if err != nil {
			return err
		}
		return e.InstantComplete(playerID, sid, now)
	case "skip_time":
		seconds, ok := ToInt64(data["seconds"])
		if !ok || seconds <= 0 {
			return fmt.Errorf("skip_time: invalid seconds parameter")
		}
		return e.SkipTime(seconds)
	case "send_march":
		sid, err := settlementID()
		if err != nil {
			return err
		}
		marchType, ok := data["type"].(string)
		if !ok || marchType == "" {
			return fmt.Errorf("send_march: missing type parameter")
		}
		toX, ok := ToInt64(data["toX"])
		if !ok {
			return fmt.Errorf("send_march: invalid toX parameter")
		}
		toY, ok := ToInt64(data["toY"])
		if !ok {
			return fmt.Errorf("send_march: invalid toY parameter")
		}
		count, ok := ToInt64(data["count"])
		if !ok || count <= 0 {
			return fmt.Errorf("send_march: invalid count parameter")
		}
		if rawUnit, exists := data["unit"]; exists && rawUnit != nil {
			unit, ok := rawUnit.(string)
			if !ok || (unit != "" && unit != "militia") {
				return fmt.Errorf("send_march: invalid unit parameter")
			}
		}
		_, err = e.SendMarch(playerID, sid, domain.MarchType(marchType), int(toX), int(toY), int(count), now)
		return err
	case "cancel_march":
		marchID, ok := data["marchId"].(string)
		if !ok || marchID == "" {
			return fmt.Errorf("cancel_march: missing marchId parameter")
		}
		return e.CancelMarch(playerID, marchID, now)
	case "recall_reinforcement":
		fromID, ok := data["fromSettlementId"].(string)
		if !ok || fromID == "" {
			return fmt.Errorf("recall_reinforcement: missing fromSettlementId parameter")
		}
		originID, ok := data["originSettlementId"].(string)
		if !ok || originID == "" {
			return fmt.Errorf("recall_reinforcement: missing originSettlementId parameter")
		}
		count := 0
		if rawCount, exists := data["count"]; exists && rawCount != nil {
			c, ok := ToInt64(rawCount)
			if !ok {
				return fmt.Errorf("recall_reinforcement: invalid count parameter")
			}
			count = int(c)
		}
		_, err := e.RecallReinforcement(playerID, fromID, originID, count, now)
		return err
	default:
		return fmt.Errorf("unknown command: %s", name)
	}
}

// ReplayRecord повторяет запись журнала команд при восстановлении: сначала
// события планировщика до времени записи, затем сама команда в то же время,
// как в живом цикле сервера.
// Returns: ошибка команды. Для повтора это не сбой: команда так же
// закончилась ошибкой и в живом мире.
func (e *Engine) ReplayRecord(r persistence.JournalRecord) error {
	e.Advance(r.At)
	if r.Cmd == CmdJoinPlayer {
		_, err := e.JoinPlayer(r.Player, r.At)
		return err
	}
	if !IsWorldCommand(r.Cmd) {
		return fmt.Errorf("journal record %d: unknown command %q", r.Seq, r.Cmd)
	}
	return e.ApplyCommand(r.Player, r.Cmd, r.Data, r.At)
}

// ToInt64 приводит значение JSON (float64, string или int) к int64.
func ToInt64(v any) (int64, bool) {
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
