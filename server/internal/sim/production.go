package sim

import (
	"fmt"
	"sort"

	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/util"
)

// HungerIntervalSeconds - интервал проверки статуса голода и его длительность
// (documentation/game-design.md, «Голод»).
const HungerIntervalSeconds int64 = 3600

// storageCapMilli возвращает индивидуальную вместимость склада для ресурса
// resourceID в милли-единицах. Базовое значение берётся из world.json, затем
// увеличивается построенными зданиями склада соответствующей категории.
func (e *Engine) storageCapMilli(v *domain.Settlement, resourceID string) int64 {
	rc := e.Cfg.ResourceByID[resourceID]
	var capUnits int64
	if rc.Category == domain.CategoryFood {
		capUnits = e.Cfg.World.StorageCapacityFood
	} else {
		capUnits = e.Cfg.World.StorageCapacityNonFood
	}
	for _, bc := range e.Cfg.Buildings.Buildings {
		if bc.StorageCategory != rc.Category {
			continue
		}
		if lvl := v.Buildings[bc.ID]; lvl > 0 {
			if c := bc.Levels[lvl-1].Capacity; c > capUnits {
				capUnits = c
			}
		}
	}
	return util.UnitsToMilli(capUnits)
}

// upkeepPerHour возвращает суммарное потребление еды в час для гарнизона
// поселения и всех стоящих в нём подкреплений.
func (e *Engine) upkeepPerHour(v *domain.Settlement) int64 {
	var total int64
	for uType, count := range v.Units {
		if count <= 0 {
			continue
		}
		total += int64(count) * e.Cfg.UnitByID[uType].Upkeep
	}
	for _, group := range v.Reinforcements {
		for uType, count := range group {
			if count <= 0 {
				continue
			}
			total += int64(count) * e.Cfg.UnitByID[uType].Upkeep
		}
	}
	return total
}

// settle досчитывает производство и прокорм поселения по прошедшему
// серверному времени (лениво, по формуле). Вызывается перед любым
// чтением/списанием ресурсов и перед изменением зданий или армии.
func (e *Engine) settle(v *domain.Settlement, now int64) {
	if now <= v.LastSettledUnix {
		return
	}
	if v.HungryUntilUnix > v.LastSettledUnix && v.HungryUntilUnix < now {
		e.settleSegment(v, v.HungryUntilUnix)
	}
	e.settleSegment(v, now)
}

func (e *Engine) settleSegment(v *domain.Settlement, toUnix int64) {
	if toUnix <= v.LastSettledUnix {
		return
	}
	dt := toUnix - v.LastSettledUnix
	rates := e.productionRateAt(v, v.LastSettledUnix)
	for _, rc := range e.Cfg.Resources.Resources {
		rate := rates[rc.ID]
		if rate > 0 {
			e.addCapped(v, rc.ID, util.AccrueMilli(util.PerHourToMilli(rate), dt))
		} else if rate < 0 {
			loss := util.AccrueMilli(util.PerHourToMilli(-rate), dt)
			v.ResourcesMilli[rc.ID] -= loss
			if v.ResourcesMilli[rc.ID] < 0 {
				v.ResourcesMilli[rc.ID] = 0
			}
		}
	}
	v.LastSettledUnix = toUnix
}

// buildingProduction возвращает, какой ресурс и сколько в час даёт здание с
// ключом key на уровне level; ресурс пуст, если здание ничего не производит.
func (e *Engine) buildingProduction(key string, level int) (string, int64) {
	if level <= 0 {
		return "", 0
	}
	bc, ok := e.Cfg.BuildingByID[key]
	if !ok || bc.ProductionResource == "" {
		return "", 0
	}
	return bc.ProductionResource, bc.Levels[level-1].ProductionPerHour
}

// productionRate возвращает чистую выработку поселения в час по каждому
// ресурсу на момент последнего расчёта (с учётом бонусов заводов, голода и
// прокорма войск, без учёта вместимости склада).
func (e *Engine) productionRate(v *domain.Settlement) map[string]int64 {
	return e.productionRateAt(v, v.LastSettledUnix)
}

