package sim

import (
	"fmt"
	"testing"

	"inspiredtk/server/internal/domain"
)

// placeCamp ставит тестовый лагерь на клетку, вытесняя сгенерированный.
func placeCamp(t *testing.T, e *Engine, x, y, army int) *domain.Camp {
	t.Helper()
	cell := e.World.CellAt(x, y)
	if cell == nil {
		t.Fatalf("cell (%d,%d) outside map", x, y)
	}
	if cell.SettlementID != "" {
		t.Fatalf("cell (%d,%d) occupied by settlement", x, y)
	}
	if cell.CampID != "" {
		delete(e.World.Camps, cell.CampID)
	}
	camp := &domain.Camp{
		ID:         fmt.Sprintf("tc-%d-%d", x, y),
		X:          x,
		Y:          y,
		Infantry:   army,
		StockMilli: map[string]int64{"concrete": 300_000},
	}
	cell.CampID = camp.ID
	e.World.Camps[camp.ID] = camp
	return camp
}

// prepareWarSettlement - поселение с 20 ополченцами и запасом еды.
func prepareWarSettlement(t *testing.T, e *Engine, x, y int, now int64) *domain.Settlement {
	t.Helper()
	v := newPlayerSettlement(t, e, "p1", x, y, now)
	v.Units = map[string]int{"militia": 20}
	v.ResourcesMilli["food"] = 1_000_000
	return v
}

func TestMarchProvisionTiersAndTravelTime(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := prepareWarSettlement(t, e, 10, 10, testT0)

	cases := []struct {
		name        string
		x, y        int
		wantPerUnit int64
		wantTravel  int64
	}{
		{"exactly 10 cells", 16, 18, 10, 6000},          // sqrt(36+64) = 10
		{"exactly 30 cells", 10, 40, 25, 18000},         // ровно 30 клеток
		{"31 cells", 10, 41, 50, 18600},                 // свыше 30
		{"10.6 cells rounds to tier 25", 17, 18, 25, 0}, // sqrt(49+64) ~ 10.63
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			placeCamp(t, e, tc.x, tc.y, 1)
			foodBefore := v.ResourcesMilli["food"]
			id, err := e.SendMarch("p1", v.ID, domain.MarchAttack, tc.x, tc.y, 1, testT0)
			if err != nil {
				t.Fatalf("send march: %v", err)
			}
			m := e.World.Marches[id]
			wantProvision := tc.wantPerUnit * 1_000
			if m.ProvisionMilli != wantProvision {
				t.Fatalf("provision: got %d, want %d", m.ProvisionMilli, wantProvision)
			}
			if got := foodBefore - v.ResourcesMilli["food"]; got != wantProvision {
				t.Fatalf("food deducted: got %d, want %d", got, wantProvision)
			}
			if tc.wantTravel > 0 {
				if got := m.ArriveUnix - m.DepartUnix; got != tc.wantTravel {
					t.Fatalf("travel seconds: got %d, want %d", got, tc.wantTravel)
				}
			}
			delete(e.World.Marches, id)
			v.Units = map[string]int{"militia": 20}
			v.ResourcesMilli["food"] = 2_000_000
		})
	}
}

func TestCancelMarchRefundsProvisionAndReturnsTroops(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := prepareWarSettlement(t, e, 10, 10, testT0)
	placeCamp(t, e, 16, 18, 1)

	id, err := e.SendMarch("p1", v.ID, domain.MarchAttack, 16, 18, 5, testT0)
	if err != nil {
		t.Fatalf("send march: %v", err)
	}
	if v.Units["militia"] != 15 {
		t.Fatalf("stationed after send: %d", v.Units["militia"])
	}
	foodBefore := v.ResourcesMilli["food"]
	if err := e.CancelMarch("p1", id, testT0+100); err != nil {
		t.Fatalf("cancel march: %v", err)
	}
	if _, ok := e.World.Marches[id]; ok {
		t.Fatalf("cancelled march still present")
	}
	// За 100 с стоявшие дома 15 ополченцев съели floor(15000*100/3600) = 416 милли-единиц еды.
	upkeep := int64(15_000) * 100 / 3600
	wantFood := foodBefore - upkeep + 50_000
	if v.ResourcesMilli["food"] != wantFood {
		t.Fatalf("provision not refunded properly: food got %d, want %d", v.ResourcesMilli["food"], wantFood)
	}
	if len(e.World.Marches) != 1 {
		t.Fatalf("want 1 return march, got %d", len(e.World.Marches))
	}
	e.Advance(testT0 + 200)
	if v.Units["militia"] != 20 {
		t.Fatalf("troops did not return: %d", v.Units["militia"])
	}
}

