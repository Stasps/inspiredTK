package sim

import (
	"errors"
	"fmt"

	"inspiredtk/server/internal/domain"
)

// StartConstruction ставит улучшение здания в очередь строительства.
// Ключ здания - id из конфига.
func (e *Engine) StartConstruction(playerID, settlementID, buildingKey string, now int64) error {
	v, err := e.ownedSettlement(playerID, settlementID)
	if err != nil {
		return err
	}
	return e.startConstruction(v, buildingKey, now)
}

// effectiveBuildingLevel возвращает уровень внутреннего здания либо
// максимальный уровень среди всех ресурсных полей этого типа в поселении.
func (e *Engine) effectiveBuildingLevel(v *domain.Settlement, buildingID string) int {
	if bc, ok := e.Cfg.BuildingByID[buildingID]; ok && bc.IsField {
		maxLvl := 0
		for _, f := range v.Fields {
			if f.BuildingKey == buildingID && f.Level > maxLvl {
				maxLvl = f.Level
			}
		}
		return maxLvl
	}
	return v.Buildings[buildingID]
}

// startConstruction - тело StartConstruction без проверки владения.
func (e *Engine) startConstruction(v *domain.Settlement, buildingKey string, now int64) error {
	bc, ok := e.Cfg.BuildingByID[buildingKey]
	if !ok {
		return fmt.Errorf("unknown building %q", buildingKey)
	}
	if bc.IsField {
		return fmt.Errorf("building %q is a resource field: use upgrade_field", buildingKey)
	}
	e.advanceSettlement(v, now)
	if v.BuildJob != nil {
		return fmt.Errorf("settlement %s: build queue is busy", v.ID)
	}
	current := v.Buildings[buildingKey]
	if current >= bc.MaxLevel {
		return fmt.Errorf("settlement %s: building %q already at max level %d", v.ID, buildingKey, bc.MaxLevel)
	}
	for _, reqID := range sortedKeys(bc.Requires) {
		reqLvl := bc.Requires[reqID]
		if e.effectiveBuildingLevel(v, reqID) < reqLvl {
			return fmt.Errorf("settlement %s: building %q requires %s level %d", v.ID, buildingKey, reqID, reqLvl)
		}
	}
	target := current + 1
	lvl := bc.Levels[target-1]
	if err := e.spend(v, lvl.Cost, 1); err != nil {
		return err
	}
	finish := now + e.effectiveBuildSeconds(v, lvl.BuildSeconds)
	v.BuildJob = &domain.BuildJob{
		BuildingKey: buildingKey,
		FieldIndex:  -1,
		TargetLevel: target,
		StartUnix:   now,
		FinishUnix:  finish,
		EventID:     e.schedule(domain.EventBuildFinish, v.ID, finish),
	}
	e.armHungerCheck(v, now)
	e.touch(v.PlayerID)
	return nil
}

// StartFieldConstruction ставит улучшение слота ресурсного поля fieldIndex
// (0..17) в единую очередь строительства поселения.
func (e *Engine) StartFieldConstruction(playerID, settlementID string, fieldIndex int, now int64) error {
	v, err := e.ownedSettlement(playerID, settlementID)
	if err != nil {
		return err
	}
	if fieldIndex < 0 || fieldIndex >= len(v.Fields) {
		return fmt.Errorf("settlement %s: field index %d out of range [0, %d)", v.ID, fieldIndex, len(v.Fields))
	}
	e.advanceSettlement(v, now)
	if v.BuildJob != nil {
		return fmt.Errorf("settlement %s: build queue is busy", v.ID)
	}
	field := v.Fields[fieldIndex]
	bc, ok := e.Cfg.BuildingByID[field.BuildingKey]
	if !ok {
		return fmt.Errorf("unknown field building %q", field.BuildingKey)
	}
	if field.Level >= bc.MaxLevel {
		return fmt.Errorf("settlement %s: field %d (%s) already at max level %d", v.ID, fieldIndex, field.BuildingKey, bc.MaxLevel)
	}
	for _, reqID := range sortedKeys(bc.Requires) {
		reqLvl := bc.Requires[reqID]
		if e.effectiveBuildingLevel(v, reqID) < reqLvl {
			return fmt.Errorf("settlement %s: field %q requires %s level %d", v.ID, field.BuildingKey, reqID, reqLvl)
		}
	}
	target := field.Level + 1
	lvl := bc.Levels[target-1]
	if err := e.spend(v, lvl.Cost, 1); err != nil {
		return err
	}
	finish := now + e.effectiveBuildSeconds(v, lvl.BuildSeconds)
	v.BuildJob = &domain.BuildJob{
		BuildingKey: field.BuildingKey,
		FieldIndex:  fieldIndex,
		TargetLevel: target,
		StartUnix:   now,
		FinishUnix:  finish,
		EventID:     e.schedule(domain.EventBuildFinish, v.ID, finish),
	}
	e.armHungerCheck(v, now)
	e.touch(v.PlayerID)
	return nil
}

