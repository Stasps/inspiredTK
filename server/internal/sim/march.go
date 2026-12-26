package sim

import (
	"errors"
	"fmt"

	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/util"
)

// provisionPerUnit - тариф провианта (еда на юнита) по дистанции марша.
func (e *Engine) provisionPerUnit(distMilli int64) int64 {
	for _, t := range e.Cfg.Combat.ProvisionTiers {
		if t.MaxDistanceCells == 0 || distMilli <= t.MaxDistanceCells*util.MilliPerUnit {
			return t.FoodPerUnit
		}
	}
	return 0
}

// SendMarch отправляет марш (атаку, набег или подкрепление) из поселения на
// клетку с лагерем мародёров или чужим поселением. Провиант списывается при
// отправке (documentation/game-design.md, «Марши и провиант»).
//
// Returns: id созданного марша.
func (e *Engine) SendMarch(playerID, settlementID string, marchType domain.MarchType, toX, toY, units int, now int64) (string, error) {
	if marchType != domain.MarchAttack && marchType != domain.MarchRaid && marchType != domain.MarchReinforce {
		return "", fmt.Errorf("march type must be %q, %q or %q", domain.MarchAttack, domain.MarchRaid, domain.MarchReinforce)
	}
	if units <= 0 {
		return "", errors.New("march units must be positive")
	}
	v, err := e.ownedSettlement(playerID, settlementID)
	if err != nil {
		return "", err
	}
	e.applyConstruction(v, now)
	e.applyTraining(v, now)
	if v.StationedInfantry < units {
		return "", fmt.Errorf("settlement %s: not enough infantry: need %d, have %d", settlementID, units, v.StationedInfantry)
	}
	cell := e.World.CellAt(toX, toY)
	if cell == nil {
		return "", fmt.Errorf("target cell (%d,%d) is outside the map", toX, toY)
	}
	var targetSettlementID, targetCampID string
	switch {
	case cell.CampID != "":
		if marchType == domain.MarchReinforce {
			return "", errors.New("cannot reinforce a marauder camp")
		}
		targetCampID = cell.CampID
	case cell.SettlementID != "":
		if cell.SettlementID == settlementID {
			return "", errors.New("cannot march on own settlement")
		}
		targetSettlementID = cell.SettlementID
	default:
		return "", fmt.Errorf("no target at cell (%d,%d)", toX, toY)
	}
	distMilli := util.DistanceMilli(v.X, v.Y, toX, toY)
	provision := e.provisionPerUnit(distMilli) * int64(units) * util.MilliPerUnit
	e.settle(v, now)
	if v.ResourcesMilli["food"] < provision {
		return "", fmt.Errorf("settlement %s: not enough food for provisions: need %d milli, have %d milli",
			settlementID, provision, v.ResourcesMilli["food"])
	}
	v.ResourcesMilli["food"] -= provision
	v.StationedInfantry -= units

	id := e.newID("m")
	e.addMarch(&domain.March{
		ID:                 id,
		PlayerID:           playerID,
		Type:               marchType,
		Infantry:           units,
		FromX:              v.X,
		FromY:              v.Y,
		ToX:                toX,
		ToY:                toY,
		OriginSettlementID: settlementID,
		TargetSettlementID: targetSettlementID,
		TargetCampID:       targetCampID,
		DepartUnix:         now,
		ArriveUnix:         now + util.TravelSeconds(distMilli, e.Cfg.UnitByID["militia"].SpeedCellsPerHour),
		ProvisionMilli:     provision,
	})
	return id, nil
}

// addMarch регистрирует марш в мире и ставит событие его прибытия.
func (e *Engine) addMarch(m *domain.March) {
	m.EventID = e.schedule(domain.EventMarchArrive, m.ID, m.ArriveUnix)
	e.World.Marches[m.ID] = m
	e.touchMarch(m)
}

