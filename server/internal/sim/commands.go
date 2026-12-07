// Package sim provides game simulation logic for Inspired Kingdoms.
// Engine is not thread-safe: all calls must come from a single goroutine
// (world actor with command mailbox, see documentation/architecture.md).
package sim

import (
	"errors"
	"fmt"

	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/util"
)

// SkipTime advances server time by shifting all world timers backward.
// Used for debug time skip: construction, training, marches, and barbarian
// scheduler timers are shifted. Resource accrual is lazy (settle from
// LastSettledUnix), so shifting LastSettledUnix also accrues resources
// for the skipped period.
//
// Parameters:
//   - seconds: number of seconds to skip forward
//
// Returns: error if debugMode is disabled or seconds is not positive.
func (e *Engine) SkipTime(seconds int64) error {
	if !e.Cfg.World.DebugMode {
		return errors.New("skip_time is disabled: debugMode is off")
	}
	if seconds <= 0 {
		return fmt.Errorf("skip_time: seconds must be positive, got %d", seconds)
	}
	shift := func(t int64) int64 {
		t -= seconds
		if t < 0 {
			t = 0
		}
		return t
	}
	for _, v := range e.World.Settlements {
		v.LastSettledUnix = shift(v.LastSettledUnix)
		if v.BuildJob != nil {
			// StartUnix == 0 у стройки из старого снапшота: shift оставит 0.
			v.BuildJob.StartUnix = shift(v.BuildJob.StartUnix)
			v.BuildJob.FinishUnix = shift(v.BuildJob.FinishUnix)
		}
		if v.TrainQueueRemaining > 0 {
			v.TrainNextFinishUnix = shift(v.TrainNextFinishUnix)
		}
	}
	for _, m := range e.World.Marches {
		m.DepartUnix = shift(m.DepartUnix)
		m.ArriveUnix = shift(m.ArriveUnix)
	}
	for _, c := range e.World.Camps {
		c.NextAttackUnix = shift(c.NextAttackUnix)
		c.ScheduledDepartUnix = shift(c.ScheduledDepartUnix)
	}
	// События планировщика сдвигаются вместе с дедлайнами сущностей;
	// просроченные применит ближайший Advance.
	e.shiftSchedule(shift)
	// Перемотка меняет таймеры и запасы всех игроков.
	for id := range e.World.Players {
		e.touch(id)
	}
	return nil
}

// BuildingInfo represents building state for client display. Cost is the next
// level's cost; absent at max level. Whether the player can afford it is
// checked by the client before sending and by the server on the command.
type BuildingInfo struct {
	ID       string           `json:"id"`
	Level    int              `json:"level"`
	MaxLevel int              `json:"max_level"`
	Cost     map[string]int64 `json:"cost,omitempty"`
}

// AvailableBuildings returns all buildings from config with their settlement state.
// Mines (isMine) are expanded into one element per cell deposit: "mine:stone", etc.
// Does not change the settlement.
//
// Parameters:
//   - v: settlement, already projected to the read time (projectSettlement)
//
// Returns: slice of BuildingInfo for all buildings.
func (e *Engine) AvailableBuildings(v *domain.Settlement) []BuildingInfo {
	cell := e.World.CellAt(v.X, v.Y)
	infos := make([]BuildingInfo, 0, len(e.Cfg.Buildings.Buildings))
	for _, bc := range e.Cfg.Buildings.Buildings {
		keys := []string{bc.ID}
		if bc.IsMine {
			keys = keys[:0]
			if cell != nil {
				for _, dep := range cell.Deposits {
					keys = append(keys, bc.ID+":"+dep)
				}
			}
		}
		for _, key := range keys {
			level := v.Buildings[key]
			info := BuildingInfo{
				ID:       key,
				Level:    level,
				MaxLevel: bc.MaxLevel,
			}
			if level < bc.MaxLevel {
				info.Cost = bc.Levels[level].Cost
			}
			infos = append(infos, info)
		}
	}
	return infos
}

// MapCell represents a map cell for client display.
type MapCell struct {
	X        int    `json:"x"`
	Y        int    `json:"y"`
	Type     string `json:"type"` // "settlement", "camp", "deposit"
	ID       string `json:"id,omitempty"`
	Owner    string `json:"owner,omitempty"`
	Resource string `json:"resource,omitempty"` // for deposit: wood, stone, iron
}

// MaxMapAreaSide - предельная сторона запрашиваемой области карты в клетках.
const MaxMapAreaSide = 31

// MapArea - прямоугольник карты для клиента. Cells - только непустые клетки,
// остальные в границах пустые. MapHalf - полуразмер всей карты.
type MapArea struct {
	X1      int       `json:"x1"`
	Y1      int       `json:"y1"`
	X2      int       `json:"x2"`
	Y2      int       `json:"y2"`
	MapHalf int       `json:"mapHalf"`
	Cells   []MapCell `json:"cells"`
}