// productionRateAt возвращает чистую выработку поселения в час на момент at.
func (e *Engine) productionRateAt(v *domain.Settlement, at int64) map[string]int64 {
	rates := make(map[string]int64, len(e.Cfg.Resources.Resources))
	bonus := make(map[string]int64)
	for _, rc := range e.Cfg.Resources.Resources {
		rates[rc.ID] = max(e.Cfg.World.BaseProductionPerHour, 0)
	}
	// Единственный источник правды по добыче ресурсных полей - срез v.Fields.
	for _, f := range v.Fields {
		if f.Level <= 0 {
			continue
		}
		if resource, perHour := e.buildingProduction(f.BuildingKey, f.Level); resource != "" {
			rates[resource] += perHour
		}
	}
	for key, level := range v.Buildings {
		if level <= 0 {
			continue
		}
		bc, ok := e.Cfg.BuildingByID[key]
		if !ok {
			continue
		}
		if !bc.IsField {
			if resource, perHour := e.buildingProduction(key, level); resource != "" {
				rates[resource] += perHour
			}
		}
		if bc.BonusResource != "" {
			bonus[bc.BonusResource] += bc.Levels[level-1].ProductionBonusPerMille
		}
	}
	hungry := v.HungryUntilUnix > at
	for _, rc := range e.Cfg.Resources.Resources {
		rate := rates[rc.ID]
		if b := bonus[rc.ID]; b > 0 && rate > 0 {
			rate = rate * (1000 + b) / 1000
		}
		if hungry && rc.Category != domain.CategoryFood {
			rate = rate * 500 / 1000
		}
		rates[rc.ID] = rate
	}
	rates["food"] -= e.upkeepPerHour(v)
	return rates
}

// addCapped добавляет ресурс с раздельным лимитом по вместимости склада для
// каждого ресурса (concrete, plastic, metal, food). При переполнении добыча
// этого ресурса останавливается и не блокирует остальные ресурсы.
func (e *Engine) addCapped(v *domain.Settlement, resourceID string, amountMilli int64) {
	if amountMilli <= 0 {
		return
	}
	capMilli := e.storageCapMilli(v, resourceID)
	free := capMilli - v.ResourcesMilli[resourceID]
	if free <= 0 {
		return
	}
	if amountMilli > free {
		amountMilli = free
	}
	v.ResourcesMilli[resourceID] += amountMilli
}

// spend атомарно списывает стоимость: сначала проверка всех ресурсов,
// потом списание. При нехватке состояние не меняется.
func (e *Engine) spend(v *domain.Settlement, cost map[string]int64, multiplier int64) error {
	keys := make([]string, 0, len(cost))
	for resID := range cost {
		keys = append(keys, resID)
	}
	sort.Strings(keys)
	for _, resID := range keys {
		need := cost[resID] * multiplier * util.MilliPerUnit
		if v.ResourcesMilli[resID] < need {
			return fmt.Errorf("settlement %s: insufficient %s: need %d milli, have %d milli",
				v.ID, resID, need, v.ResourcesMilli[resID])
		}
	}
	for _, resID := range keys {
		v.ResourcesMilli[resID] -= cost[resID] * multiplier * util.MilliPerUnit
	}
	return nil
}

// needsHungerCheck сообщает, требуется ли поселению периодическая проверка
// голода (активный голод, нулевая еда или отрицательный баланс еды).
func (e *Engine) needsHungerCheck(v *domain.Settlement, now int64) bool {
	if v.HungryUntilUnix > now {
		return true
	}
	if v.ResourcesMilli["food"] <= 0 {
		return true
	}
	return e.productionRateAt(v, now)["food"] < 0
}

// armHungerCheck ставит плановую часовую проверку голода, если поселение в
// ней нуждается и проверка ещё не запланирована.
func (e *Engine) armHungerCheck(v *domain.Settlement, now int64) {
	if !e.needsHungerCheck(v, now) {
		return
	}
	if v.HungerEventID != "" {
		return
	}
	at := now + HungerIntervalSeconds
	if v.HungryUntilUnix > now {
		at = v.HungryUntilUnix
	}
	v.HungerCheckUnix = at
	v.HungerEventID = e.schedule(domain.EventHungerCheck, v.ID, at)
}

// actHungerCheck обновляет статус голода поселения раз в час по событию
// планировщика (documentation/game-design.md, «Голод»).
func (e *Engine) actHungerCheck(v *domain.Settlement, now int64) {
	v.HungerEventID = ""
	v.HungerCheckUnix = 0
	wasHungry := v.HungryUntilUnix > 0
	e.advanceSettlement(v, now)
	if v.ResourcesMilli["food"] <= 0 {
		v.HungryUntilUnix = now + HungerIntervalSeconds
		e.touch(v.PlayerID)
	} else {
		v.HungryUntilUnix = 0
		if wasHungry {
			e.touch(v.PlayerID)
		}
	}
	e.armHungerCheck(v, now)
}