// CancelMarch отменяет марш до прибытия: провиант возвращается в поселение,
// отряд разворачивается и идёт домой (documentation/game-design.md, «Марши и провиант»).
func (e *Engine) CancelMarch(playerID, marchID string, now int64) error {
	m, ok := e.World.Marches[marchID]
	if !ok {
		return fmt.Errorf("unknown march %q", marchID)
	}
	if m.PlayerID != playerID {
		return fmt.Errorf("march %q does not belong to player %q", marchID, playerID)
	}
	if m.Type == domain.MarchReturn {
		return fmt.Errorf("march %q is a return march and cannot be cancelled", marchID)
	}
	if now >= m.ArriveUnix {
		return fmt.Errorf("march %q has already arrived", marchID)
	}
	origin := e.World.Settlements[m.OriginSettlementID]
	if origin == nil {
		return fmt.Errorf("march %q: origin settlement %q is gone", marchID, m.OriginSettlementID)
	}
	e.settle(origin, now)
	e.addCapped(origin, "food", m.ProvisionMilli)
	e.touchMarch(m)
	delete(e.World.Marches, marchID)

	elapsed := now - m.DepartUnix
	returnID := e.newID("m")
	e.addMarch(&domain.March{
		ID:                 returnID,
		PlayerID:           playerID,
		Type:               domain.MarchReturn,
		Infantry:           m.Infantry,
		FromX:              m.ToX,
		FromY:              m.ToY,
		ToX:                origin.X,
		ToY:                origin.Y,
		OriginSettlementID: origin.ID,
		DepartUnix:         now,
		ArriveUnix:         now + elapsed,
	})
	return nil
}

// resolveMarch обрабатывает прибытие марша. Вызывается планировщиком по
// событию march_arrive; now - время прибытия (FireUnix события).
func (e *Engine) resolveMarch(m *domain.March, now int64) {
	if m.Type == domain.MarchReturn {
		e.resolveReturn(m, now)
		return
	}
	if m.Type == domain.MarchReinforce {
		e.resolveReinforce(m, now)
		return
	}
	if m.TargetCampID != "" {
		e.resolveCampBattle(m, now)
		return
	}
	e.resolveSettlementBattle(m, now)
}

// resolveReinforce размещает прибывшее подкрепление в целевом поселении.
func (e *Engine) resolveReinforce(m *domain.March, now int64) {
	v := e.World.Settlements[m.TargetSettlementID]
	if v == nil {
		e.sendSurvivorsHome(m, m.Infantry, nil, now)
		return
	}
	if v.Reinforcements == nil {
		v.Reinforcements = make(map[string]int)
	}
	v.Reinforcements[m.OriginSettlementID] += m.Infantry
	e.touch(m.PlayerID)
	e.touch(v.PlayerID)
}

// RecallReinforcement отзывает подкрепление (полностью при count == 0) и
// отправляет его обратным маршем в родное поселение. Вызывать может владелец
// войск или хозяин поселения, где они стоят.
func (e *Engine) RecallReinforcement(playerID, fromSettlementID, originSettlementID string, count int, now int64) (string, error) {
	from := e.World.Settlements[fromSettlementID]
	if from == nil {
		return "", fmt.Errorf("unknown settlement %q", fromSettlementID)
	}
	origin := e.World.Settlements[originSettlementID]
	if origin == nil {
		return "", fmt.Errorf("unknown origin settlement %q", originSettlementID)
	}
	if playerID != origin.PlayerID && playerID != from.PlayerID {
		return "", fmt.Errorf("player %q cannot recall reinforcements from %q to %q", playerID, fromSettlementID, originSettlementID)
	}
	stationed := from.Reinforcements[originSettlementID]
	if stationed <= 0 {
		return "", fmt.Errorf("no reinforcements from %q stationed in %q", originSettlementID, fromSettlementID)
	}
	if count == 0 {
		count = stationed
	}
	if count < 0 || count > stationed {
		return "", fmt.Errorf("invalid recall count %d (stationed %d)", count, stationed)
	}
	from.Reinforcements[originSettlementID] -= count
	if from.Reinforcements[originSettlementID] == 0 {
		delete(from.Reinforcements, originSettlementID)
	}
	if len(from.Reinforcements) == 0 {
		from.Reinforcements = nil
	}
	returnID := e.newID("m")
	e.addMarch(&domain.March{
		ID:                 returnID,
		PlayerID:           origin.PlayerID,
		Type:               domain.MarchReturn,
		Infantry:           count,
		FromX:              from.X,
		FromY:              from.Y,
		ToX:                origin.X,
		ToY:                origin.Y,
		OriginSettlementID: origin.ID,
		DepartUnix:         now,
		ArriveUnix:         now + e.travelSeconds(from.X, from.Y, origin.X, origin.Y),
	})
	e.touch(from.PlayerID)
	e.touch(origin.PlayerID)
	return returnID, nil
}