func TestCampBattleVictoryLootAndReturn(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := prepareWarSettlement(t, e, 10, 10, testT0)
	camp := placeCamp(t, e, 16, 18, 3)

	id, err := e.SendMarch("p1", v.ID, domain.MarchAttack, 16, 18, 10, testT0)
	if err != nil {
		t.Fatalf("send march: %v", err)
	}
	arrive := e.World.Marches[id].ArriveUnix
	e.Advance(arrive)
	if camp.Infantry != 0 {
		t.Fatalf("camp must be wiped: %d", camp.Infantry)
	}
	if len(camp.StockMilli) != 0 {
		t.Fatalf("camp stock must be looted: %v", camp.StockMilli)
	}
	if len(e.World.Marches) != 1 {
		t.Fatalf("want return march with survivors, got %d marches", len(e.World.Marches))
	}
	for _, m := range e.World.Marches {
		if m.Type != domain.MarchReturn || m.TotalUnits() != 6 {
			t.Fatalf("return march: %+v", m)
		}
		e.Advance(m.ArriveUnix)
	}
	if v.Units["militia"] != 16 {
		t.Fatalf("survivors must return home: %d", v.Units["militia"])
	}
	if v.ResourcesMilli["concrete"] != 500_000+300_000 {
		t.Fatalf("loot must reach settlement storage: %d", v.ResourcesMilli["concrete"])
	}
}

func TestMarchFailsWithoutTroopsOrFood(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	placeCamp(t, e, 16, 18, 1)
	if _, err := e.SendMarch("p1", v.ID, domain.MarchAttack, 16, 18, 1, testT0); err == nil {
		t.Fatalf("march without troops must fail")
	}
	v.Units = map[string]int{"militia": 5}
	v.ResourcesMilli["food"] = 0
	if _, err := e.SendMarch("p1", v.ID, domain.MarchAttack, 16, 18, 1, testT0); err == nil {
		t.Fatalf("march without provisions must fail")
	}
	if v.Units["militia"] != 5 {
		t.Fatalf("failed march must not move troops")
	}
}

func TestSimultaneousSpendsDoNotDoubleCharge(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Buildings = map[string]int{"hq": 1, "barracks": 1}
	v.ResourcesMilli = map[string]int64{"concrete": 85_000, "plastic": 65_000, "metal": 30_000, "food": 500_000}

	if err := e.StartTraining("p1", v.ID, 1, testT0); err != nil {
		t.Fatalf("training: %v", err)
	}
	idx := firstFieldIndex(t, v, "rubble_crusher")
	if err := e.StartFieldConstruction("p1", v.ID, idx, testT0); err == nil {
		t.Fatalf("construction must fail: concrete already spent on training")
	}
	if v.ResourcesMilli["concrete"] != 0 {
		t.Fatalf("concrete charged twice: %d", v.ResourcesMilli["concrete"])
	}
	if v.BuildJob != nil {
		t.Fatalf("failed construction left a build job")
	}
}

func TestCampLootLimitedByCarryCapacity(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := prepareWarSettlement(t, e, 10, 10, testT0)
	camp := placeCamp(t, e, 16, 18, 0)
	camp.StockMilli = map[string]int64{
		"concrete": 300_000,
		"metal":    100_000,
	}
	id, err := e.SendMarch("p1", v.ID, domain.MarchAttack, 16, 18, 4, testT0)
	if err != nil {
		t.Fatalf("send march: %v", err)
	}
	arrive := e.World.Marches[id].ArriveUnix
	e.Advance(arrive)
	if camp.StockMilli["concrete"] != 150_000 || camp.StockMilli["metal"] != 50_000 {
		t.Fatalf("unexpected camp remainder: %+v", camp.StockMilli)
	}
	concreteBefore := v.ResourcesMilli["concrete"]
	metalBefore := v.ResourcesMilli["metal"]
	if len(e.World.Marches) != 1 {
		t.Fatalf("want 1 return march, got %d", len(e.World.Marches))
	}
	for _, m := range e.World.Marches {
		if m.LootMilli["concrete"] != 150_000 || m.LootMilli["metal"] != 50_000 {
			t.Fatalf("unexpected loot: %+v", m.LootMilli)
		}
		e.Advance(m.ArriveUnix)
	}
	if v.ResourcesMilli["concrete"]-concreteBefore != 150_000 {
		t.Fatalf("concrete loot mismatch: %d", v.ResourcesMilli["concrete"]-concreteBefore)
	}
	if v.ResourcesMilli["metal"]-metalBefore != 50_000 {
		t.Fatalf("metal loot mismatch: %d", v.ResourcesMilli["metal"]-metalBefore)
	}

	stock := map[string]int64{"a": 1, "b": 1, "c": 1}
	got := takeLoot(stock, 2)
	if got["a"] != 1 || got["b"] != 1 || got["c"] != 0 {
		t.Fatalf("unexpected remainder split: got %+v, left %+v", got, stock)
	}
	if len(stock) != 1 || stock["c"] != 1 {
		t.Fatalf("unexpected stock after split: %+v", stock)
	}
}

