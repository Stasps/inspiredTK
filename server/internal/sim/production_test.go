package sim

import (
	"io"
	"testing"

	"inspiredtk/server/internal/config"
	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/persistence"
)

// testT0 - фиксированное «серверное» время для детерминированных тестов.
const testT0 = int64(1_700_000_000)

func newTestEngine(t *testing.T, now int64) *Engine {
	t.Helper()
	cfg, err := config.Load("../../configs")
	if err != nil {
		t.Fatalf("load configs: %v", err)
	}
	// Базовая выработка отключена в тестах: тесты механик не должны зависеть
	// от прохода серверного времени (её проверяет TestBaseProduction).
	cfg.World.BaseProductionPerHour = 0
	return NewEngine(cfg, NewWorld(cfg, now), persistence.NewEventLog(io.Discard))
}

// newPlayerSettlement создаёт игрока с поселением и возвращает его.
func newPlayerSettlement(t *testing.T, e *Engine, playerID string, x, y int, now int64) *domain.Settlement {
	t.Helper()
	if err := e.CreatePlayer(playerID, "Player "+playerID, x, y, 10, 19, now); err != nil {
		t.Fatalf("create player: %v", err)
	}
	p := e.World.Players[playerID]
	return e.World.Settlements[p.SettlementIDs[0]]
}

// setTestFieldLevel находит первый слот поля указанного типа и задаёт уровень.
func setTestFieldLevel(t *testing.T, v *domain.Settlement, buildingKey string, level int) int {
	t.Helper()
	for i := range v.Fields {
		if v.Fields[i].BuildingKey == buildingKey {
			v.Fields[i].Level = level
			return i
		}
	}
	t.Fatalf("field %q not found in settlement %s (layout %s)", buildingKey, v.ID, v.Layout)
	return -1
}

func firstFieldIndex(t *testing.T, v *domain.Settlement, buildingKey string) int {
	t.Helper()
	for i := range v.Fields {
		if v.Fields[i].BuildingKey == buildingKey {
			return i
		}
	}
	t.Fatalf("field %q not found in settlement %s (layout %s)", buildingKey, v.ID, v.Layout)
	return -1
}

func TestProductionAccruesByElapsedTime(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	idx := firstFieldIndex(t, v, "rubble_crusher")
	if err := e.StartFieldConstruction("p1", v.ID, idx, testT0); err != nil {
		t.Fatalf("start field construction: %v", err)
	}
	if err := e.InstantComplete("p1", v.ID, testT0); err != nil {
		t.Fatalf("instant complete: %v", err)
	}
	concreteBefore := v.ResourcesMilli["concrete"]
	e.settle(v, testT0+3600)
	// Дробилка 1 ур.: 10 бетона/час = 10000 милли-единиц за час.
	want := concreteBefore + 10_000
	if got := v.ResourcesMilli["concrete"]; got != want {
		t.Fatalf("concrete after 1h: got %d, want %d", got, want)
	}
	if v.LastSettledUnix != testT0+3600 {
		t.Fatalf("lastSettledUnix: got %d", v.LastSettledUnix)
	}
}

func TestProductionCappedAtStorage(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Buildings = map[string]int{"hq": 1}
	setTestFieldLevel(t, v, "greenhouse", 5)
	// Почти полный продовольственный склад (базовая вместимость 1000 ед.):
	// свободно ровно 3 единицы.
	for resID := range v.ResourcesMilli {
		v.ResourcesMilli[resID] = 0
	}
	v.ResourcesMilli["food"] = 1_000_000 - 3_000
	e.settle(v, testT0+10*3600)
	if got := v.ResourcesMilli["food"]; got != 1_000_000 {
		t.Fatalf("food must cap at storage: got %d, want 1000000", got)
	}
}