// resolveReturn возвращает отряд домой: юниты в гарнизон, добыча на склад.
func (e *Engine) resolveReturn(m *domain.March, now int64) {
	v := e.World.Settlements[m.OriginSettlementID]
	if v == nil {
		return
	}
	e.settle(v, now)
	v.StationedInfantry += m.Infantry
	for _, resID := range sortedKeys(m.LootMilli) {
		e.addCapped(v, resID, m.LootMilli[resID])
	}
}

// takeLoot забирает из stock не больше capacityMilli милли-единиц ресурсов:
// при нехватке грузоподъёмности доли берутся пропорционально (целочисленный
// floor), остаток делится по 1 милли-единице в отсортированном порядке ключей.
// Взятое вычитается из stock, опустевшие ключи удаляются.
func takeLoot(stock map[string]int64, capacityMilli int64) map[string]int64 {
	if capacityMilli <= 0 || len(stock) == 0 {
		return nil
	}
	keys := sortedKeys(stock)
	var total int64
	for _, k := range keys {
		if stock[k] > 0 {
			total += stock[k]
		}
	}
	if total <= 0 {
		return nil
	}
	loot := make(map[string]int64, len(keys))
	if total <= capacityMilli {
		for _, k := range keys {
			if stock[k] > 0 {
				loot[k] = stock[k]
			}
			delete(stock, k)
		}
		return loot
	}
	var takenSum int64
	for _, k := range keys {
		if stock[k] <= 0 {
			continue
		}
		take := stock[k] * capacityMilli / total
		loot[k] = take
		takenSum += take
	}
	rem := capacityMilli - takenSum
	for _, k := range keys {
		if rem <= 0 {
			break
		}
		if stock[k] <= 0 {
			continue
		}
		avail := stock[k] - loot[k]
		if avail <= 0 {
			continue
		}
		add := rem
		if add > avail {
			add = avail
		}
		loot[k] += add
		rem -= add
	}
	for _, k := range keys {
		taken := loot[k]
		if taken <= 0 {
			delete(loot, k)
			continue
		}
		stock[k] -= taken
		if stock[k] <= 0 {
			delete(stock, k)
		}
	}
	if len(loot) == 0 {
		return nil
	}
	return loot
}

// resolveCampBattle - прибытие марша игрока к лагерю мародёров. При победе
// выжившие забирают запас лагеря в пределах грузоподъёмности и идут домой.
func (e *Engine) resolveCampBattle(m *domain.March, now int64) {
	camp := e.World.Camps[m.TargetCampID]
	if camp == nil {
		e.sendSurvivorsHome(m, m.Infantry, nil, now)
		return
	}
	out := ResolveBattle(m.Infantry, camp.Infantry, m.Type, e.battleParams())
	e.logBattle(m, camp.ID, camp.Infantry, out, now)
	camp.Infantry -= out.DefenderLosses
	survivors := m.Infantry - out.AttackerLosses
	var loot map[string]int64
	if out.AttackerWon && survivors > 0 && len(camp.StockMilli) > 0 {
		capacityMilli := int64(survivors) * e.Cfg.UnitByID["militia"].CarryCapacity * util.MilliPerUnit
		loot = takeLoot(camp.StockMilli, capacityMilli)
	}
	e.sendSurvivorsHome(m, survivors, loot, now)
}

func totalReinforcements(v *domain.Settlement) int {
	total := 0
	for _, n := range v.Reinforcements {
		if n > 0 {
			total += n
		}
	}
	return total
}

