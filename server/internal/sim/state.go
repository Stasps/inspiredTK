// Package sim provides game simulation logic for Inspired Kingdoms.
package sim

import (
	"fmt"
	"sort"

	"inspiredtk/server/internal/domain"
)

// ResourceState - запас ресурса на момент снимка и скорость его производства.
type ResourceState struct {
	AmountMilli int64  `json:"amountMilli"`
	RatePerHour int64  `json:"ratePerHour"`
	Category    string `json:"category"`
}

// StorageState - индивидуальная вместимость склада для одного ресурса.
type StorageState struct {
	CapMilli int64 `json:"capMilli"`
}

// TrainingOrderState - позиция в очереди тренировки для клиента.
type TrainingOrderState struct {
	UnitType    string `json:"unitType"`
	Count       int    `json:"count"`
	UnitSeconds int64  `json:"unitSeconds"`
}

// TrainingState - очередь тренировки. Клиент сам досчитывает готовых юнитов
// по Queue и NextFinishUnix.
type TrainingState struct {
	Queue          []TrainingOrderState `json:"queue,omitempty"`
	Remaining      int                  `json:"remaining"`
	CurrentUnit    string               `json:"currentUnit,omitempty"`
	NextFinishUnix int64                `json:"nextFinishUnix"`
	UnitSeconds    int64                `json:"unitSeconds"`
}

// UnitInfo - описание тренируемого юнита из конфига для отображения в клиенте.
type UnitInfo struct {
	ID                string           `json:"id"`
	Attack            int64            `json:"attack"`
	Defense           int64            `json:"defense"`
	SpeedCellsPerHour int64            `json:"speedCellsPerHour"`
	CarryCapacity     int64            `json:"carryCapacity"`
	Upkeep            int64            `json:"upkeep"`
	Cost              map[string]int64 `json:"cost"`
	TrainSeconds      int64            `json:"trainSeconds"`
	TrainBuilding     string           `json:"trainBuilding"`
	RequiredLevel     int              `json:"requiredLevel"`
}

// ReinforcementInfo - сводка по подкреплению: в своём поселении (откуда
// пришло) или в чужом (где стоит).
type ReinforcementInfo struct {
	SettlementID   string         `json:"settlementId"`
	SettlementName string         `json:"settlementName"`
	PlayerID       string         `json:"playerId"`
	X              int            `json:"x"`
	Y              int            `json:"y"`
	Units          map[string]int `json:"units,omitempty"`
	TotalUnits     int            `json:"totalUnits"`
}

// SettlementState - снимок своего поселения игрока.
type SettlementState struct {
	ID                 string                   `json:"id"`
	Name               string                   `json:"name"`
	X                  int                      `json:"x"`
	Y                  int                      `json:"y"`
	Layout             string                   `json:"layout"`
	Resources          map[string]ResourceState `json:"resources"`
	Storage            map[string]StorageState  `json:"storage"`
	Fields             []FieldInfo              `json:"fields"`
	Buildings          []BuildingInfo           `json:"buildings"`
	Units              map[string]int           `json:"units"`
	AvailableUnits     []UnitInfo               `json:"availableUnits"`
	UpkeepPerHour      int64                    `json:"upkeepPerHour"`
	Hungry             bool                     `json:"hungry"`
	HungryUntilUnix    int64                    `json:"hungryUntilUnix,omitempty"`
	ReinforcementsHere []ReinforcementInfo      `json:"reinforcementsHere,omitempty"`
	ReinforcementsAway []ReinforcementInfo      `json:"reinforcementsAway,omitempty"`
	BuildJob           *domain.BuildJob         `json:"buildJob,omitempty"`
	Training           TrainingState            `json:"training"`
}