func TestPerResourceStoragePreventsSoftlock(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Buildings = map[string]int{"hq": 1}
	setTestFieldLevel(t, v, "rubble_crusher", 1)
	setTestFieldLevel(t, v, "plastic_recycler", 1)
	setTestFieldLevel(t, v, "scrapyard", 1)
	// Пластик и металл заполнены под завязку, но бетон на нуле:
	// бетон обязан продолжать накапливаться независимо от них.
	v.ResourcesMilli = map[string]int64{
		"concrete": 0,
		"plastic":  1_000_000,
		"metal":    1_000_000,
		"food":     500_000,
	}
	e.settle(v, testT0+3600)
	if v.ResourcesMilli["concrete"] != 10_000 {
		t.Fatalf("concrete blocked by other full resources: got %d, want 10000", v.ResourcesMilli["concrete"])
	}
	if v.ResourcesMilli["plastic"] != 1_000_000 || v.ResourcesMilli["metal"] != 1_000_000 {
		t.Fatalf("full resources must stay capped: %+v", v.ResourcesMilli)
	}

	// Постройка склада и продсклада увеличивает вместимость каждого ресурса.
	v.Buildings["warehouse"] = 1
	v.Buildings["food_store"] = 2
	st, err := e.GetSettlementState(v.ID, testT0+3600)
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	if st.Storage["concrete"].CapMilli != 2_000_000 || st.Storage["plastic"].CapMilli != 2_000_000 || st.Storage["metal"].CapMilli != 2_000_000 {
		t.Fatalf("warehouse L1 cap mismatch: %+v", st.Storage)
	}
	if st.Storage["food"].CapMilli != 3_200_000 {
		t.Fatalf("food_store L2 cap mismatch: %+v", st.Storage)
	}
}

func TestBonusPlantsBoostProduction(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Buildings = map[string]int{
		"hq":              5,
		"concrete_plant":  5,  // +25% -> 100/ч
		"polymer_plant":   2,  // +10% -> 88/ч
		"foundry":         1,  // +5% -> 84/ч
		"central_kitchen": 10, // +50% -> 144/ч
	}
	setTestFieldLevel(t, v, "rubble_crusher", 5)   // 80/ч
	setTestFieldLevel(t, v, "plastic_recycler", 5) // 80/ч
	setTestFieldLevel(t, v, "scrapyard", 5)        // 80/ч
	setTestFieldLevel(t, v, "greenhouse", 5)       // 96/ч
	rates := e.productionRate(v)
	if rates["concrete"] != 100 || rates["plastic"] != 88 || rates["metal"] != 84 || rates["food"] != 144 {
		t.Fatalf("unexpected boosted rates: %+v", rates)
	}
}

// TestBaseProduction проверяет базовую выработку каждого поселения по конфигу
// мира (baseProductionPerHour на каждый ресурс, без зданий).
func TestBaseProduction(t *testing.T) {
	e := newTestEngine(t, testT0)
	e.Cfg.World.BaseProductionPerHour = 10
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	e.settle(v, testT0+3600)
	for _, resID := range []string{"concrete", "plastic", "metal", "food"} {
		// Старт 500 ед. + 10 ед./час = 510 ед.
		if got := v.ResourcesMilli[resID]; got != 510_000 {
			t.Fatalf("%s after 1h: got %d, want 510000", resID, got)
		}
	}
}

func TestSettleIdempotent(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Buildings = map[string]int{"hq": 1}
	setTestFieldLevel(t, v, "rubble_crusher", 2)
	setTestFieldLevel(t, v, "greenhouse", 1)
	e.settle(v, testT0+7200)
	snapshot := make(map[string]int64, len(v.ResourcesMilli))
	for k, val := range v.ResourcesMilli {
		snapshot[k] = val
	}
	e.settle(v, testT0+7200)
	for k, val := range snapshot {
		if v.ResourcesMilli[k] != val {
			t.Fatalf("second settle at same time changed %s: %d -> %d", k, val, v.ResourcesMilli[k])
		}
	}
}

func TestSpendAtomicOnInsufficientFunds(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Buildings = map[string]int{"hq": 1, "barracks": 1}
	// Ровно на одного ополченца: 85 бетона, 65 пластика, 30 металла.
	v.ResourcesMilli = map[string]int64{"concrete": 85_000, "plastic": 65_000, "metal": 30_000, "food": 0}

	if err := e.StartTraining("p1", v.ID, 1, testT0); err != nil {
		t.Fatalf("first training must succeed: %v", err)
	}
	if v.ResourcesMilli["concrete"] != 0 || v.ResourcesMilli["plastic"] != 0 || v.ResourcesMilli["metal"] != 0 {
		t.Fatalf("resources after training: %v", v.ResourcesMilli)
	}
	before := map[string]int64{}
	for k, val := range v.ResourcesMilli {
		before[k] = val
	}
	if err := e.StartTraining("p1", v.ID, 1, testT0); err == nil {
		t.Fatalf("second training must fail: no resources")
	}
	for k, val := range before {
		if v.ResourcesMilli[k] != val {
			t.Fatalf("failed spend changed %s: %d -> %d", k, val, v.ResourcesMilli[k])
		}
	}
	if trainQueueRemaining(v.TrainQueue) != 1 {
		t.Fatalf("train queue corrupted: %+v", v.TrainQueue)
	}
}