// applyDefenderLosses распределяет потери обороны между гарнизоном поселения
// и стоящими подкреплениями детерминированно (пропорционально с floor, остаток
// по 1 юниту: сначала хозяин, затем подкрепления по sortedKeys).
func (e *Engine) applyDefenderLosses(v *domain.Settlement, losses, totalDef int) {
	if losses <= 0 || totalDef <= 0 {
		return
	}
	originIDs := sortedKeys(v.Reinforcements)
	if losses >= totalDef {
		v.StationedInfantry = 0
		for _, id := range originIDs {
			if origin := e.World.Settlements[id]; origin != nil {
				e.touch(origin.PlayerID)
			}
		}
		v.Reinforcements = nil
		e.touch(v.PlayerID)
		return
	}

	hostLoss := v.StationedInfantry * losses / totalDef
	reinfLosses := make(map[string]int, len(originIDs))
	sum := hostLoss
	for _, id := range originIDs {
		l := v.Reinforcements[id] * losses / totalDef
		reinfLosses[id] = l
		sum += l
	}
	rem := losses - sum
	if rem > 0 && hostLoss < v.StationedInfantry {
		hostLoss++
		rem--
	}
	for _, id := range originIDs {
		if rem <= 0 {
			break
		}
		if reinfLosses[id] < v.Reinforcements[id] {
			reinfLosses[id]++
			rem--
		}
	}

	v.StationedInfantry -= hostLoss
	for _, id := range originIDs {
		l := reinfLosses[id]
		if l <= 0 {
			continue
		}
		v.Reinforcements[id] -= l
		if v.Reinforcements[id] <= 0 {
			delete(v.Reinforcements, id)
		}
		if origin := e.World.Settlements[id]; origin != nil {
			e.touch(origin.PlayerID)
		}
	}
	if len(v.Reinforcements) == 0 {
		v.Reinforcements = nil
	}
	e.touch(v.PlayerID)
}

// resolveSettlementBattle - прибытие марша к поселению (мародёрская атака или PvP).
// Выжившие мародёры возвращаются в лагерь, выжившие игроки - домой.
func (e *Engine) resolveSettlementBattle(m *domain.March, now int64) {
	v := e.World.Settlements[m.TargetSettlementID]
	if v == nil {
		e.sendSurvivorsHome(m, m.Infantry, nil, now)
		return
	}
	e.applyTraining(v, now)
	totalDef := v.StationedInfantry + totalReinforcements(v)
	out := ResolveBattle(m.Infantry, totalDef, m.Type, e.battleParams())
	e.logBattle(m, v.ID, totalDef, out, now)
	e.applyDefenderLosses(v, out.DefenderLosses, totalDef)
	survivors := m.Infantry - out.AttackerLosses
	if m.OriginCampID != "" {
		if camp := e.World.Camps[m.OriginCampID]; camp != nil {
			camp.Infantry += survivors
			// Лагерь без войск простаивает без события: вернувшиеся
			// выжившие снова ставят его в планировщик.
			if camp.EventID == "" {
				e.armCamp(camp, now)
			}
		}
		return
	}
	e.sendSurvivorsHome(m, survivors, nil, now)
}

// sendSurvivorsHome создаёт обратный марш для выживших, если они есть.
func (e *Engine) sendSurvivorsHome(m *domain.March, survivors int, loot map[string]int64, now int64) {
	if survivors <= 0 {
		return
	}
	origin := e.World.Settlements[m.OriginSettlementID]
	if origin == nil {
		return
	}
	travel := m.ArriveUnix - m.DepartUnix
	returnID := e.newID("m")
	e.addMarch(&domain.March{
		ID:                 returnID,
		PlayerID:           m.PlayerID,
		Type:               domain.MarchReturn,
		Infantry:           survivors,
		FromX:              m.ToX,
		FromY:              m.ToY,
		ToX:                origin.X,
		ToY:                origin.Y,
		OriginSettlementID: origin.ID,
		DepartUnix:         now,
		ArriveUnix:         now + travel,
		LootMilli:          loot,
	})
}
