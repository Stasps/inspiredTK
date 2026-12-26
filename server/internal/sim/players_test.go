package sim

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"inspiredtk/server/internal/domain"
)

// Незнакомый игрок в debugMode создаётся со своим поселением; повторный
// вход возвращает то же поселение, второй игрок получает другую клетку.
func TestJoinPlayerCreatesOnceAndSeparatesPlayers(t *testing.T) {
	e := newTestEngine(t, testT0)
	e.Cfg.World.DebugMode = true

	alice, err := e.JoinPlayer("alice", testT0)
	if err != nil {
		t.Fatalf("join alice: %v", err)
	}
	if alice.PlayerID != "alice" || len(alice.Settlements) != 1 {
		t.Fatalf("alice info %+v, want one settlement", alice)
	}
	again, err := e.JoinPlayer("alice", testT0+10)
	if err != nil {
		t.Fatalf("rejoin alice: %v", err)
	}
	if len(again.Settlements) != 1 || again.Settlements[0] != alice.Settlements[0] {
		t.Fatalf("rejoin gave %+v, want %+v", again.Settlements, alice.Settlements)
	}
	if again.ServerTimeUnix != testT0+10 {
		t.Fatalf("server time %d", again.ServerTimeUnix)
	}

	bob, err := e.JoinPlayer("bob", testT0)
	if err != nil {
		t.Fatalf("join bob: %v", err)
	}
	a, b := alice.Settlements[0], bob.Settlements[0]
	if a.ID == b.ID || (a.X == b.X && a.Y == b.Y) {
		t.Fatalf("alice %+v and bob %+v share a settlement or a cell", a, b)
	}
	if v := e.World.Settlements[b.ID]; v.PlayerID != "bob" {
		t.Fatalf("bob's settlement owned by %q", v.PlayerID)
	}
	if c := e.World.CellAt(b.X, b.Y); c.SettlementID != b.ID {
		t.Fatalf("cell (%d,%d) holds %q, want %q", b.X, b.Y, c.SettlementID, b.ID)
	}
	if len(e.World.Players) != 2 {
		t.Fatalf("players %d, want 2", len(e.World.Players))
	}
}

// Без debugMode регистрации нет: входит только существующий игрок.
func TestJoinPlayerWithoutDebugMode(t *testing.T) {
	e := newTestEngine(t, testT0)
	e.Cfg.World.DebugMode = false
	newPlayerSettlement(t, e, "p1", 10, 10, testT0)

	if _, err := e.JoinPlayer("p1", testT0); err != nil {
		t.Fatalf("existing player: %v", err)
	}
	if _, err := e.JoinPlayer("stranger", testT0); err == nil || !strings.Contains(err.Error(), "registration") {
		t.Fatalf("unknown player: err %v, want registration error", err)
	}
	if _, ok := e.World.Players["stranger"]; ok {
		t.Fatal("unknown player was created without debugMode")
	}
	if _, err := e.JoinPlayer("", testT0); err == nil {
		t.Fatal("empty player id accepted")
	}
}

// Команды на чужое поселение отклоняются и ничего не меняют.
func TestCommandsRejectForeignSettlement(t *testing.T) {
	e := newTestEngine(t, testT0)
	e.Cfg.World.DebugMode = true
	mine := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	foreign := newPlayerSettlement(t, e, "p2", -10, -10, testT0)
	concreteBefore := foreign.ResourcesMilli["concrete"]

	if err := e.AddResources("p1", foreign.ID, map[string]int64{"concrete": 100}, testT0); err == nil {
		t.Fatal("add_resources to a foreign settlement accepted")
	}
	if err := e.UpgradeBuilding("p1", foreign.ID, "hq", testT0); err == nil {
		t.Fatal("upgrade_building in a foreign settlement accepted")
	}
	if err := e.TrainUnits("p1", foreign.ID, "militia", 1, testT0); err == nil {
		t.Fatal("train_unit in a foreign settlement accepted")
	}
	if err := e.InstantComplete("p1", foreign.ID, testT0); err == nil {
		t.Fatal("finish_now in a foreign settlement accepted")
	}
	if foreign.BuildJob != nil || trainQueueRemaining(foreign.TrainQueue) != 0 || foreign.ResourcesMilli["concrete"] != concreteBefore {
		t.Fatalf("foreign settlement changed: %+v", foreign)
	}

	if err := e.AddResources("p1", mine.ID, map[string]int64{"concrete": 100}, testT0); err != nil {
		t.Fatalf("add_resources to own settlement: %v", err)
	}
	if err := e.UpgradeBuilding("p1", mine.ID, "hq", testT0); err != nil {
		t.Fatalf("upgrade_building in own settlement: %v", err)
	}
}