// UpgradeField - алиас StartFieldConstruction для обработчика команд.
func (e *Engine) UpgradeField(playerID, settlementID string, fieldIndex int, now int64) error {
	return e.StartFieldConstruction(playerID, settlementID, fieldIndex, now)
}

// effectiveBuildSeconds применяет ускорение строительства от уровня штаба
// (фактор в промилле из конфига).
func (e *Engine) effectiveBuildSeconds(v *domain.Settlement, baseSeconds int64) int64 {
	factor := int64(1000)
	if mainLevel := v.Buildings["hq"]; mainLevel > 0 {
		if mc, ok := e.Cfg.BuildingByID["hq"]; ok {
			if f := mc.Levels[mainLevel-1].BuildFactorPerMille; f > 0 {
				factor = f
			}
		}
	}
	secs := baseSeconds * factor / 1000
	if secs < 1 {
		secs = 1
	}
	return secs
}

// applyConstruction завершает стройку, если её время вышло.
func (e *Engine) applyConstruction(v *domain.Settlement, now int64) {
	job := v.BuildJob
	if job == nil || now < job.FinishUnix {
		return
	}
	e.completeConstruction(v)
}

// completeConstruction завершает активную стройку. Производство до момента
// завершения считается по старому уровню.
func (e *Engine) completeConstruction(v *domain.Settlement) {
	finishAt := v.BuildJob.FinishUnix
	e.finishBuildJob(v)
	e.armHungerCheck(v, finishAt)
	e.touch(v.PlayerID)
}

// finishBuildJob - тело completeConstruction без пометки игрока и планировщика.
func (e *Engine) finishBuildJob(v *domain.Settlement) {
	job := v.BuildJob
	e.settle(v, job.FinishUnix)
	if job.FieldIndex >= 0 && job.FieldIndex < len(v.Fields) {
		v.Fields[job.FieldIndex].Level = job.TargetLevel
	} else {
		v.Buildings[job.BuildingKey] = job.TargetLevel
	}
	v.BuildJob = nil
}

// advanceSettlement хронологически досчитывает стройку, очередь тренировки и
// ресурсы поселения до now. При совпадении времени стройка завершается раньше
// юнита.
func (e *Engine) advanceSettlement(v *domain.Settlement, now int64) {
	for {
		hasBuild := v.BuildJob != nil && v.BuildJob.FinishUnix <= now
		hasTrain := len(v.TrainQueue) > 0 && v.TrainNextFinishUnix <= now
		if !hasBuild && !hasTrain {
			break
		}
		if hasBuild && (!hasTrain || v.BuildJob.FinishUnix <= v.TrainNextFinishUnix) {
			e.finishBuildJob(v)
			continue
		}
		e.finishOneTrainUnit(v)
	}
	e.settle(v, now)
}

// projectSettlement - копия поселения, досчитанная до now: завершённая
// стройка, готовые юниты, проверки голода и накопленные ресурсы. Живое
// поселение и пометки игроков не меняются (чтение не меняет мир).
func (e *Engine) projectSettlement(v *domain.Settlement, now int64) *domain.Settlement {
	c := v.Clone()
	for {
		var (
			nextKind int
			nextAt   int64
		)
		if c.BuildJob != nil && c.BuildJob.FinishUnix <= now {
			nextKind = 1
			nextAt = c.BuildJob.FinishUnix
		}
		if len(c.TrainQueue) > 0 && c.TrainNextFinishUnix <= now {
			if nextKind == 0 || c.TrainNextFinishUnix < nextAt {
				nextKind = 2
				nextAt = c.TrainNextFinishUnix
			}
		}
		if c.HungerCheckUnix > 0 && c.HungerCheckUnix <= now {
			if nextKind == 0 || c.HungerCheckUnix < nextAt {
				nextKind = 3
				nextAt = c.HungerCheckUnix
			}
		}
		if nextKind == 0 {
			break
		}
		switch nextKind {
		case 1:
			e.finishBuildJob(c)
		case 2:
			e.finishOneTrainUnit(c)
		case 3:
			e.settle(c, nextAt)
			if c.ResourcesMilli["food"] <= 0 {
				c.HungryUntilUnix = nextAt + HungerIntervalSeconds
				c.HungerCheckUnix = c.HungryUntilUnix
			} else {
				c.HungryUntilUnix = 0
				if e.productionRateAt(c, nextAt)["food"] < 0 {
					c.HungerCheckUnix = nextAt + HungerIntervalSeconds
				} else {
					c.HungerCheckUnix = 0
				}
			}
		}
	}
	e.settle(c, now)
	return c
}

// trainQueueRemaining возвращает суммарное число юнитов в очереди тренировки.
func trainQueueRemaining(queue []domain.TrainOrder) int {
	total := 0
	for _, ord := range queue {
		if ord.Count > 0 {
			total += ord.Count
		}
	}
	return total
}

