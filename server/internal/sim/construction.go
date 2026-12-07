package sim

import (
	"errors"
	"fmt"

	"inspiredtk/server/internal/domain"
)

// StartConstruction ставит улучшение здания в очередь строительства.
// Ключ здания - id из конфига; для шахты - "mine:<resource>" по месторождению
// клетки (механика шахты зафиксирована в documentation/game-design.md).
func (e *Engine) StartConstruction(playerID, settlementID, buildingKey string, now int64) error {
	v, err := e.ownedSettlement(playerID, settlementID)
	if err != nil {
		return err
	}
	return e.startConstruction(v, buildingKey, now)
}

// startConstruction - тело StartConstruction без проверки владения
// (используется также командой upgrade_building от транспорта).
func (e *Engine) startConstruction(v *domain.Settlement, buildingKey string, now int64) error {
	base, resource := parseBuildingKey(buildingKey)
	bc, ok := e.Cfg.BuildingByID[base]
	if !ok {
		return fmt.Errorf("unknown building %q", base)
	}
	e.applyConstruction(v, now)
	if v.BuildJob != nil {
		return fmt.Errorf("settlement %s: build queue is busy", v.ID)
	}
	current := v.Buildings[buildingKey]
	if current >= bc.MaxLevel {
		return fmt.Errorf("settlement %s: building %q already at max level %d", v.ID, buildingKey, bc.MaxLevel)
	}
	if bc.IsMine {
		if resource == "" {
			return fmt.Errorf("settlement %s: mine requires a deposit resource, e.g. \"mine:stone\"", v.ID)
		}
		if _, ok := e.Cfg.ResourceByID[resource]; !ok {
			return fmt.Errorf("settlement %s: unknown deposit resource %q", v.ID, resource)
		}
		cell := e.World.CellAt(v.X, v.Y)
		if cell == nil || !cell.HasDeposit(resource) {
			return fmt.Errorf("settlement %s: no %s deposit at (%d,%d)", v.ID, resource, v.X, v.Y)
		}
	}
	target := current + 1
	lvl := bc.Levels[target-1]
	e.settle(v, now)
	if err := e.spend(v, lvl.Cost, 1); err != nil {
		return err
	}
	finish := now + e.effectiveBuildSeconds(v, lvl.BuildSeconds)
	v.BuildJob = &domain.BuildJob{
		BuildingKey: buildingKey,
		TargetLevel: target,
		StartUnix:   now,
		FinishUnix:  finish,
		EventID:     e.schedule(domain.EventBuildFinish, v.ID, finish),
	}
	e.touch(v.PlayerID)
	return nil
}