// MarchState - марш, видимый игроку: свой или идущий на его поселение.
type MarchState struct {
	ID         string           `json:"id"`
	Type       domain.MarchType `json:"type"`
	Incoming   bool             `json:"incoming"`
	Units      map[string]int   `json:"units,omitempty"`
	TotalUnits int              `json:"totalUnits"`
	FromX      int              `json:"fromX"`
	FromY      int              `json:"fromY"`
	ToX        int              `json:"toX"`
	ToY        int              `json:"toY"`
	DepartUnix int64            `json:"departUnix"`
	ArriveUnix int64            `json:"arriveUnix"`
}

// PlayerState - состояние одного игрока целиком. ServerTimeUnix - момент
// снимка (as_of для ресурсов).
type PlayerState struct {
	ServerTimeUnix int64                 `json:"serverTimeUnix"`
	Settlements    []SettlementState     `json:"settlements"`
	Marches        []MarchState          `json:"marches"`
	Reports        []domain.BattleReport `json:"reports"`
}

// PlayerState собирает снимок состояния игрока: его поселения, его марши и
// чужие марши на его поселения.
func (e *Engine) PlayerState(playerID string, now int64) *PlayerState {
	st := &PlayerState{
		ServerTimeUnix: now,
		Settlements:    []SettlementState{},
		Marches:        []MarchState{},
		Reports:        []domain.BattleReport{},
	}
	p, ok := e.World.Players[playerID]
	if !ok {
		return st
	}
	st.Reports = make([]domain.BattleReport, 0, len(p.Reports))
	for i := len(p.Reports) - 1; i >= 0; i-- {
		r := *p.Reports[i]
		r.LootMilli = cloneMilliMap(r.LootMilli)
		st.Reports = append(st.Reports, r)
	}
	own := make(map[string]bool, len(p.SettlementIDs))
	for _, id := range p.SettlementIDs {
		if v, err := e.GetSettlementState(id, now); err == nil {
			st.Settlements = append(st.Settlements, *v)
			own[id] = true
		}
	}
	for _, m := range e.World.Marches {
		mine := m.PlayerID == playerID
		if !mine && !(own[m.TargetSettlementID] && m.Type != domain.MarchReturn) {
			continue
		}
		st.Marches = append(st.Marches, MarchState{
			ID:         m.ID,
			Type:       m.Type,
			Incoming:   !mine,
			Units:      cloneUnits(m.Units),
			TotalUnits: m.TotalUnits(),
			FromX:      m.FromX,
			FromY:      m.FromY,
			ToX:        m.ToX,
			ToY:        m.ToY,
			DepartUnix: m.DepartUnix,
			ArriveUnix: m.ArriveUnix,
		})
	}
	sort.Slice(st.Marches, func(i, j int) bool {
		a, b := st.Marches[i], st.Marches[j]
		if a.ArriveUnix != b.ArriveUnix {
			return a.ArriveUnix < b.ArriveUnix
		}
		return a.ID < b.ID
	})
	return st
}

func (e *Engine) availableCommonwealthUnits() []UnitInfo {
	out := make([]UnitInfo, 0, len(e.Cfg.Units.Units))
	for _, uc := range e.Cfg.Units.Units {
		if uc.Faction != "commonwealth" {
			continue
		}
		cost := make(map[string]int64, len(uc.Cost))
		for k, v := range uc.Cost {
			cost[k] = v
		}
		out = append(out, UnitInfo{
			ID:                uc.ID,
			Attack:            uc.Attack,
			Defense:           uc.Defense,
			SpeedCellsPerHour: uc.SpeedCellsPerHour,
			CarryCapacity:     uc.CarryCapacity,
			Upkeep:            uc.Upkeep,
			Cost:              cost,
			TrainSeconds:      uc.TrainSeconds,
			TrainBuilding:     uc.TrainBuilding,
			RequiredLevel:     uc.RequiredLevel,
		})
	}
	return out
}