// TrainUnits ставит count юнитов типа unitType в очередь тренировки поселения.
// Лимит слотов казармы убран: численность ограничивается прокормом еды и голодом.
func (e *Engine) TrainUnits(playerID, settlementID, unitType string, count int, now int64) error {
	if count <= 0 {
		return errors.New("training count must be positive")
	}
	uc, ok := e.Cfg.UnitByID[unitType]
	if !ok {
		return fmt.Errorf("unknown unit %q", unitType)
	}
	if uc.TrainBuilding == "" {
		return fmt.Errorf("unit %q cannot be trained", unitType)
	}
	v, err := e.ownedSettlement(playerID, settlementID)
	if err != nil {
		return err
	}
	e.advanceSettlement(v, now)
	if v.Buildings[uc.TrainBuilding] < uc.RequiredLevel {
		return fmt.Errorf("settlement %s: %s level %d required to train %s",
			v.ID, uc.TrainBuilding, uc.RequiredLevel, unitType)
	}
	if err := e.spend(v, uc.Cost, int64(count)); err != nil {
		return err
	}
	if len(v.TrainQueue) == 0 {
		v.TrainNextFinishUnix = now + uc.TrainSeconds
	}
	if n := len(v.TrainQueue); n > 0 && v.TrainQueue[n-1].UnitType == unitType {
		v.TrainQueue[n-1].Count += count
	} else {
		v.TrainQueue = append(v.TrainQueue, domain.TrainOrder{UnitType: unitType, Count: count})
	}
	e.scheduleTrainingEnd(v)
	e.armHungerCheck(v, now)
	e.touch(v.PlayerID)
	return nil
}

// StartTraining ставит ополченцев (militia) в очередь тренировки.
func (e *Engine) StartTraining(playerID, settlementID string, count int, now int64) error {
	return e.TrainUnits(playerID, settlementID, "militia", count, now)
}

// scheduleTrainingEnd ставит событие окончания всей очереди тренировки;
// прежнее событие отменяется сменой id.
func (e *Engine) scheduleTrainingEnd(v *domain.Settlement) {
	if len(v.TrainQueue) == 0 {
		v.TrainEventID = ""
		return
	}
	end := v.TrainNextFinishUnix
	for i, ord := range v.TrainQueue {
		sec := e.Cfg.UnitByID[ord.UnitType].TrainSeconds
		if i == 0 {
			end += int64(ord.Count-1) * sec
		} else {
			end += int64(ord.Count) * sec
		}
	}
	v.TrainEventID = e.schedule(domain.EventHireFinish, v.ID, end)
}

// finishOneTrainUnit завершает одного текущего юнита из головы очереди
// тренировки, предварительно досчитав ресурсы до момента его готовности.
func (e *Engine) finishOneTrainUnit(v *domain.Settlement) {
	finishAt := v.TrainNextFinishUnix
	e.settle(v, finishAt)
	head := &v.TrainQueue[0]
	addUnit(&v.Units, head.UnitType, 1)
	head.Count--
	if head.Count <= 0 {
		v.TrainQueue = v.TrainQueue[1:]
		if len(v.TrainQueue) == 0 {
			v.TrainQueue = nil
			v.TrainNextFinishUnix = 0
			v.TrainEventID = ""
			return
		}
	}
	nextSec := e.Cfg.UnitByID[v.TrainQueue[0].UnitType].TrainSeconds
	v.TrainNextFinishUnix = finishAt + nextSec
}

// applyTraining переносит натренировавшихся к now юнитов в гарнизон.
func (e *Engine) applyTraining(v *domain.Settlement, now int64) {
	for len(v.TrainQueue) > 0 && now >= v.TrainNextFinishUnix {
		e.finishOneTrainUnit(v)
	}
	if len(v.TrainQueue) == 0 {
		v.TrainQueue = nil
		v.TrainNextFinishUnix = 0
	}
}

// InstantComplete - тестовый режим «завершить немедленно»: мгновенно
// завершает строительство и тренировку в поселении. Доступно только при debugMode.
func (e *Engine) InstantComplete(playerID, settlementID string, now int64) error {
	if !e.Cfg.World.DebugMode {
		return errors.New("instant complete is disabled: debugMode is off")
	}
	v, err := e.ownedSettlement(playerID, settlementID)
	if err != nil {
		return err
	}
	if v.BuildJob != nil {
		v.BuildJob.FinishUnix = now
		e.applyConstruction(v, now)
	}
	e.settle(v, now)
	for _, ord := range v.TrainQueue {
		if ord.Count > 0 {
			addUnit(&v.Units, ord.UnitType, ord.Count)
		}
	}
	v.TrainQueue = nil
	v.TrainNextFinishUnix = 0
	v.TrainEventID = ""
	e.armHungerCheck(v, now)
	e.touch(v.PlayerID)
	return nil
}