// effectiveBuildSeconds применяет ускорение строительства от уровня
// главного здания (фактор в промилле из конфига).
func (e *Engine) effectiveBuildSeconds(v *domain.Settlement, baseSeconds int64) int64 {
	factor := int64(1000)
	if mainLevel := v.Buildings["main"]; mainLevel > 0 {
		if mc, ok := e.Cfg.BuildingByID["main"]; ok {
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

// applyConstruction завершает стройку, если её время вышло (ленивый путь:
// чтение или команда пришли раньше события планировщика с тем же временем).
func (e *Engine) applyConstruction(v *domain.Settlement, now int64) {
	job := v.BuildJob
	if job == nil || now < job.FinishUnix {
		return
	}
	e.completeConstruction(v)
}

// completeConstruction завершает активную стройку. Производство до момента
// завершения считается по старому уровню. Событие планировщика, оставшееся
// от завершённой стройки, отбрасывается по несовпадению id.
func (e *Engine) completeConstruction(v *domain.Settlement) {
	e.finishBuildJob(v)
	e.touch(v.PlayerID)
}

// finishBuildJob - тело completeConstruction без пометки игрока; им же
// досчитывается копия поселения при чтении состояния.
func (e *Engine) finishBuildJob(v *domain.Settlement) {
	job := v.BuildJob
	e.settle(v, job.FinishUnix)
	v.Buildings[job.BuildingKey] = job.TargetLevel
	v.BuildJob = nil
}

// projectSettlement - копия поселения, досчитанная до now: завершённая
// стройка, готовые юниты, накопленные ресурсы. Живое поселение и пометки
// игроков не меняются (чтение не меняет мир).
func (e *Engine) projectSettlement(v *domain.Settlement, now int64) *domain.Settlement {
	c := v.Clone()
	if c.BuildJob != nil && now >= c.BuildJob.FinishUnix {
		e.finishBuildJob(c)
	}
	e.applyTraining(c, now)
	e.settle(c, now)
	return c
}

// slotsCapacity - лимит слотов юнитов: казарма и амбар дают слоты за уровень.
func (e *Engine) slotsCapacity(v *domain.Settlement) int {
	total := 0
	for key, level := range v.Buildings {
		if level <= 0 {
			continue
		}
		base, _ := parseBuildingKey(key)
		bc, ok := e.Cfg.BuildingByID[base]
		if !ok {
			continue
		}
		for lvl := 1; lvl <= level; lvl++ {
			total += bc.Levels[lvl-1].Slots
		}
	}
	return total
}

// StartTraining ставит пехотинцев в очередь тренировки казармы.
func (e *Engine) StartTraining(playerID, settlementID string, count int, now int64) error {
	if count <= 0 {
		return errors.New("training count must be positive")
	}
	v, err := e.ownedSettlement(playerID, settlementID)
	if err != nil {
		return err
	}
	return e.startTraining(v, count, now)
}

// startTraining - тело StartTraining без проверки владения.
func (e *Engine) startTraining(v *domain.Settlement, count int, now int64) error {
	e.applyConstruction(v, now)
	e.applyTraining(v, now)
	if v.Buildings["barracks"] < 1 {
		return fmt.Errorf("settlement %s: barracks level 1 required for training", v.ID)
	}
	if v.StationedInfantry+v.TrainQueueRemaining+count > e.slotsCapacity(v) {
		return fmt.Errorf("settlement %s: not enough unit slots", v.ID)
	}
	uc := e.Cfg.UnitByID["infantry"]
	e.settle(v, now)
	if err := e.spend(v, uc.Cost, int64(count)); err != nil {
		return err
	}
	if v.TrainQueueRemaining == 0 {
		v.TrainNextFinishUnix = now + uc.TrainSeconds
	}
	v.TrainQueueRemaining += count
	e.scheduleTrainingEnd(v)
	e.touch(v.PlayerID)
	return nil
}

// scheduleTrainingEnd ставит событие окончания всей очереди тренировки;
// прежнее событие отменяется сменой id. Промежуточных юнитов досчитывает
// applyTraining при чтении, а клиент - сам по unitSeconds, поэтому события на
// каждого юнита нет.
func (e *Engine) scheduleTrainingEnd(v *domain.Settlement) {
	end := v.TrainNextFinishUnix + int64(v.TrainQueueRemaining-1)*e.Cfg.UnitByID["infantry"].TrainSeconds
	v.TrainEventID = e.schedule(domain.EventHireFinish, v.ID, end)
}

// applyTraining переносит натренировавшихся юнитов в гарнизон.
func (e *Engine) applyTraining(v *domain.Settlement, now int64) {
	uc := e.Cfg.UnitByID["infantry"]
	for v.TrainQueueRemaining > 0 && now >= v.TrainNextFinishUnix {
		v.TrainQueueRemaining--
		v.StationedInfantry++
		v.TrainNextFinishUnix += uc.TrainSeconds
	}
	if v.TrainQueueRemaining == 0 {
		v.TrainNextFinishUnix = 0
	}
}

// InstantComplete - тестовый режим «завершить немедленно»
// (documentation/game-design.md, «Тестовый режим (MVP-0)»): мгновенно завершает
// строительство и тренировку в поселении. Доступно только при debugMode.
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
	v.StationedInfantry += v.TrainQueueRemaining
	v.TrainQueueRemaining = 0
	v.TrainNextFinishUnix = 0
	v.TrainEventID = ""
	e.touch(v.PlayerID)
	return nil
}
