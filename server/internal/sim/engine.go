// Package sim - слой Game Logic: серверная симуляция мира.
// Engine не потокобезопасен: все вызовы обязаны идти из одной горутины
// (актор мира с почтовым ящиком команд, см. documentation/architecture.md,
// «Опасные места» - глобальный мьютекс запрещён).
package sim

import (
	"errors"
	"fmt"
	"sort"
	"strconv"

	"inspiredtk/server/internal/config"
	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/persistence"
	"inspiredtk/server/internal/util"
)

// Engine выполняет команды и события планировщика над состоянием мира.
type Engine struct {
	Cfg    *config.Config
	World  *domain.World
	events *persistence.EventLog
	// touched - игроки, чьё состояние изменилось с последнего TakeTouched.
	// Не часть мира: в снапшот не пишется.
	touched map[string]bool
}

// NewEngine собирает движок симуляции.
// Parameters:
//   - cfg: валидированные конфиги
//   - world: состояние мира (новое или восстановленное из снапшота)
//   - events: журнал критичных событий
func NewEngine(cfg *config.Config, world *domain.World, events *persistence.EventLog) *Engine {
	e := &Engine{Cfg: cfg, World: world, events: events, touched: make(map[string]bool)}
	e.restoreSchedule()
	return e
}

// DefaultSettlementName формирует читаемое название поселения по умолчанию.
func DefaultSettlementName(playerName, playerID string) string {
	if playerName != "" {
		return "Settlement of " + playerName
	}
	if playerID != "" {
		return "Settlement of " + playerID
	}
	return "Settlement"
}

// settlementName возвращает название поселения или вычисляет имя по умолчанию
// для поселений без явного имени.
func (e *Engine) settlementName(v *domain.Settlement) string {
	if v == nil {
		return ""
	}
	if v.Name != "" {
		return v.Name
	}
	if p := e.World.Players[v.PlayerID]; p != nil {
		return DefaultSettlementName(p.Name, p.ID)
	}
	if v.PlayerID != "" {
		return DefaultSettlementName("", v.PlayerID)
	}
	return v.ID
}

func (e *Engine) settlementLabel(settlementID string) string {
	if v := e.World.Settlements[settlementID]; v != nil {
		return e.settlementName(v)
	}
	return settlementID
}

// touch помечает игрока, которому нужно отправить новое состояние. Вызывают
// все обработчики команд и событий, меняющие то, что игрок видит; обычное
// накопление ресурсов изменением не считается. Пустой id (мародёры) не
// помечается.
func (e *Engine) touch(playerID string) {
	if playerID != "" {
		e.touched[playerID] = true
	}
}

// touchMarch помечает владельца марша и защитника - владельца поселения-цели.
func (e *Engine) touchMarch(m *domain.March) {
	e.touch(m.PlayerID)
	if v := e.World.Settlements[m.TargetSettlementID]; v != nil {
		e.touch(v.PlayerID)
	}
}

// ChangedPlayers - игроки, которым пора отправить состояние. Сначала
// применяет все события с fire_at <= now: чтение состояния досчитывает стройку
// и тренировку до now, и наступившее раньше событие (например, бой после
// skip_time) не должно увидеть то, что случилось позже него.
// Parameters:
//   - now: серверное время, на которое затем берутся снимки
//
// Returns: id помеченных игроков; пометки снимаются.
func (e *Engine) ChangedPlayers(now int64) []string {
	e.Advance(now)
	return e.TakeTouched()
}

// TakeTouched возвращает помеченных игроков по возрастанию id и снимает
// пометки.
func (e *Engine) TakeTouched() []string {
	ids := sortedKeys(e.touched)
	clear(e.touched)
	return ids
}

func (e *Engine) newID(prefix string) string {
	e.World.IDCounter++
	return prefix + strconv.FormatInt(e.World.IDCounter, 10)
}