// GetSettlementState returns a snapshot of one settlement. Resources are
// accrued and due construction, training and hunger checks are applied up to
// now on a copy: reading never changes the world.
func (e *Engine) GetSettlementState(settlementID string, now int64) (*SettlementState, error) {
	live, ok := e.World.Settlements[settlementID]
	if !ok {
		return nil, fmt.Errorf("unknown settlement %q", settlementID)
	}
	v := e.projectSettlement(live, now)
	fields := e.AvailableFields(v)
	buildings := e.AvailableBuildings(v)

	rates := e.productionRateAt(v, now)
	resources := make(map[string]ResourceState, len(e.Cfg.Resources.Resources))
	storage := make(map[string]StorageState, len(e.Cfg.Resources.Resources))
	for _, rc := range e.Cfg.Resources.Resources {
		resources[rc.ID] = ResourceState{
			AmountMilli: v.ResourcesMilli[rc.ID],
			RatePerHour: rates[rc.ID],
			Category:    rc.Category,
		}
		storage[rc.ID] = StorageState{
			CapMilli: e.storageCapMilli(v, rc.ID),
		}
	}
	units := make(map[string]int, len(e.Cfg.Units.Units))
	for _, uc := range e.Cfg.Units.Units {
		if uc.Faction == "commonwealth" {
			units[uc.ID] = v.Units[uc.ID]
		}
	}
	var job *domain.BuildJob
	if v.BuildJob != nil {
		c := *v.BuildJob
		c.EventID = ""
		job = &c
	}
	var reinfHere []ReinforcementInfo
	for _, originID := range sortedKeys(v.Reinforcements) {
		group := v.Reinforcements[originID]
		count := totalUnits(group)
		if count <= 0 {
			continue
		}
		info := ReinforcementInfo{
			SettlementID:   originID,
			SettlementName: e.settlementLabel(originID),
			Units:          cloneUnits(group),
			TotalUnits:     count,
		}
		if origin := e.World.Settlements[originID]; origin != nil {
			info.PlayerID = origin.PlayerID
			info.X = origin.X
			info.Y = origin.Y
		}
		reinfHere = append(reinfHere, info)
	}
	var reinfAway []ReinforcementInfo
	for _, otherID := range sortedKeys(e.World.Settlements) {
		other := e.World.Settlements[otherID]
		group := other.Reinforcements[v.ID]
		count := totalUnits(group)
		if count <= 0 {
			continue
		}
		reinfAway = append(reinfAway, ReinforcementInfo{
			SettlementID:   other.ID,
			SettlementName: e.settlementName(other),
			PlayerID:       other.PlayerID,
			X:              other.X,
			Y:              other.Y,
			Units:          cloneUnits(group),
			TotalUnits:     count,
		})
	}
	training := TrainingState{
		Remaining:      trainQueueRemaining(v.TrainQueue),
		NextFinishUnix: v.TrainNextFinishUnix,
	}
	if len(v.TrainQueue) > 0 {
		training.Queue = make([]TrainingOrderState, 0, len(v.TrainQueue))
		for _, ord := range v.TrainQueue {
			training.Queue = append(training.Queue, TrainingOrderState{
				UnitType:    ord.UnitType,
				Count:       ord.Count,
				UnitSeconds: e.Cfg.UnitByID[ord.UnitType].TrainSeconds,
			})
		}
		training.CurrentUnit = training.Queue[0].UnitType
		training.UnitSeconds = training.Queue[0].UnitSeconds
	}
	hungry := v.HungryUntilUnix > now
	var hungryUntil int64
	if hungry {
		hungryUntil = v.HungryUntilUnix
	}
	return &SettlementState{
		ID:                 v.ID,
		Name:               e.settlementName(v),
		X:                  v.X,
		Y:                  v.Y,
		Layout:             v.Layout,
		Resources:          resources,
		Storage:            storage,
		Fields:             fields,
		Buildings:          buildings,
		Units:              units,
		AvailableUnits:     e.availableCommonwealthUnits(),
		UpkeepPerHour:      e.upkeepPerHour(v),
		Hungry:             hungry,
		HungryUntilUnix:    hungryUntil,
		ReinforcementsHere: reinfHere,
		ReinforcementsAway: reinfAway,
		BuildJob:           job,
		Training:           training,
	}, nil
}