// GetMapArea возвращает снимок области карты, границы включительно.
// Parameters:
//   - x1, y1: левый верхний угол
//   - x2, y2: правый нижний угол
//
// Returns: область или ошибка, если она перевёрнута, выходит за карту или
// сторона больше MaxMapAreaSide.
func (e *Engine) GetMapArea(x1, y1, x2, y2 int) (*MapArea, error) {
	half := e.World.MapHalf()
	if x1 > x2 || y1 > y2 {
		return nil, fmt.Errorf("map area (%d,%d)-(%d,%d): corners are reversed", x1, y1, x2, y2)
	}
	if x1 < -half || y1 < -half || x2 > half || y2 > half {
		return nil, fmt.Errorf("map area (%d,%d)-(%d,%d) is outside the map [-%d, %d]", x1, y1, x2, y2, half, half)
	}
	if x2-x1 >= MaxMapAreaSide || y2-y1 >= MaxMapAreaSide {
		return nil, fmt.Errorf("map area (%d,%d)-(%d,%d): side exceeds %d cells", x1, y1, x2, y2, MaxMapAreaSide)
	}
	area := &MapArea{X1: x1, Y1: y1, X2: x2, Y2: y2, MapHalf: half, Cells: []MapCell{}}
	for y := y1; y <= y2; y++ {
		for x := x1; x <= x2; x++ {
			c := e.World.CellAt(x, y)
			mc := MapCell{X: x, Y: y}
			switch {
			case c.SettlementID != "":
				mc.Type = "settlement"
				mc.ID = c.SettlementID
				if v, ok := e.World.Settlements[c.SettlementID]; ok {
					mc.Owner = v.PlayerID
				}
			case c.CampID != "":
				mc.Type = "camp"
				mc.ID = c.CampID
			case len(c.Deposits) > 0:
				mc.Type = "deposit"
				mc.Resource = c.Deposits[0]
			default:
				continue
			}
			area.Cells = append(area.Cells, mc)
		}
	}
	return area, nil
}

// AddResources adds resources to settlement (debug command add_resources).
// Amounts are in whole units (not milli). No storage capacity check.
// Only available when debugMode is enabled.
//
// Parameters:
//   - playerID: player issuing the command
//   - settlementID: settlement identifier
//   - amounts: map of resource ID to amount in whole units
//   - now: server time of the command
//
// Returns: error if debugMode is off, settlement not found or not owned
// by the player, or unknown resource (then nothing is added).
func (e *Engine) AddResources(playerID, settlementID string, amounts map[string]int64, now int64) error {
	if !e.Cfg.World.DebugMode {
		return fmt.Errorf("add_resources is disabled: debugMode is off")
	}
	v, err := e.ownedSettlement(playerID, settlementID)
	if err != nil {
		return err
	}
	// Проверка до изменений: порядок обхода карты случайный, частичное
	// добавление сделало бы повтор журнала недетерминированным.
	for _, resID := range sortedKeys(amounts) {
		if _, ok := e.Cfg.ResourceByID[resID]; !ok {
			return fmt.Errorf("unknown resource %q", resID)
		}
	}
	e.settle(v, now)
	for resID, units := range amounts {
		v.ResourcesMilli[resID] += units * util.MilliPerUnit
	}
	e.touch(v.PlayerID)
	return nil
}

// UpgradeBuilding queues building upgrade.
// Level increases after construction time; finish_now (InstantComplete)
// completes it immediately in test mode. Building key is config ID;
// for mines - "mine:<resource>" by cell deposit.
//
// Parameters:
//   - playerID: player issuing the command
//   - settlementID: settlement identifier
//   - buildingID: building config ID or "mine:<resource>" for mines
//   - now: server time of the command
//
// Returns: error if settlement not found or not owned by the player, or
// construction cannot start.
func (e *Engine) UpgradeBuilding(playerID, settlementID, buildingID string, now int64) error {
	return e.StartConstruction(playerID, settlementID, buildingID, now)
}

// TrainUnits trains units in barracks.
// Units appear in garrison after each unit's training time.
//
// Parameters:
//   - playerID: player issuing the command
//   - settlementID: settlement identifier
//   - unitType: unit config ID
//   - count: number of units to train
//   - now: server time of the command
//
// Returns: error if settlement not found or not owned by the player, unknown
// unit, or training cannot start.
func (e *Engine) TrainUnits(playerID, settlementID, unitType string, count int, now int64) error {
	if _, ok := e.Cfg.UnitByID[unitType]; !ok {
		return fmt.Errorf("unknown unit %q", unitType)
	}
	return e.StartTraining(playerID, settlementID, count, now)
}