func TestPvPLootLimitedByCarryCapacityAndReported(t *testing.T) {
	e := newTestEngine(t, testT0)
	attacker := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	defender := newPlayerSettlement(t, e, "p2", 13, 14, testT0)

	// Атакующий отправляет 2 байкера (грузоподъёмность 2 * 75 = 150 ед.).
	attacker.Units = map[string]int{"biker": 2}
	attacker.ResourcesMilli["food"] = 500_000
	attacker.ResourcesMilli["concrete"] = 0
	attacker.ResourcesMilli["plastic"] = 0
	attacker.ResourcesMilli["metal"] = 0

	defender.ResourcesMilli = map[string]int64{
		"concrete": 200_000,
		"plastic":  100_000,
		"metal":    0,
		"food":     0,
	}

	id, err := e.SendMarchUnits("p1", attacker.ID, domain.MarchAttack, 13, 14, map[string]int{"biker": 2}, testT0)
	if err != nil {
		t.Fatalf("send pvp raid: %v", err)
	}
	arrive := e.World.Marches[id].ArriveUnix
	e.Advance(arrive)

	// Из 300 ед. (200 concrete + 100 plastic) грузоподъёмность 150 уносит половину.
	if defender.ResourcesMilli["concrete"] != 100_000 || defender.ResourcesMilli["plastic"] != 50_000 {
		t.Fatalf("unexpected defender remainder: %+v", defender.ResourcesMilli)
	}
	if _, ok := defender.ResourcesMilli["metal"]; !ok {
		t.Fatal("defender resource map lost zero-value metal key")
	}
	atkRep := e.PlayerState("p1", arrive).Reports[0]
	defRep := e.PlayerState("p2", arrive).Reports[0]
	if atkRep.LootMilli["concrete"] != 100_000 || atkRep.LootMilli["plastic"] != 50_000 {
		t.Fatalf("attacker report loot mismatch: %+v", atkRep.LootMilli)
	}
	if defRep.LootMilli["concrete"] != 100_000 || defRep.LootMilli["plastic"] != 50_000 {
		t.Fatalf("defender report loot mismatch: %+v", defRep.LootMilli)
	}
	if atkRep.AttackerLabel != "Settlement of Player p1" || atkRep.DefenderLabel != "Settlement of Player p2" {
		t.Fatalf("report labels must use settlement names: atk=%q def=%q", atkRep.AttackerLabel, atkRep.DefenderLabel)
	}

	// Дожидаемся возврата отряда домой и проверяем доставку добычи.
	for _, m := range e.World.Marches {
		e.Advance(m.ArriveUnix)
	}
	if attacker.ResourcesMilli["concrete"] != 100_000 || attacker.ResourcesMilli["plastic"] != 50_000 {
		t.Fatalf("loot not delivered to attacker: %+v", attacker.ResourcesMilli)
	}
	if attacker.Units["biker"] != 2 {
		t.Fatalf("bikers did not return: %+v", attacker.Units)
	}
}

