package sim

import (
	"fmt"
	"testing"

	"inspiredtk/server/internal/domain"
)

func wantTouched(t *testing.T, e *Engine, step string, want ...string) {
	t.Helper()
	if got := e.TakeTouched(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: touched %v, want %v", step, got, want)
	}
}

// Команды и события помечают только затронутого игрока; чтение состояния и
// отклонённая команда никого не помечают.
func TestTouchedByCommandsAndEvents(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	newPlayerSettlement(t, e, "p2", -10, -10, testT0)
	e.TakeTouched()

	e.PlayerState("p1", testT0+100)
	wantTouched(t, e, "state read")
	if err := e.StartConstruction("p2", v.ID, "hq", testT0); err == nil {
		t.Fatal("foreign settlement accepted")
	}
	wantTouched(t, e, "rejected command")

	if err := e.StartConstruction("p1", v.ID, "hq", testT0+100); err != nil {
		t.Fatalf("construction: %v", err)
	}
	wantTouched(t, e, "start construction", "p1")
	e.Advance(v.BuildJob.FinishUnix)
	wantTouched(t, e, "construction finished", "p1")
}

// Очередь тренировки заканчивается одним событием: юниты в гарнизоне, игрок
// помечен; добавление в очередь переносит событие.
func TestHireFinishEvent(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Buildings["barracks"] = 3
	sec := e.Cfg.UnitByID["militia"].TrainSeconds
	if err := e.StartTraining("p1", v.ID, 1, testT0); err != nil {
		t.Fatalf("train: %v", err)
	}
	if err := e.StartTraining("p1", v.ID, 2, testT0+1); err != nil {
		t.Fatalf("train more: %v", err)
	}
	e.TakeTouched()

	e.Advance(testT0 + 3*sec - 1)
	wantTouched(t, e, "before the end of the queue")
	e.Advance(testT0 + 3*sec)
	wantTouched(t, e, "end of the queue", "p1")
	if v.Units["militia"] != 3 || len(v.TrainQueue) != 0 {
		t.Fatalf("militia %d queue %+v, want 3 and empty", v.Units["militia"], v.TrainQueue)
	}
}

// Снапшот без события тренировки (старый формат) получает его при загрузке.
func TestRestoreSchedulesHireFinish(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.TrainQueue = []domain.TrainOrder{{UnitType: "militia", Count: 2}}
	v.TrainNextFinishUnix = testT0 + 10
	restored := NewEngine(e.Cfg, e.World, e.events)
	restored.Advance(testT0 + 10 + e.Cfg.UnitByID["militia"].TrainSeconds)
	if v.Units["militia"] != 2 {
		t.Fatalf("militia %d, want 2", v.Units["militia"])
	}
}

// Марш помечает владельца и защитника при отправке и при прибытии.
func TestMarchTouchesOwnerAndDefender(t *testing.T) {
	e := newTestEngine(t, testT0)
	v1 := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	newPlayerSettlement(t, e, "p2", 12, 10, testT0)
	newPlayerSettlement(t, e, "p3", -20, -20, testT0)
	v1.Units = map[string]int{"militia": 5}
	e.TakeTouched()

	id, err := e.SendMarch("p1", v1.ID, domain.MarchAttack, 12, 10, 5, testT0)
	if err != nil {
		t.Fatalf("march: %v", err)
	}
	wantTouched(t, e, "march departed", "p1", "p2")
	e.Advance(e.World.Marches[id].ArriveUnix)
	wantTouched(t, e, "march arrived", "p1", "p2")
}

// Перед рассылкой наступившие события применяются в своё игровое время: бой,
// просроченный после перемотки, не видит юнитов, натренированных позже него.
func TestChangedPlayersAppliesDueEventsFirst(t *testing.T) {
	e := newTestEngine(t, testT0)
	e.Cfg.World.DebugMode = true
	v1 := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v2 := newPlayerSettlement(t, e, "p2", 12, 10, testT0)
	v1.Units = map[string]int{"militia": 5}
	v2.Buildings["barracks"] = 3
	id, err := e.SendMarch("p1", v1.ID, domain.MarchAttack, 12, 10, 5, testT0)
	if err != nil {
		t.Fatalf("march: %v", err)
	}
	arrive := e.World.Marches[id].ArriveUnix
	if err := e.StartTraining("p2", v2.ID, 1, arrive); err != nil {
		t.Fatalf("train: %v", err)
	}

	e.ChangedPlayers(arrive + e.Cfg.UnitByID["militia"].TrainSeconds)
	if _, ok := e.World.Marches[id]; ok {
		t.Fatal("due march was not applied")
	}
	if v2.Units["militia"] != 1 {
		t.Fatalf("defender has %d militia, want 1 trained after the battle", v2.Units["militia"])
	}
}
