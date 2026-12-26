package sim

import (
	"errors"
	"fmt"

	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/util"
)

// totalUnits возвращает суммарное количество юнитов в карте.
func totalUnits(m map[string]int) int {
	total := 0
	for _, n := range m {
		if n > 0 {
			total += n
		}
	}
	return total
}

func cloneUnits(src map[string]int) map[string]int {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]int, len(src))
	for k, v := range src {
		if v > 0 {
			dst[k] = v
		}
	}
	if len(dst) == 0 {
		return nil
	}
	return dst
}

func addUnit(m *map[string]int, unitType string, count int) {
	if count <= 0 {
		return
	}
	if *m == nil {
		*m = make(map[string]int)
	}
	(*m)[unitType] += count
}

func addUnits(dst *map[string]int, src map[string]int) {
	for uType, count := range src {
		addUnit(dst, uType, count)
	}
}

func subUnits(dst map[string]int, sub map[string]int) {
	for uType, loss := range sub {
		if loss <= 0 {
			continue
		}
		dst[uType] -= loss
		if dst[uType] <= 0 {
			delete(dst, uType)
		}
	}
}

// distributeUnitLosses распределяет losses потерь (или отзыва) внутри одного
// отряда пропорционально с floor, остаток раздаётся по 1 юниту в порядке
// sortedKeys(units).
func distributeUnitLosses(units map[string]int, losses int) map[string]int {
	total := totalUnits(units)
	if losses <= 0 || total <= 0 {
		return nil
	}
	if losses >= total {
		return cloneUnits(units)
	}
	keys := sortedKeys(units)
	out := make(map[string]int, len(keys))
	sum := 0
	for _, k := range keys {
		n := units[k]
		if n <= 0 {
			continue
		}
		l := n * losses / total
		out[k] = l
		sum += l
	}
	rem := losses - sum
	for _, k := range keys {
		if rem <= 0 {
			break
		}
		if out[k] < units[k] {
			out[k]++
			rem--
		}
	}
	for k, v := range out {
		if v <= 0 {
			delete(out, k)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (e *Engine) marchSpeed(units map[string]int) int64 {
	var minSpeed int64
	for _, uType := range sortedKeys(units) {
		if units[uType] <= 0 {
			continue
		}
		spd := e.Cfg.UnitByID[uType].SpeedCellsPerHour
		if spd <= 0 {
			continue
		}
		if minSpeed == 0 || spd < minSpeed {
			minSpeed = spd
		}
	}
	if minSpeed == 0 {
		if uc, ok := e.Cfg.UnitByID["militia"]; ok && uc.SpeedCellsPerHour > 0 {
			return uc.SpeedCellsPerHour
		}
		return 6
	}
	return minSpeed
}

func (e *Engine) carryCapacityMilli(units map[string]int) int64 {
	var total int64
	for uType, count := range units {
		if count <= 0 {
			continue
		}
		total += int64(count) * e.Cfg.UnitByID[uType].CarryCapacity * util.MilliPerUnit
	}
	return total
}

func (e *Engine) unitsAttackPower(units map[string]int) int64 {
	var power int64
	for uType, count := range units {
		if count <= 0 {
			continue
		}
		power += int64(count) * e.Cfg.UnitByID[uType].Attack
	}
	return power
}

func (e *Engine) unitsDefensePower(units map[string]int) int64 {
	var power int64
	for uType, count := range units {
		if count <= 0 {
			continue
		}
		power += int64(count) * e.Cfg.UnitByID[uType].Defense
	}
	return power
}

// wallDefenseModifierPerMille возвращает модификатор обороны поселения с
// учётом построенного укрепления (barricade). При нулевом уровне совпадает с
// DefenseModifierNoWallsPerMille.
func (e *Engine) wallDefenseModifierPerMille(v *domain.Settlement) int64 {
	base := e.Cfg.Combat.DefenseModifierNoWallsPerMille
	top := e.Cfg.Combat.DefenseModifierMaxWallsPerMille
	for _, bc := range e.Cfg.Buildings.Buildings {
		if !bc.IsWall {
			continue
		}
		lvl := v.Buildings[bc.ID]
		if lvl <= 0 || bc.MaxLevel <= 0 {
			continue
		}
		if lvl > bc.MaxLevel {
			lvl = bc.MaxLevel
		}
		return base + (top-base)*int64(lvl)/int64(bc.MaxLevel)
	}
	return base
}

// settlementDefensePower возвращает суммарное число защитников и итоговую
// силу обороны поселения с учётом подкреплений, укреплений и штрафа голода
// (-50% при HungryUntilUnix > now).
func (e *Engine) settlementDefensePower(v *domain.Settlement, now int64) (int, int64) {
	totalDef := totalUnits(v.Units)
	rawPower := e.unitsDefensePower(v.Units)
	for _, group := range v.Reinforcements {
		totalDef += totalUnits(group)
		rawPower += e.unitsDefensePower(group)
	}
	mod := e.wallDefenseModifierPerMille(v)
	defPower := rawPower * mod / 1000
	if v.HungryUntilUnix > now {
		defPower = defPower * 500 / 1000
	}
	return totalDef, defPower
}

func (e *Engine) campDefensePower(infantry int) int64 {
	uc := e.Cfg.UnitByID["militia"]
	return uc.Defense * int64(infantry) * e.Cfg.Combat.DefenseModifierNoWallsPerMille / 1000
}

// provisionPerUnit - тариф провианта (еда на юнита) по дистанции марша.
func (e *Engine) provisionPerUnit(distMilli int64) int64 {
	for _, t := range e.Cfg.Combat.ProvisionTiers {
		if t.MaxDistanceCells == 0 || distMilli <= t.MaxDistanceCells*util.MilliPerUnit {
			return t.FoodPerUnit
		}
	}
	return 0
}

// SendMarch отправляет отряд ополченцев (militia).
func (e *Engine) SendMarch(playerID, settlementID string, marchType domain.MarchType, toX, toY, units int, now int64) (string, error) {
	if units <= 0 {
		return "", errors.New("march units must be positive")
	}
	return e.SendMarchUnits(playerID, settlementID, marchType, toX, toY, map[string]int{"militia": units}, now)
}

// SendMarchUnits отправляет марш (атаку, набег или подкрепление) с произвольным
// составом юнитов Commonwealth из поселения. Провиант списывается при отправке.
func (e *Engine) SendMarchUnits(playerID, settlementID string, marchType domain.MarchType, toX, toY int, units map[string]int, now int64) (string, error) {
	if marchType != domain.MarchAttack && marchType != domain.MarchRaid && marchType != domain.MarchReinforce {
		return "", fmt.Errorf("march type must be %q, %q or %q", domain.MarchAttack, domain.MarchRaid, domain.MarchReinforce)
	}
	clean := make(map[string]int, len(units))
	for _, uType := range sortedKeys(units) {
		count := units[uType]
		if count < 0 {
			return "", fmt.Errorf("march unit count for %q must not be negative", uType)
		}
		if count == 0 {
			continue
		}
		uc, ok := e.Cfg.UnitByID[uType]
		if !ok {
			return "", fmt.Errorf("unknown unit %q", uType)
		}
		if uc.Faction != "commonwealth" {
			return "", fmt.Errorf("unit %q cannot be sent by player", uType)
		}
		clean[uType] = count
	}
	total := totalUnits(clean)
	if total <= 0 {
		return "", errors.New("march units must be positive")
	}

	v, err := e.ownedSettlement(playerID, settlementID)
	if err != nil {
		return "", err
	}
	e.advanceSettlement(v, now)
	for _, uType := range sortedKeys(clean) {
		need := clean[uType]
		have := v.Units[uType]
		if have < need {
			return "", fmt.Errorf("settlement %s: not enough %s: need %d, have %d", settlementID, uType, need, have)
		}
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
		if marchType == domain.MarchReinforce {
			target := e.World.Settlements[cell.SettlementID]
			if target == nil || target.PlayerID == "" {
				return "", errors.New("cannot reinforce an NPC settlement")
			}
		}
		targetSettlementID = cell.SettlementID
	default:
		return "", fmt.Errorf("no target at cell (%d,%d)", toX, toY)
	}

	distMilli := util.DistanceMilli(v.X, v.Y, toX, toY)
	provision := e.provisionPerUnit(distMilli) * int64(total) * util.MilliPerUnit
	if v.ResourcesMilli["food"] < provision {
		return "", fmt.Errorf("settlement %s: not enough food for provisions: need %d milli, have %d milli",
			settlementID, provision, v.ResourcesMilli["food"])
	}
	v.ResourcesMilli["food"] -= provision
	subUnits(v.Units, clean)
	if len(v.Units) == 0 {
		v.Units = nil
	}
	e.armHungerCheck(v, now)

	id := e.newID("m")
	e.addMarch(&domain.March{
		ID:                 id,
		PlayerID:           playerID,
		Type:               marchType,
		Units:              clean,
		FromX:              v.X,
		FromY:              v.Y,
		ToX:                toX,
		ToY:                toY,
		OriginSettlementID: settlementID,
		TargetSettlementID: targetSettlementID,
		TargetCampID:       targetCampID,
		DepartUnix:         now,
		ArriveUnix:         now + util.TravelSeconds(distMilli, e.marchSpeed(clean)),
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
// отряд разворачивается и идёт домой.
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
	e.advanceSettlement(origin, now)
	e.addCapped(origin, "food", m.ProvisionMilli)
	e.touchMarch(m)
	delete(e.World.Marches, marchID)

	elapsed := now - m.DepartUnix
	returnID := e.newID("m")
	e.addMarch(&domain.March{
		ID:                 returnID,
		PlayerID:           playerID,
		Type:               domain.MarchReturn,
		Units:              cloneUnits(m.Units),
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

// resolveMarch обрабатывает прибытие марша.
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
		e.sendSurvivorsHome(m, cloneUnits(m.Units), nil, now)
		return
	}
	e.advanceSettlement(v, now)
	if v.Reinforcements == nil {
		v.Reinforcements = make(map[string]map[string]int)
	}
	group := v.Reinforcements[m.OriginSettlementID]
	if len(m.Units) > 0 {
		addUnits(&group, m.Units)
	} else if m.Infantry > 0 {
		addUnit(&group, "militia", m.Infantry)
	}
	if len(group) > 0 {
		v.Reinforcements[m.OriginSettlementID] = group
	}
	e.armHungerCheck(v, now)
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
	group := from.Reinforcements[originSettlementID]
	stationed := totalUnits(group)
	if stationed <= 0 {
		return "", fmt.Errorf("no reinforcements from %q stationed in %q", originSettlementID, fromSettlementID)
	}
	if count == 0 {
		count = stationed
	}
	if count < 0 || count > stationed {
		return "", fmt.Errorf("invalid recall count %d (stationed %d)", count, stationed)
	}
	e.advanceSettlement(from, now)
	recalled := distributeUnitLosses(group, count)
	subUnits(group, recalled)
	if len(group) == 0 {
		delete(from.Reinforcements, originSettlementID)
	} else {
		from.Reinforcements[originSettlementID] = group
	}
	if len(from.Reinforcements) == 0 {
		from.Reinforcements = nil
	}
	e.armHungerCheck(from, now)

	distMilli := util.DistanceMilli(from.X, from.Y, origin.X, origin.Y)
	returnID := e.newID("m")
	e.addMarch(&domain.March{
		ID:                 returnID,
		PlayerID:           origin.PlayerID,
		Type:               domain.MarchReturn,
		Units:              recalled,
		FromX:              from.X,
		FromY:              from.Y,
		ToX:                origin.X,
		ToY:                origin.Y,
		OriginSettlementID: origin.ID,
		DepartUnix:         now,
		ArriveUnix:         now + util.TravelSeconds(distMilli, e.marchSpeed(recalled)),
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
	e.advanceSettlement(v, now)
	if len(m.Units) > 0 {
		addUnits(&v.Units, m.Units)
	} else if m.Infantry > 0 {
		addUnit(&v.Units, "militia", m.Infantry)
	}
	for _, resID := range sortedKeys(m.LootMilli) {
		e.addCapped(v, resID, m.LootMilli[resID])
	}
	e.armHungerCheck(v, now)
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

// MaxBattleReportsPerPlayer - сколько последних отчётов о боях хранится у
// каждого игрока в мире и снапшоте.
const MaxBattleReportsPerPlayer = 50

func cloneMilliMap(src map[string]int64) map[string]int64 {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]int64, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (e *Engine) addBattleReport(playerID string, r *domain.BattleReport) {
	if playerID == "" {
		return
	}
	p := e.World.Players[playerID]
	if p == nil {
		return
	}
	r.ID = e.newID("r")
	p.Reports = append(p.Reports, r)
	if len(p.Reports) > MaxBattleReportsPerPlayer {
		p.Reports = p.Reports[len(p.Reports)-MaxBattleReportsPerPlayer:]
	}
	e.touch(playerID)
}

func (e *Engine) marchUnitsForBattle(m *domain.March) map[string]int {
	if len(m.Units) > 0 {
		return cloneUnits(m.Units)
	}
	if m.Infantry > 0 {
		return map[string]int{"militia": m.Infantry}
	}
	return nil
}

// resolveCampBattle - прибытие марша игрока к лагерю мародёров. При победе
// выжившие забирают запас лагеря в пределах грузоподъёмности и идут домой.
func (e *Engine) resolveCampBattle(m *domain.March, now int64) {
	camp := e.World.Camps[m.TargetCampID]
	atkUnits := e.marchUnitsForBattle(m)
	if camp == nil {
		e.sendSurvivorsHome(m, atkUnits, nil, now)
		return
	}
	atkCount := totalUnits(atkUnits)
	atkPower := e.unitsAttackPower(atkUnits)
	campBefore := camp.Infantry
	defPower := e.campDefensePower(campBefore)
	out := ResolvePowerBattle(atkCount, campBefore, atkPower, defPower, m.Type,
		e.Cfg.Combat.RaidSuperiorityThresholdPerMille, e.Cfg.Combat.RaidLossFactorPerMille)
	e.logBattle(m, camp.ID, campBefore, out, now)
	camp.Infantry -= out.DefenderLosses

	atkLostMap := distributeUnitLosses(atkUnits, out.AttackerLosses)
	subUnits(atkUnits, atkLostMap)
	survivors := atkUnits
	var loot map[string]int64
	if out.AttackerWon && totalUnits(survivors) > 0 && len(camp.StockMilli) > 0 {
		loot = takeLoot(camp.StockMilli, e.carryCapacityMilli(survivors))
	}
	e.addBattleReport(m.PlayerID, &domain.BattleReport{
		TimeUnix:         now,
		Role:             domain.ReportRoleAttacker,
		MarchType:        m.Type,
		AttackerPlayerID: m.PlayerID,
		AttackerLabel:    e.settlementLabel(m.OriginSettlementID),
		AttackerX:        m.FromX,
		AttackerY:        m.FromY,
		DefenderLabel:    camp.ID,
		DefenderX:        camp.X,
		DefenderY:        camp.Y,
		AttackerSent:     atkCount,
		AttackerLosses:   out.AttackerLosses,
		DefenderTotal:    campBefore,
		DefenderLosses:   out.DefenderLosses,
		AttackerWon:      out.AttackerWon,
		LootMilli:        cloneMilliMap(loot),
	})
	e.sendSurvivorsHome(m, survivors, loot, now)
}

// applyDefenderLosses распределяет потери обороны между гарнизоном поселения
// и стоящими подкреплениями детерминированно (пропорционально с floor, остаток
// по 1 юниту: сначала хозяин, затем подкрепления по sortedKeys). Внутри каждого
// контингента потери распределяются по типам юнитов через distributeUnitLosses.
// Возвращает потери каждого подкрепления (originSettlementID -> losses).
func (e *Engine) applyDefenderLosses(v *domain.Settlement, losses, totalDef int) map[string]int {
	if losses <= 0 || totalDef <= 0 {
		return nil
	}
	originIDs := sortedKeys(v.Reinforcements)
	reinfLosses := make(map[string]int, len(originIDs))
	if losses >= totalDef {
		v.Units = nil
		for _, id := range originIDs {
			reinfLosses[id] = totalUnits(v.Reinforcements[id])
			if origin := e.World.Settlements[id]; origin != nil {
				e.touch(origin.PlayerID)
			}
		}
		v.Reinforcements = nil
		e.touch(v.PlayerID)
		return reinfLosses
	}

	hostCount := totalUnits(v.Units)
	hostLoss := hostCount * losses / totalDef
	sum := hostLoss
	for _, id := range originIDs {
		n := totalUnits(v.Reinforcements[id])
		l := n * losses / totalDef
		reinfLosses[id] = l
		sum += l
	}
	rem := losses - sum
	if rem > 0 && hostLoss < hostCount {
		hostLoss++
		rem--
	}
	for _, id := range originIDs {
		if rem <= 0 {
			break
		}
		if reinfLosses[id] < totalUnits(v.Reinforcements[id]) {
			reinfLosses[id]++
			rem--
		}
	}

	if hostLoss > 0 {
		subUnits(v.Units, distributeUnitLosses(v.Units, hostLoss))
		if len(v.Units) == 0 {
			v.Units = nil
		}
	}
	for _, id := range originIDs {
		l := reinfLosses[id]
		if l <= 0 {
			continue
		}
		group := v.Reinforcements[id]
		subUnits(group, distributeUnitLosses(group, l))
		if len(group) == 0 {
			delete(v.Reinforcements, id)
		} else {
			v.Reinforcements[id] = group
		}
		if origin := e.World.Settlements[id]; origin != nil {
			e.touch(origin.PlayerID)
		}
	}
	if len(v.Reinforcements) == 0 {
		v.Reinforcements = nil
	}
	e.touch(v.PlayerID)
	return reinfLosses
}

// resolveSettlementBattle - прибытие марша к поселению (мародёрская атака или PvP).
// При победе игрока выжившие грабят ресурсы поселения в пределах грузоподъёмности.
func (e *Engine) resolveSettlementBattle(m *domain.March, now int64) {
	v := e.World.Settlements[m.TargetSettlementID]
	if v == nil {
		e.sendSurvivorsHome(m, e.marchUnitsForBattle(m), nil, now)
		return
	}
	e.advanceSettlement(v, now)
	reinfBefore := make(map[string]int, len(v.Reinforcements))
	for _, originID := range sortedKeys(v.Reinforcements) {
		if n := totalUnits(v.Reinforcements[originID]); n > 0 {
			reinfBefore[originID] = n
		}
	}
	atkUnits := e.marchUnitsForBattle(m)
	atkCount := totalUnits(atkUnits)
	atkPower := e.unitsAttackPower(atkUnits)
	totalDef, defPower := e.settlementDefensePower(v, now)

	out := ResolvePowerBattle(atkCount, totalDef, atkPower, defPower, m.Type,
		e.Cfg.Combat.RaidSuperiorityThresholdPerMille, e.Cfg.Combat.RaidLossFactorPerMille)
	e.logBattle(m, v.ID, totalDef, out, now)
	reinfLosses := e.applyDefenderLosses(v, out.DefenderLosses, totalDef)

	subUnits(atkUnits, distributeUnitLosses(atkUnits, out.AttackerLosses))
	survivors := atkUnits
	var loot map[string]int64
	if m.OriginSettlementID != "" && out.AttackerWon && totalUnits(survivors) > 0 {
		loot = takeLoot(v.ResourcesMilli, e.carryCapacityMilli(survivors))
		for _, rc := range e.Cfg.Resources.Resources {
			if _, exists := v.ResourcesMilli[rc.ID]; !exists {
				v.ResourcesMilli[rc.ID] = 0
			}
		}
	}
	e.armHungerCheck(v, now)

	attackerLabel := e.settlementLabel(m.OriginSettlementID)
	if m.OriginSettlementID == "" {
		attackerLabel = m.OriginCampID
	}
	defenderLabel := e.settlementName(v)
	makeReport := func(role domain.ReportRole, ownBefore, ownLosses int) *domain.BattleReport {
		return &domain.BattleReport{
			TimeUnix:         now,
			Role:             role,
			MarchType:        m.Type,
			AttackerPlayerID: m.PlayerID,
			AttackerLabel:    attackerLabel,
			AttackerX:        m.FromX,
			AttackerY:        m.FromY,
			DefenderPlayerID: v.PlayerID,
			DefenderLabel:    defenderLabel,
			DefenderX:        v.X,
			DefenderY:        v.Y,
			AttackerSent:     atkCount,
			AttackerLosses:   out.AttackerLosses,
			DefenderTotal:    totalDef,
			DefenderLosses:   out.DefenderLosses,
			AttackerWon:      out.AttackerWon,
			LootMilli:        cloneMilliMap(loot),
			OwnBefore:        ownBefore,
			OwnLosses:        ownLosses,
		}
	}
	// Фиксированный порядок добавления отчётов сохраняет детерминизм id при реплее.
	if m.PlayerID != "" {
		e.addBattleReport(m.PlayerID, makeReport(domain.ReportRoleAttacker, 0, 0))
	}
	e.addBattleReport(v.PlayerID, makeReport(domain.ReportRoleDefender, 0, 0))

	type ownerTotals struct {
		before int
		losses int
	}
	reinfOwners := make(map[string]*ownerTotals)
	for _, originID := range sortedKeys(reinfBefore) {
		origin := e.World.Settlements[originID]
		if origin == nil || origin.PlayerID == "" || origin.PlayerID == v.PlayerID {
			continue
		}
		t := reinfOwners[origin.PlayerID]
		if t == nil {
			t = &ownerTotals{}
			reinfOwners[origin.PlayerID] = t
		}
		t.before += reinfBefore[originID]
		t.losses += reinfLosses[originID]
	}
	for _, ownerID := range sortedKeys(reinfOwners) {
		t := reinfOwners[ownerID]
		e.addBattleReport(ownerID, makeReport(domain.ReportRoleReinforcement, t.before, t.losses))
	}

	if m.OriginCampID != "" {
		if camp := e.World.Camps[m.OriginCampID]; camp != nil {
			camp.Infantry += totalUnits(survivors)
			// Лагерь без войск простаивает без события: вернувшиеся
			// выжившие снова ставят его в планировщик.
			if camp.EventID == "" {
				e.armCamp(camp, now)
			}
		}
		return
	}
	e.sendSurvivorsHome(m, survivors, loot, now)
}

// sendSurvivorsHome создаёт обратный марш для выживших, если они есть.
func (e *Engine) sendSurvivorsHome(m *domain.March, survivors map[string]int, loot map[string]int64, now int64) {
	if totalUnits(survivors) <= 0 {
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
		Units:              cloneUnits(survivors),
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