func TestReinforceSettlementAndRejectInvalidTargets(t *testing.T) {
	e := newTestEngine(t, testT0)
	v1 := prepareWarSettlement(t, e, 10, 10, testT0)
	v2 := newPlayerSettlement(t, e, "p2", 13, 14, testT0)
	placeCamp(t, e, 16, 18, 1)

	if _, err := e.SendMarch("p1", v1.ID, domain.MarchReinforce, 16, 18, 2, testT0); err == nil {
		t.Fatal("reinforcing a marauder camp must fail")
	}
	if _, err := e.SendMarch("p1", v1.ID, domain.MarchReinforce, 10, 10, 2, testT0); err == nil {
		t.Fatal("reinforcing own settlement must fail")
	}
	id, err := e.SendMarch("p1", v1.ID, domain.MarchReinforce, 13, 14, 5, testT0)
	if err != nil {
		t.Fatalf("send reinforce: %v", err)
	}
	arrive := e.World.Marches[id].ArriveUnix
	e.TakeTouched()
	e.Advance(arrive)
	if v2.Reinforcements[v1.ID]["militia"] != 5 {
		t.Fatalf("reinforcement not stationed: %+v", v2.Reinforcements)
	}
	touched := e.TakeTouched()
	if len(touched) != 2 || touched[0] != "p1" || touched[1] != "p2" {
		t.Fatalf("expected both p1 and p2 touched, got %v", touched)
	}
	st1 := e.PlayerState("p1", arrive)
	if len(st1.Settlements[0].ReinforcementsAway) != 1 || st1.Settlements[0].ReinforcementsAway[0].SettlementID != v2.ID || st1.Settlements[0].ReinforcementsAway[0].TotalUnits != 5 {
		t.Fatalf("unexpected ReinforcementsAway: %+v", st1.Settlements[0].ReinforcementsAway)
	}
	if st1.Settlements[0].ReinforcementsAway[0].SettlementName != "Settlement of Player p2" {
		t.Fatalf("unexpected settlementName: %q", st1.Settlements[0].ReinforcementsAway[0].SettlementName)
	}
	st2 := e.PlayerState("p2", arrive)
	if len(st2.Settlements[0].ReinforcementsHere) != 1 || st2.Settlements[0].ReinforcementsHere[0].SettlementID != v1.ID || st2.Settlements[0].ReinforcementsHere[0].TotalUnits != 5 {
		t.Fatalf("unexpected ReinforcementsHere: %+v", st2.Settlements[0].ReinforcementsHere)
	}
}

func TestBattleWithReinforcementsAndLossDistribution(t *testing.T) {
	e := newTestEngine(t, testT0)
	host := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	ally1 := newPlayerSettlement(t, e, "p2", 13, 10, testT0)
	ally2 := newPlayerSettlement(t, e, "p3", 10, 13, testT0)
	attacker := newPlayerSettlement(t, e, "p4", 16, 18, testT0)
	attacker.Units = map[string]int{"militia": 20}
	attacker.ResourcesMilli["food"] = 1_000_000

	host.Units = map[string]int{"militia": 6}
	host.Reinforcements = map[string]map[string]int{
		ally1.ID: {"militia": 4},
		ally2.ID: {"militia": 2},
	}
	id, err := e.SendMarch("p4", attacker.ID, domain.MarchAttack, 10, 10, 6, testT0)
	if err != nil {
		t.Fatalf("send attack: %v", err)
	}
	arrive := e.World.Marches[id].ArriveUnix
	e.TakeTouched()
	e.Advance(arrive)
	if host.Units["militia"] != 3 {
		t.Fatalf("host stationed: got %d, want 3", host.Units["militia"])
	}
	if host.Reinforcements[ally1.ID]["militia"] != 3 || host.Reinforcements[ally2.ID]["militia"] != 2 {
		t.Fatalf("unexpected reinforcements after battle: %+v", host.Reinforcements)
	}
	touched := e.TakeTouched()
	wantTouched := map[string]bool{"p1": true, "p2": true, "p3": true, "p4": true}
	if len(touched) != len(wantTouched) {
		t.Fatalf("touched mismatch: got %v, want keys %v", touched, wantTouched)
	}
	for _, pid := range touched {
		if !wantTouched[pid] {
			t.Fatalf("unexpected touched player %q in %v", pid, touched)
		}
	}

	attacker.Units = map[string]int{"militia": 20}
	attacker.ResourcesMilli["food"] = 1_000_000
	id2, err := e.SendMarch("p4", attacker.ID, domain.MarchAttack, 10, 10, 20, arrive)
	if err != nil {
		t.Fatalf("send second attack: %v", err)
	}
	arrive2 := e.World.Marches[id2].ArriveUnix
	e.TakeTouched()
	e.Advance(arrive2)
	if totalUnits(host.Units) != 0 || len(host.Reinforcements) != 0 {
		t.Fatalf("defense must be wiped: host=%+v reinf=%+v", host.Units, host.Reinforcements)
	}
	touched2 := e.TakeTouched()
	if len(touched2) != 4 {
		t.Fatalf("expected all 4 players touched on full wipe, got %v", touched2)
	}
}