func (e *Engine) logBattle(m *domain.March, defenderID string, defBefore int, out BattleOutcome, now int64) {
	attackerID := m.PlayerID
	if m.OriginCampID != "" {
		attackerID = m.OriginCampID
	}
	err := e.events.LogBattle(persistence.BattleEvent{
		EventID:        m.EventID,
		TimeUnix:       now,
		Mode:           string(m.Type),
		MarchID:        m.ID,
		AttackerID:     attackerID,
		DefenderID:     defenderID,
		AttackerBefore: m.TotalUnits(),
		DefenderBefore: defBefore,
		AttackerLosses: out.AttackerLosses,
		DefenderLosses: out.DefenderLosses,
		AttackerWon:    out.AttackerWon,
	})
	if err != nil {
		// Журнал критичен, но падение симуляции хуже: ошибка идёт в panic,
		// чтобы её увидели при разработке, а не потеряли молча.
		panic(fmt.Errorf("event log: %w", err))
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ownedSettlement возвращает поселение, если оно принадлежит игроку.
func (e *Engine) ownedSettlement(playerID, settlementID string) (*domain.Settlement, error) {
	v, ok := e.World.Settlements[settlementID]
	if !ok {
		return nil, fmt.Errorf("unknown settlement %q", settlementID)
	}
	if v.PlayerID != playerID {
		return nil, fmt.Errorf("settlement %q does not belong to player %q", settlementID, playerID)
	}
	return v, nil
}

// CreatePlayer регистрирует игрока и ставит его стартовое поселение на клетку.
// Parameters:
//   - id, name: идентификатор и имя аккаунта
//   - x, y: выбранная игроком клетка карты
//   - window1, window2: часы начала двух боевых окон (UTC)
//   - now: серверное время
func (e *Engine) CreatePlayer(id, name string, x, y, window1, window2 int, now int64) error {
	if id == "" {
		return errors.New("player id must not be empty")
	}
	if _, exists := e.World.Players[id]; exists {
		return fmt.Errorf("player %q already exists", id)
	}
	for _, h := range []int{window1, window2} {
		if h < 0 || h > 23 {
			return fmt.Errorf("player %q: battle window start hour %d out of range [0, 23]", id, h)
		}
	}
	cell := e.World.CellAt(x, y)
	if cell == nil {
		return fmt.Errorf("player %q: cell (%d,%d) is outside the map", id, x, y)
	}
	if cell.Type != domain.CellSettleable {
		return fmt.Errorf("player %q: cell (%d,%d) is not settleable", id, x, y)
	}
	if cell.SettlementID != "" || cell.CampID != "" {
		return fmt.Errorf("player %q: cell (%d,%d) is occupied", id, x, y)
	}
	expanded := e.Cfg.ExpandLayout(cell.Layout)
	if len(expanded) == 0 {
		return fmt.Errorf("player %q: cell (%d,%d) has invalid layout %q", id, x, y, cell.Layout)
	}
	fields := make([]domain.ResourceField, len(expanded))
	for i, bID := range expanded {
		fields[i] = domain.ResourceField{BuildingKey: bID, Level: 0}
	}
	resources := make(map[string]int64, len(e.Cfg.Resources.Resources))
	for _, rc := range e.Cfg.Resources.Resources {
		resources[rc.ID] = util.UnitsToMilli(e.Cfg.World.StartResources[rc.ID])
	}
	settlementID := e.newID("s")
	e.World.Settlements[settlementID] = &domain.Settlement{
		ID:              settlementID,
		PlayerID:        id,
		Name:            DefaultSettlementName(name, id),
		X:               x,
		Y:               y,
		Layout:          cell.Layout,
		Fields:          fields,
		Buildings:       map[string]int{"hq": 1},
		ResourcesMilli:  resources,
		LastSettledUnix: now,
	}
	e.World.Players[id] = &domain.Player{
		ID:            id,
		Name:          name,
		Windows:       [2]int{window1, window2},
		SettlementIDs: []string{settlementID},
	}
	cell.SettlementID = settlementID
	return nil
}

// SetWindows меняет боевые окна игрока.
func (e *Engine) SetWindows(playerID string, window1, window2 int) error {
	p, ok := e.World.Players[playerID]
	if !ok {
		return fmt.Errorf("unknown player %q", playerID)
	}
	for _, h := range []int{window1, window2} {
		if h < 0 || h > 23 {
			return fmt.Errorf("player %q: battle window start hour %d out of range [0, 23]", playerID, h)
		}
	}
	p.Windows = [2]int{window1, window2}
	return nil
}