func TestTrainingMultipleUnitTypesWithoutSlotCap(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Buildings = map[string]int{"hq": 1, "barracks": 1}
	v.ResourcesMilli = map[string]int64{
		"concrete": 100_000_000,
		"plastic":  100_000_000,
		"metal":    100_000_000,
		"food":     100_000_000,
	}

	// Без лимита слотов можно тренировать больше 20 юнитов в казарме 1 ур.
	if err := e.TrainUnits("p1", v.ID, "militia", 30, testT0); err != nil {
		t.Fatalf("training 30 militia without slot cap must succeed: %v", err)
	}
	// Разведчик требует казарму 3 ур.
	if err := e.TrainUnits("p1", v.ID, "tracker", 1, testT0); err == nil {
		t.Fatal("tracker must require barracks level 3")
	}
	// NPC-юнитов тренировать нельзя.
	if err := e.TrainUnits("p1", v.ID, "raider", 1, testT0); err == nil {
		t.Fatal("marauder unit must not be trainable")
	}
	// Стройка motor_depot без требований отклоняется.
	if err := e.StartConstruction("p1", v.ID, "motor_depot", testT0); err == nil {
		t.Fatal("motor_depot must require hq 3 and barracks 3")
	}

	v.Buildings = map[string]int{"hq": 5, "barracks": 3, "motor_depot": 1, "workshop": 3}
	if err := e.TrainUnits("p1", v.ID, "biker", 2, testT0); err != nil {
		t.Fatalf("train biker: %v", err)
	}
	if err := e.TrainUnits("p1", v.ID, "demolisher", 1, testT0); err != nil {
		t.Fatalf("train demolisher: %v", err)
	}
	if len(v.TrainQueue) != 3 {
		t.Fatalf("expected 3 queue orders, got %+v", v.TrainQueue)
	}
	finish := testT0 + 30*30 + 2*60 + 180
	e.Advance(finish)
	if v.Units["militia"] != 30 || v.Units["biker"] != 2 || v.Units["demolisher"] != 1 {
		t.Fatalf("unexpected units after mixed queue: %+v", v.Units)
	}
	if len(v.TrainQueue) != 0 {
		t.Fatalf("queue must be empty: %+v", v.TrainQueue)
	}
}

func TestUpkeepAndHungerMechanics(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Buildings = map[string]int{"hq": 1}
	setTestFieldLevel(t, v, "rubble_crusher", 2)   // 20/ч
	setTestFieldLevel(t, v, "plastic_recycler", 2) // 20/ч
	setTestFieldLevel(t, v, "scrapyard", 2)        // 20/ч
	setTestFieldLevel(t, v, "greenhouse", 1)       // 12/ч
	// 20 ополченцев (20 еды/ч) + подкрепление 2 байкера (4 еды/ч) = 24 еды/ч.
	// Чистый баланс еды = 12 - 24 = -12/ч.
	v.Units = map[string]int{"militia": 20}
	v.Reinforcements = map[string]map[string]int{"s_ally": {"biker": 2}}
	v.ResourcesMilli = map[string]int64{
		"concrete": 0,
		"plastic":  0,
		"metal":    0,
		"food":     12_000,
	}
	e.armHungerCheck(v, testT0)

	// Через 1 час еда доходит до нуля и включается статус голода на следующий час.
	e.Advance(testT0 + HungerIntervalSeconds)
	if v.ResourcesMilli["food"] != 0 {
		t.Fatalf("food must reach 0: got %d", v.ResourcesMilli["food"])
	}
	if v.HungryUntilUnix != testT0+2*HungerIntervalSeconds {
		t.Fatalf("expected hungryUntilUnix %d, got %d", testT0+2*HungerIntervalSeconds, v.HungryUntilUnix)
	}
	if v.Units["militia"] != 20 || v.Reinforcements["s_ally"]["biker"] != 2 {
		t.Fatalf("hunger must not kill troops: units=%+v reinf=%+v", v.Units, v.Reinforcements)
	}
	// Во время голода производство не-еды -50%, производство еды не штрафуется.
	st := e.PlayerState("p1", testT0+HungerIntervalSeconds)
	s := st.Settlements[0]
	if !s.Hungry || s.UpkeepPerHour != 24 {
		t.Fatalf("expected hungry state with upkeep 24, got hungry=%v upkeep=%d", s.Hungry, s.UpkeepPerHour)
	}
	if s.Resources["concrete"].RatePerHour != 10 || s.Resources["plastic"].RatePerHour != 10 || s.Resources["metal"].RatePerHour != 10 {
		t.Fatalf("expected -50%% nonfood rates during hunger, got %+v", s.Resources)
	}
	if s.Resources["food"].RatePerHour != -12 {
		t.Fatalf("food production must not be penalized by hunger: got %d", s.Resources["food"].RatePerHour)
	}
	// Проверка снижения защиты на 50% при голоде.
	e.World.Settlements[v.ID].HungryUntilUnix = 0
	_, defNormal := e.settlementDefensePower(v, testT0+HungerIntervalSeconds+10)
	v.HungryUntilUnix = testT0 + 2*HungerIntervalSeconds
	_, defHungry := e.settlementDefensePower(v, testT0+HungerIntervalSeconds+10)
	if defHungry != defNormal*500/1000 {
		t.Fatalf("hunger must halve defense: normal=%d hungry=%d", defNormal, defHungry)
	}

	// За час голода бетона прибавилось 10 (а не 20), войска по-прежнему живы.
	concreteBefore := v.ResourcesMilli["concrete"]
	e.Advance(testT0 + 2*HungerIntervalSeconds)
	if v.ResourcesMilli["concrete"]-concreteBefore != 10_000 {
		t.Fatalf("expected 10 concrete accrued during hungry hour, got %d", v.ResourcesMilli["concrete"]-concreteBefore)
	}
	if v.Units["militia"] != 20 {
		t.Fatalf("troops died during hunger: %+v", v.Units)
	}

	// Добавляем еду и убираем минус -> на следующей плановой проверке голод снимается.
	v.ResourcesMilli["food"] = 500_000
	setTestFieldLevel(t, v, "greenhouse", 5) // 96/ч
	e.Advance(testT0 + 3*HungerIntervalSeconds)
	if v.HungryUntilUnix != 0 {
		t.Fatalf("hunger must clear once food is positive: got %d", v.HungryUntilUnix)
	}
}