func TestRecallReinforcementByOwnerAndHost(t *testing.T) {
	e := newTestEngine(t, testT0)
	v1 := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v2 := newPlayerSettlement(t, e, "p2", 13, 14, testT0)
	v2.Reinforcements = map[string]map[string]int{v1.ID: {"militia": 10}}

	if _, err := e.RecallReinforcement("p3", v2.ID, v1.ID, 5, testT0); err == nil {
		t.Fatal("stranger must not recall reinforcements")
	}
	m1, err := e.RecallReinforcement("p1", v2.ID, v1.ID, 4, testT0)
	if err != nil {
		t.Fatalf("owner partial recall: %v", err)
	}
	if v2.Reinforcements[v1.ID]["militia"] != 6 {
		t.Fatalf("remaining reinforcements: got %d, want 6", v2.Reinforcements[v1.ID]["militia"])
	}
	m2, err := e.RecallReinforcement("p2", v2.ID, v1.ID, 0, testT0)
	if err != nil {
		t.Fatalf("host full recall: %v", err)
	}
	if len(v2.Reinforcements) != 0 {
		t.Fatalf("reinforcements should be cleared: %+v", v2.Reinforcements)
	}
	arrive := max(e.World.Marches[m1].ArriveUnix, e.World.Marches[m2].ArriveUnix)
	e.Advance(arrive)
	if v1.Units["militia"] != 10 {
		t.Fatalf("recalled troops did not arrive home: got %d, want 10", v1.Units["militia"])
	}
}

func TestApplyCommandMarches(t *testing.T) {
	e := newTestEngine(t, testT0)
	v1 := prepareWarSettlement(t, e, 10, 10, testT0)
	v1.Units["biker"] = 2
	v2 := newPlayerSettlement(t, e, "p2", 13, 14, testT0)
	placeCamp(t, e, 16, 18, 1)

	if err := e.ApplyCommand("p1", "send_march", map[string]any{
		"settlementId": v1.ID,
		"type":         "attack",
		"toX":          16.0,
		"toY":          18.0,
		"unit":         "unknown",
		"count":        2.0,
	}, testT0); err == nil {
		t.Fatal("send_march with unknown unit must fail")
	}
	if err := e.ApplyCommand("p1", "send_march", map[string]any{
		"settlementId": v1.ID,
		"type":         "attack",
		"toX":          16.0,
		"toY":          18.0,
		"unit":         "biker",
		"count":        1.0,
	}, testT0); err != nil {
		t.Fatalf("send_march biker attack: %v", err)
	}
	var attackID string
	for id := range e.World.Marches {
		attackID = id
	}
	if err := e.ApplyCommand("p1", "cancel_march", map[string]any{
		"marchId": attackID,
	}, testT0+10); err != nil {
		t.Fatalf("cancel_march: %v", err)
	}
	if err := e.ApplyCommand("p1", "send_march", map[string]any{
		"settlementId": v1.ID,
		"type":         "reinforce",
		"toX":          13.0,
		"toY":          14.0,
		"count":        4.0,
	}, testT0+20); err != nil {
		t.Fatalf("send_march reinforce: %v", err)
	}
	var reinfArrive int64
	for _, m := range e.World.Marches {
		if m.Type == domain.MarchReinforce {
			reinfArrive = m.ArriveUnix
		}
	}
	e.Advance(reinfArrive)
	if v2.Reinforcements[v1.ID]["militia"] != 4 {
		t.Fatalf("reinforcement did not arrive: %+v", v2.Reinforcements)
	}
	if err := e.ApplyCommand("p2", "recall_reinforcement", map[string]any{
		"fromSettlementId":   v2.ID,
		"originSettlementId": v1.ID,
		"count":              2.0,
	}, reinfArrive+5); err != nil {
		t.Fatalf("recall_reinforcement partial: %v", err)
	}
	if err := e.ApplyCommand("p1", "recall_reinforcement", map[string]any{
		"fromSettlementId":   v2.ID,
		"originSettlementId": v1.ID,
	}, reinfArrive+6); err != nil {
		t.Fatalf("recall_reinforcement all: %v", err)
	}
	if len(v2.Reinforcements) != 0 {
		t.Fatalf("expected all reinforcements recalled: %+v", v2.Reinforcements)
	}
}