// Состояние игрока содержит только его поселения.
func TestPlayerStateUsesOwnSettlement(t *testing.T) {
	e := newTestEngine(t, testT0)
	newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v2 := newPlayerSettlement(t, e, "p2", -10, -10, testT0)
	v2.Units = map[string]int{"militia": 7}

	st := e.PlayerState("p2", testT0)
	if len(st.Settlements) != 1 || st.Settlements[0].ID != v2.ID || st.Settlements[0].Units["militia"] != 7 {
		t.Fatalf("p2 state settlements %+v, want only own %s with 7 militia", st.Settlements, v2.ID)
	}
	if st.Settlements[0].Name != "Settlement of Player p2" {
		t.Fatalf("unexpected settlement name %q", st.Settlements[0].Name)
	}
	if st := e.PlayerState("nobody", testT0); len(st.Settlements) != 0 || len(st.Marches) != 0 {
		t.Fatalf("unknown player got state %+v", st)
	}
}

// Марши в состоянии: свои и вражеские на свои поселения; чужие мимо - нет.
func TestPlayerStateMarches(t *testing.T) {
	e := newTestEngine(t, testT0)
	v1 := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v2 := newPlayerSettlement(t, e, "p2", -10, -10, testT0)
	v3 := newPlayerSettlement(t, e, "p3", 20, 20, testT0)
	add := func(id, player string, target *domain.Settlement, typ domain.MarchType, arrive int64) {
		e.addMarch(&domain.March{ID: id, PlayerID: player, Type: typ, Infantry: 1,
			TargetSettlementID: target.ID, DepartUnix: testT0, ArriveUnix: testT0 + arrive})
	}
	add("own", "p1", v2, domain.MarchAttack, 20)
	add("incoming", "p2", v1, domain.MarchAttack, 10)
	add("camp", "", v1, domain.MarchAttack, 30)
	add("other", "p2", v3, domain.MarchAttack, 40)

	st := e.PlayerState("p1", testT0)
	got := make([]string, 0, len(st.Marches))
	for _, m := range st.Marches {
		got = append(got, fmt.Sprintf("%s:%v", m.ID, m.Incoming))
	}
	if want := "[incoming:true own:false camp:true]"; fmt.Sprint(got) != want {
		t.Fatalf("p1 marches %v, want %s", got, want)
	}
}

// Снимок не ссылается на изменяемое состояние мира: сессия сериализует его в
// своей горутине, пока симуляция идёт дальше.
func TestPlayerStateIsSnapshot(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	if err := e.StartConstruction("p1", v.ID, "hq", testT0); err != nil {
		t.Fatalf("start construction: %v", err)
	}
	st := e.PlayerState("p1", testT0)
	before, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	v.ResourcesMilli["concrete"] += 5000
	v.BuildJob.TargetLevel = 99
	v.Units = map[string]int{"militia": 42}
	after, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("snapshot changed with the world:\n%s\n%s", before, after)
	}
}

// Скорость производства в состоянии совпадает с тем, что реально начисляется
// за час.
func TestProductionRateMatchesAccrual(t *testing.T) {
	e := newTestEngine(t, testT0)
	e.Cfg.World.BaseProductionPerHour = 7
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Buildings["rubble_crusher"] = 1
	for resID := range v.ResourcesMilli {
		v.ResourcesMilli[resID] = 0
	}
	rates := e.productionRate(v)
	e.settle(v, testT0+3600)
	for resID, rate := range rates {
		if got := v.ResourcesMilli[resID]; got != rate*1000 {
			t.Fatalf("%s: accrued %d milli in an hour, rate says %d/h", resID, got, rate)
		}
	}
}
