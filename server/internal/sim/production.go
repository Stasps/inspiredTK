package sim

import (
	"fmt"
	"sort"

	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/util"
)

// settle досчитывает производство поселения по прошедшему серверному времени
// (лениво, по формуле - не циклом по тикам, см. documentation/quality-attributes.md).
// Вызывается перед любым чтением/списанием ресурсов поселения, поэтому
// начисление и трата атомарны в одном расчёте - без дюпов.
// Порядок обхода зданий отсортирован: итог при переполнении склада
// детерминирован.
func (e *Engine) settle(v *domain.Settlement, now int64) {
	if now <= v.LastSettledUnix {
		return
	}
	dt := now - v.LastSettledUnix
	// Базовая выработка: каждая поселение производит немного каждого ресурса
	// даже без зданий (documentation/game-design.md, MVP-0).
	if base := e.Cfg.World.BaseProductionPerHour; base > 0 {
		baseMilli := util.PerHourToMilli(base)
		for _, rc := range e.Cfg.Resources.Resources {
			e.addCapped(v, rc.ID, util.AccrueMilli(baseMilli, dt))
		}
	}
	keys := sortedKeys(v.Buildings)
	for _, key := range keys {
		resource, perHour := e.buildingProduction(key, v.Buildings[key])
		if resource == "" {
			continue
		}
		e.addCapped(v, resource, util.AccrueMilli(util.PerHourToMilli(perHour), dt))
	}
	v.LastSettledUnix = now
}

// buildingProduction возвращает, какой ресурс и сколько в час даёт здание с
// ключом key на уровне level; ресурс пуст, если здание ничего не производит.
// Общая для начисления (settle) и скорости в состоянии (productionRate).
func (e *Engine) buildingProduction(key string, level int) (string, int64) {
	if level <= 0 {
		return "", 0
	}
	base, resource := parseBuildingKey(key)
	bc, ok := e.Cfg.BuildingByID[base]
	if !ok {
		return "", 0
	}
	if !bc.IsMine {
		resource = bc.ProductionResource
	}
	if resource == "" {
		return "", 0
	}
	return resource, bc.Levels[level-1].ProductionPerHour
}

// productionRate - производство поселения в час по каждому ресурсу: базовое
// из конфига мира плюс здания, без учёта вместимости склада.
func (e *Engine) productionRate(v *domain.Settlement) map[string]int64 {
	rates := make(map[string]int64, len(e.Cfg.Resources.Resources))
	for _, rc := range e.Cfg.Resources.Resources {
		rates[rc.ID] = max(e.Cfg.World.BaseProductionPerHour, 0)
	}
	for key, level := range v.Buildings {
		if resource, perHour := e.buildingProduction(key, level); resource != "" {
			rates[resource] += perHour
		}
	}
	return rates
}

// addCapped добавляет ресурс с обрезкой по вместимости склада своей категории
// (продовольственный / непродовольственный, общий объём внутри категории).
// Переполнение в MVP-0 обрезается; гниение - MVP-1.
func (e *Engine) addCapped(v *domain.Settlement, resourceID string, amountMilli int64) {
	if amountMilli <= 0 {
		return
	}
	category := e.Cfg.ResourceByID[resourceID].Category
	var capMilli int64
	if category == domain.CategoryFood {
		capMilli = util.UnitsToMilli(e.Cfg.World.StorageCapacityFood)
	} else {
		capMilli = util.UnitsToMilli(e.Cfg.World.StorageCapacityNonFood)
	}
	var total int64
	for _, rc := range e.Cfg.Resources.Resources {
		if rc.Category == category {
			total += v.ResourcesMilli[rc.ID]
		}
	}
	free := capMilli - total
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