func TestBattleReportsCamp(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := prepareWarSettlement(t, e, 10, 10, testT0)
	c := placeCamp(t, e, 13, 14, 2)
	c.StockMilli = map[string]int64{"concrete": 150_000, "metal": 100_000}

	id1, err := e.SendMarch("p1", v.ID, domain.MarchAttack, 13, 14, 10, testT0)
	if err != nil {
		t.Fatalf("send win attack: %v", err)
	}
	arrive1 := e.World.Marches[id1].ArriveUnix
	e.Advance(arrive1)

	reps := e.World.Players["p1"].Reports
	if len(reps) != 1 {
		t.Fatalf("expected 1 report after win, got %d", len(reps))
	}
	winRep := reps[0]
	if winRep.Role != domain.ReportRoleAttacker || !winRep.AttackerWon {
		t.Fatalf("unexpected win report: %+v", winRep)
	}
	if winRep.AttackerLabel != "Settlement of Player p1" || winRep.DefenderLabel != c.ID {
		t.Fatalf("unexpected labels: %+v", winRep)
	}
	if winRep.AttackerSent != 10 || winRep.DefenderTotal != 2 || winRep.DefenderLosses != 2 {
		t.Fatalf("unexpected counts: %+v", winRep)
	}
	if winRep.LootMilli["concrete"] != 150_000 || winRep.LootMilli["metal"] != 100_000 {
		t.Fatalf("unexpected loot in win report: %+v", winRep.LootMilli)
	}

	c.Infantry = 20
	c.StockMilli = map[string]int64{"concrete": 200_000}
	id2, err := e.SendMarch("p1", v.ID, domain.MarchAttack, 13, 14, 1, arrive1+1)
	if err != nil {
		t.Fatalf("send lose attack: %v", err)
	}
	arrive2 := e.World.Marches[id2].ArriveUnix
	e.Advance(arrive2)

	st := e.PlayerState("p1", arrive2)
	if len(st.Reports) != 2 {
		t.Fatalf("expected 2 reports in state, got %d", len(st.Reports))
	}
	loseRep := st.Reports[0]
	if loseRep.AttackerWon || len(loseRep.LootMilli) != 0 {
		t.Fatalf("expected loss report without loot, got %+v", loseRep)
	}
	if st.Reports[1].ID != winRep.ID {
		t.Fatalf("expected older win report second, got %s then %s", st.Reports[0].ID, st.Reports[1].ID)
	}
	st.Reports[1].LootMilli["concrete"] = 0
	if e.World.Players["p1"].Reports[0].LootMilli["concrete"] != 150_000 {
		t.Fatal("mutating PlayerState report loot changed world state")
	}
}

func TestBattleReportsPvPAndReinforcements(t *testing.T) {
	e := newTestEngine(t, testT0)
	host := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	ally := newPlayerSettlement(t, e, "p2", 13, 10, testT0)
	attacker := newPlayerSettlement(t, e, "p3", 16, 18, testT0)
	attacker.Units = map[string]int{"militia": 10}
	attacker.ResourcesMilli["food"] = 1_000_000
	host.Units = map[string]int{"militia": 6}
	host.Reinforcements = map[string]map[string]int{ally.ID: {"militia": 6}}

	id, err := e.SendMarch("p3", attacker.ID, domain.MarchAttack, 10, 10, 6, testT0)
	if err != nil {
		t.Fatalf("send pvp attack: %v", err)
	}
	arrive := e.World.Marches[id].ArriveUnix
	e.Advance(arrive)

	atkRep := e.PlayerState("p3", arrive).Reports
	defRep := e.PlayerState("p1", arrive).Reports
	reinfRep := e.PlayerState("p2", arrive).Reports
	if len(atkRep) != 1 || atkRep[0].Role != domain.ReportRoleAttacker {
		t.Fatalf("attacker report mismatch: %+v", atkRep)
	}
	if len(defRep) != 1 || defRep[0].Role != domain.ReportRoleDefender {
		t.Fatalf("defender report mismatch: %+v", defRep)
	}
	if len(reinfRep) != 1 || reinfRep[0].Role != domain.ReportRoleReinforcement {
		t.Fatalf("reinforcement report mismatch: %+v", reinfRep)
	}
	if reinfRep[0].OwnBefore != 6 || reinfRep[0].OwnLosses != 2 {
		t.Fatalf("unexpected reinforcement own stats: %+v", reinfRep[0])
	}
	if reinfRep[0].DefenderTotal != 12 || reinfRep[0].DefenderLosses != 4 {
		t.Fatalf("unexpected total defender stats: %+v", reinfRep[0])
	}
	if reinfRep[0].AttackerPlayerID != "p3" || reinfRep[0].DefenderPlayerID != "p1" {
		t.Fatalf("unexpected participant ids: %+v", reinfRep[0])
	}
}

