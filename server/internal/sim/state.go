// Package sim provides game simulation logic for Inspired Kingdoms.
package sim

import (
	"fmt"
	"sort"

	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/util"
)

// Состояние, которое видит клиент. Все типы здесь - снимок: ни одна ссылка не
// ведёт в изменяемое состояние мира, поэтому актор симуляции отдаёт снимок
// сессии, а та сериализует его в своей горутине (documentation/architecture.md,
// «Конкурентная модель»). Cost в BuildingInfo ссылается на конфиг, который
// после загрузки не меняется.

// ResourceState - запас ресурса на момент снимка и скорость его производства.
type ResourceState struct {
	AmountMilli int64  `json:"amountMilli"`
	RatePerHour int64  `json:"ratePerHour"`
	Category    string `json:"category"`
}

// StorageState - вместимость склада одной категории, общая для её ресурсов.
type StorageState struct {
	CapMilli int64 `json:"capMilli"`
}

// TrainingState - очередь тренировки. Клиент сам считает готовых юнитов:
// следующий готов в NextFinishUnix, каждый дальше - через UnitSeconds.
type TrainingState struct {
	Remaining      int   `json:"remaining"`
	NextFinishUnix int64 `json:"nextFinishUnix"`
	UnitSeconds    int64 `json:"unitSeconds"`
}

// ReinforcementInfo - сводка по подкреплению: в своём поселении (откуда
// пришло) или в чужом (где стоит).
type ReinforcementInfo struct {
	SettlementID string `json:"settlementId"`
	PlayerID     string `json:"playerId"`
	X            int    `json:"x"`
	Y            int    `json:"y"`
	Infantry     int    `json:"infantry"`
}

// SettlementState - снимок своего поселения игрока.
type SettlementState struct {
	ID                 string                   `json:"id"`
	X                  int                      `json:"x"`
	Y                  int                      `json:"y"`
	Resources          map[string]ResourceState `json:"resources"`
	Storage            map[string]StorageState  `json:"storage"`
	Buildings          []BuildingInfo           `json:"buildings"`
	StationedInfantry  int                      `json:"stationedInfantry"`
	ReinforcementsHere []ReinforcementInfo      `json:"reinforcementsHere,omitempty"`
	ReinforcementsAway []ReinforcementInfo      `json:"reinforcementsAway,omitempty"`
	BuildJob           *domain.BuildJob         `json:"buildJob,omitempty"`
	Training           TrainingState            `json:"training"`
}

// MarchState - марш, видимый игроку: свой или идущий на его поселение.
// Incoming отмечает чужой марш на поселение игрока.
type MarchState struct {
	ID         string           `json:"id"`
	Type       domain.MarchType `json:"type"`
	Incoming   bool             `json:"incoming"`
	Infantry   int              `json:"infantry"`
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
// чужие марши на его поселения. Туман войны не реализован: входящие марши
// видны сразу с отправки.
// Parameters:
//   - playerID: id игрока
//   - now: серверное время
//
// Returns: снимок; у неизвестного игрока списки пустые.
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
			Infantry:   m.Infantry,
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

// GetSettlementState returns a snapshot of one settlement. Resources are
// accrued and due construction and training are applied up to now on a copy:
// reading never changes the world (journal replay depends on it).
//
// Parameters:
//   - settlementID: settlement identifier
//   - now: current server unix timestamp
//
// Returns: SettlementState pointer or error if settlement not found.
func (e *Engine) GetSettlementState(settlementID string, now int64) (*SettlementState, error) {
	live, ok := e.World.Settlements[settlementID]
	if !ok {
		return nil, fmt.Errorf("unknown settlement %q", settlementID)
	}
	v := e.projectSettlement(live, now)
	buildings := e.AvailableBuildings(v)

	rates := e.productionRate(v)
	resources := make(map[string]ResourceState, len(e.Cfg.Resources.Resources))
	for _, rc := range e.Cfg.Resources.Resources {
		resources[rc.ID] = ResourceState{
			AmountMilli: v.ResourcesMilli[rc.ID],
			RatePerHour: rates[rc.ID],
			Category:    rc.Category,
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
		count := v.Reinforcements[originID]
		if count <= 0 {
			continue
		}
		info := ReinforcementInfo{SettlementID: originID, Infantry: count}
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
		count := other.Reinforcements[v.ID]
		if count <= 0 {
			continue
		}
		reinfAway = append(reinfAway, ReinforcementInfo{
			SettlementID: other.ID,
			PlayerID:     other.PlayerID,
			X:            other.X,
			Y:            other.Y,
			Infantry:     count,
		})
	}
	return &SettlementState{
		ID:        v.ID,
		X:         v.X,
		Y:         v.Y,
		Resources: resources,
		Storage: map[string]StorageState{
			domain.CategoryFood:    {CapMilli: util.UnitsToMilli(e.Cfg.World.StorageCapacityFood)},
			domain.CategoryNonFood: {CapMilli: util.UnitsToMilli(e.Cfg.World.StorageCapacityNonFood)},
		},
		Buildings:          buildings,
		StationedInfantry:  v.StationedInfantry,
		ReinforcementsHere: reinfHere,
		ReinforcementsAway: reinfAway,
		BuildJob:           job,
		Training: TrainingState{
			Remaining:      v.TrainQueueRemaining,
			NextFinishUnix: v.TrainNextFinishUnix,
			UnitSeconds:    e.Cfg.UnitByID["militia"].TrainSeconds,
		},
	}, nil
}
