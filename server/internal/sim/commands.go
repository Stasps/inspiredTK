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
// Used for debug time skip: construction, training, hunger, marches, and
// marauder scheduler timers are shifted. Resource accrual is lazy (settle
// from LastSettledUnix), so shifting LastSettledUnix also accrues resources
// for the skipped period.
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
		if len(v.TrainQueue) > 0 {
			v.TrainNextFinishUnix = shift(v.TrainNextFinishUnix)
		}
		if v.HungryUntilUnix > 0 {
			// Зажимаем минимум 1, чтобы активный статус голода не сбросился в 0.
			v.HungryUntilUnix = shift(v.HungryUntilUnix)
			if v.HungryUntilUnix == 0 {
				v.HungryUntilUnix = 1
			}
		}
		if v.HungerCheckUnix > 0 {
			v.HungerCheckUnix = shift(v.HungerCheckUnix)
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
// level's cost; absent at max level.
type BuildingInfo struct {
	ID                      string           `json:"id"`
	Level                   int              `json:"level"`
	MaxLevel                int              `json:"max_level"`
	Cost                    map[string]int64 `json:"cost,omitempty"`
	Requires                map[string]int   `json:"requires,omitempty"`
	ProductionResource      string           `json:"productionResource,omitempty"`
	NextProductionPerHour   int64            `json:"nextProductionPerHour,omitempty"`
	BonusResource           string           `json:"bonusResource,omitempty"`
	NextBonusPerMille       int64            `json:"nextBonusPerMille,omitempty"`
	StorageCategory         string           `json:"storageCategory,omitempty"`
	NextCapacity            int64            `json:"nextCapacity,omitempty"`
	NextBuildFactorPerMille int64            `json:"nextBuildFactorPerMille,omitempty"`
	IsWall                  bool             `json:"isWall,omitempty"`
}

// FieldInfo - состояние одного из 18 ресурсных полей поселения для клиента.
type FieldInfo struct {
	Index                 int              `json:"index"`
	ID                    string           `json:"id"`
	Level                 int              `json:"level"`
	MaxLevel              int              `json:"max_level"`
	ProductionResource    string           `json:"productionResource"`
	ProductionPerHour     int64            `json:"productionPerHour"`
	NextProductionPerHour int64            `json:"nextProductionPerHour,omitempty"`
	Cost                  map[string]int64 `json:"cost,omitempty"`
}

// AvailableFields возвращает снимок всех 18 ресурсных полей поселения.
func (e *Engine) AvailableFields(v *domain.Settlement) []FieldInfo {
	infos := make([]FieldInfo, 0, len(v.Fields))
	for i, f := range v.Fields {
		bc, ok := e.Cfg.BuildingByID[f.BuildingKey]
		if !ok {
			continue
		}
		info := FieldInfo{
			Index:              i,
			ID:                 bc.ID,
			Level:              f.Level,
			MaxLevel:           bc.MaxLevel,
			ProductionResource: bc.ProductionResource,
		}
		if f.Level > 0 && f.Level <= len(bc.Levels) {
			info.ProductionPerHour = bc.Levels[f.Level-1].ProductionPerHour
		}
		if f.Level < bc.MaxLevel {
			next := bc.Levels[f.Level]
			info.NextProductionPerHour = next.ProductionPerHour
			if len(next.Cost) > 0 {
				cost := make(map[string]int64, len(next.Cost))
				for k, val := range next.Cost {
					cost[k] = val
				}
				info.Cost = cost
			}
		}
		infos = append(infos, info)
	}
	return infos
}

// AvailableBuildings returns internal buildings (excluding resource fields)
// from config with their settlement state. Does not change the settlement.
func (e *Engine) AvailableBuildings(v *domain.Settlement) []BuildingInfo {
	infos := make([]BuildingInfo, 0, len(e.Cfg.Buildings.Buildings))
	for _, bc := range e.Cfg.Buildings.Buildings {
		if bc.IsField {
			continue
		}
		level := v.Buildings[bc.ID]
		info := BuildingInfo{
			ID:                 bc.ID,
			Level:              level,
			MaxLevel:           bc.MaxLevel,
			ProductionResource: bc.ProductionResource,
			BonusResource:      bc.BonusResource,
			StorageCategory:    bc.StorageCategory,
			IsWall:             bc.IsWall,
		}
		if len(bc.Requires) > 0 {
			req := make(map[string]int, len(bc.Requires))
			for k, val := range bc.Requires {
				req[k] = val
			}
			info.Requires = req
		}
		if level < bc.MaxLevel {
			next := bc.Levels[level]
			info.Cost = next.Cost
			info.NextProductionPerHour = next.ProductionPerHour
			info.NextBonusPerMille = next.ProductionBonusPerMille
			info.NextCapacity = next.Capacity
			info.NextBuildFactorPerMille = next.BuildFactorPerMille
		}
		infos = append(infos, info)
	}
	return infos
}

// MapCell represents a map cell for client display.
type MapCell struct {
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Type    string `json:"type"` // "settlement", "camp", "radar_base", "wasteland", "settleable"
	ID      string `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
	Owner   string `json:"owner,omitempty"`
	Layout  string `json:"layout,omitempty"`
	RadarID string `json:"radarId,omitempty"`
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
				mc.Layout = c.Layout
				if v, ok := e.World.Settlements[c.SettlementID]; ok {
					mc.Name = e.settlementName(v)
					mc.Owner = v.PlayerID
				}
			case c.CampID != "":
				mc.Type = "camp"
				mc.ID = c.CampID
				mc.Layout = c.Layout
			case c.Type == domain.CellRadarBase:
				mc.Type = domain.CellRadarBase
				mc.ID = c.RadarID
				mc.RadarID = c.RadarID
			case c.Type == domain.CellWasteland:
				mc.Type = domain.CellWasteland
			default:
				mc.Type = domain.CellSettleable
				mc.Layout = c.Layout
			}
			area.Cells = append(area.Cells, mc)
		}
	}
	return area, nil
}

// AddResources adds resources to settlement (debug command add_resources).
// Amounts are in whole units (not milli). No storage capacity check.
// Only available when debugMode is enabled.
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
	e.advanceSettlement(v, now)
	for resID, units := range amounts {
		v.ResourcesMilli[resID] += units * util.MilliPerUnit
	}
	e.armHungerCheck(v, now)
	e.touch(v.PlayerID)
	return nil
}

// UpgradeBuilding queues building upgrade.
func (e *Engine) UpgradeBuilding(playerID, settlementID, buildingID string, now int64) error {
	return e.StartConstruction(playerID, settlementID, buildingID, now)
}