func TestBattleReportsMarauderAttack(t *testing.T) {
	e := newTestEngine(t, testT0)
	host := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	ally := newPlayerSettlement(t, e, "p2", 13, 10, testT0)
	c := placeCamp(t, e, 15, 15, 8)
	host.Units = map[string]int{"militia": 10}
	host.Reinforcements = map[string]map[string]int{ally.ID: {"militia": 5}}

	m := &domain.March{
		ID:                 e.newID("m"),
		Type:               domain.MarchAttack,
		Infantry:           8,
		FromX:              c.X,
		FromY:              c.Y,
		ToX:                host.X,
		ToY:                host.Y,
		OriginCampID:       c.ID,
		TargetSettlementID: host.ID,
		DepartUnix:         testT0,
		ArriveUnix:         testT0 + 60,
	}
	e.addMarch(m)
	e.Advance(testT0 + 60)

	defReps := e.World.Players["p1"].Reports
	reinfReps := e.World.Players["p2"].Reports
	if len(defReps) != 1 || defReps[0].AttackerPlayerID != "" || defReps[0].AttackerLabel != c.ID {
		t.Fatalf("unexpected marauder defender report: %+v", defReps)
	}
	if len(reinfReps) != 1 || reinfReps[0].Role != domain.ReportRoleReinforcement || reinfReps[0].OwnBefore != 5 {
		t.Fatalf("unexpected marauder reinforcement report: %+v", reinfReps)
	}
}

func TestBattleReportsLimit(t *testing.T) {
	e := newTestEngine(t, testT0)
	newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	total := MaxBattleReportsPerPlayer + 5
	for i := 0; i < total; i++ {
		e.addBattleReport("p1", &domain.BattleReport{
			TimeUnix:  testT0 + int64(i),
			Role:      domain.ReportRoleAttacker,
			MarchType: domain.MarchAttack,
		})
	}
	reps := e.World.Players["p1"].Reports
	if len(reps) != MaxBattleReportsPerPlayer {
		t.Fatalf("expected %d reports, got %d", MaxBattleReportsPerPlayer, len(reps))
	}
	wantOldest := testT0 + 5
	if reps[0].TimeUnix != wantOldest {
		t.Fatalf("oldest kept report time: got %d, want %d", reps[0].TimeUnix, wantOldest)
	}
	if reps[len(reps)-1].TimeUnix != testT0+int64(total-1) {
		t.Fatalf("newest kept report time: got %d, want %d", reps[len(reps)-1].TimeUnix, testT0+int64(total-1))
	}
}

func TestSendMarchForbidsNPCReinforce(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := prepareWarSettlement(t, e, 10, 10, testT0)
	placeCamp(t, e, 13, 14, 2)

	if _, err := e.SendMarch("p1", v.ID, domain.MarchReinforce, 13, 14, 1, testT0); err == nil {
		t.Fatal("reinforcing a marauder camp must fail")
	}

	npc := &domain.Settlement{
		ID:              "npc1",
		PlayerID:        "",
		X:               15,
		Y:               10,
		Buildings:       map[string]int{"hq": 1},
		ResourcesMilli:  map[string]int64{},
		LastSettledUnix: testT0,
	}
	e.World.Settlements[npc.ID] = npc
	e.World.CellAt(15, 10).SettlementID = npc.ID
	if _, err := e.SendMarch("p1", v.ID, domain.MarchReinforce, 15, 10, 1, testT0); err == nil {
		t.Fatal("reinforcing an NPC settlement must fail")
	}
}