func TestBarricadeBoostsDefense(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Units = map[string]int{"militia": 10}
	_, def0 := e.settlementDefensePower(v, testT0)
	v.Buildings["barricade"] = 10
	_, def10 := e.settlementDefensePower(v, testT0)
	if def0 != 150 || def10 != 300 {
		t.Fatalf("barricade defense mismatch: level0=%d level10=%d (want 150 and 300)", def0, def10)
	}
}

func TestConstructionPaysOnlyOnce(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	idx := firstFieldIndex(t, v, "rubble_crusher")
	if err := e.StartFieldConstruction("p1", v.ID, idx, testT0); err != nil {
		t.Fatalf("start field construction: %v", err)
	}
	concreteAfterPay := v.ResourcesMilli["concrete"]
	if err := e.StartFieldConstruction("p1", v.ID, idx, testT0); err == nil {
		t.Fatalf("busy queue must reject second construction")
	}
	if err := e.StartConstruction("p1", v.ID, "rubble_crusher", testT0); err == nil {
		t.Fatalf("upgrade_building must reject resource field")
	}
	if v.ResourcesMilli["concrete"] != concreteAfterPay {
		t.Fatalf("rejected construction charged resources")
	}
	e.Advance(v.BuildJob.FinishUnix)
	if v.Fields[idx].Level != 1 || v.BuildJob != nil {
		t.Fatalf("construction did not finish: %+v", v.BuildJob)
	}
}

func TestPlantRequirementChecksFieldLevel(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Buildings = map[string]int{"hq": 5}
	v.ResourcesMilli = map[string]int64{
		"concrete": 10_000_000,
		"plastic":  10_000_000,
		"metal":    10_000_000,
		"food":     10_000_000,
	}
	if err := e.StartConstruction("p1", v.ID, "concrete_plant", testT0); err == nil {
		t.Fatal("concrete_plant must require rubble_crusher field level 5")
	}
	setTestFieldLevel(t, v, "rubble_crusher", 5)
	if err := e.StartConstruction("p1", v.ID, "concrete_plant", testT0); err != nil {
		t.Fatalf("concrete_plant should unlock with field level 5: %v", err)
	}
}

func TestInstantCompleteRequiresDebugMode(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	e.Cfg.World.DebugMode = false
	if err := e.InstantComplete("p1", v.ID, testT0); err == nil {
		t.Fatalf("instant complete must be rejected without debugMode")
	}
}
