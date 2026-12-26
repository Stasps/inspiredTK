package sim

import (
	"encoding/json"
	"io"
	"testing"

	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/persistence"
)

// liveRun повторяет живой цикл сервера: перед командой события до её
// времени, команда пишется в журнал (через JSON, как в файле) и выполняется;
// между командами - чтения состояния, как рассылка игрокам.
type liveRun struct {
	t       *testing.T
	e       *Engine
	records []persistence.JournalRecord
	failed  int
}

func (r *liveRun) cmd(at int64, player, name string, data map[string]any) {
	r.t.Helper()
	r.e.Advance(at)
	raw, err := json.Marshal(persistence.JournalRecord{Seq: int64(len(r.records) + 1), At: at, Player: player, Cmd: name, Data: data})
	if err != nil {
		r.t.Fatalf("encode record: %v", err)
	}
	var rec persistence.JournalRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		r.t.Fatalf("decode record: %v", err)
	}
	r.records = append(r.records, rec)
	if name == CmdJoinPlayer {
		_, err = r.e.JoinPlayer(player, at)
	} else {
		err = r.e.ApplyCommand(player, name, rec.Data, at)
	}
	if err != nil {
		r.failed++
	}
}

// read - рассылка состояния: события до at, затем снимки всем игрокам.
func (r *liveRun) read(at int64) {
	r.e.ChangedPlayers(at)
	for id := range r.e.World.Players {
		r.e.PlayerState(id, at)
	}
}

func (r *liveRun) settlement(player string) string {
	return r.e.World.Players[player].SettlementIDs[0]
}

func worldJSON(t *testing.T, w *domain.World) string {
	t.Helper()
	data, err := json.Marshal(w)
	if err != nil {
		t.Fatalf("marshal world: %v", err)
	}
	return string(data)
}

// Восстановление = снапшот + повтор журнала команд даёт тот же мир, что и
// живой сервер, хотя живой мир ещё читался (рассылка) в другие моменты.
// Базовая выработка с дробным приростом в секунду: досчёт ресурсов при
// чтении живого мира сразу дал бы расхождение из-за округления.
func TestJournalReplayGivesSameWorld(t *testing.T) {
	live := newTestEngine(t, testT0)
	live.Cfg.World.DebugMode = true
	live.Cfg.World.BaseProductionPerHour = 7
	snapshot := worldJSON(t, live.World)

	r := &liveRun{t: t, e: live}
	r.cmd(testT0, "alice", CmdJoinPlayer, nil)
	r.cmd(testT0+3, "bob", CmdJoinPlayer, nil)
	r.read(testT0 + 7)
	alice, bob := r.settlement("alice"), r.settlement("bob")
	r.cmd(testT0+10, "alice", "upgrade_building", map[string]any{"settlementId": alice, "building": "hq"})
	r.read(testT0 + 13)
	r.read(testT0 + 29)
	r.cmd(testT0+31, "bob", "add_resources", map[string]any{"settlementId": bob, "concrete": 50, "nope": 1})
	r.cmd(testT0+40, "bob", "add_resources", map[string]any{"settlementId": bob, "concrete": 2000, "food": 300})
	r.cmd(testT0+41, "alice", "train_unit", map[string]any{"settlementId": alice, "unit": "militia", "count": 3})
	r.cmd(testT0+77, "bob", "upgrade_building", map[string]any{"settlementId": bob, "building": "barracks"})
	r.cmd(testT0+78, "bob", "upgrade_field", map[string]any{"settlementId": bob, "fieldIndex": 12})
	for at := testT0 + 100; at < testT0+2000; at += 37 {
		r.read(at)
	}
	r.cmd(testT0+1500, "alice", "upgrade_field", map[string]any{"settlementId": alice, "fieldIndex": 12})
	r.cmd(testT0+1600, "alice", "finish_now", map[string]any{"settlementId": alice})
	r.cmd(testT0+1601, "bob", "finish_now", map[string]any{"settlementId": bob})
	r.cmd(testT0+1602, "bob", "train_unit", map[string]any{"settlementId": bob, "unit": "militia", "count": 5})
	r.cmd(testT0+2100, "alice", "skip_time", map[string]any{"seconds": 2 * 86400})
	r.read(testT0 + 2101)
	r.cmd(testT0+2200, "carol", CmdJoinPlayer, nil)
	final := testT0 + 4*86400
	for at := testT0 + 2500; at < final; at += 3607 {
		r.read(at)
	}
	live.Advance(final)

	if r.failed == 0 || r.failed == len(r.records) {
		t.Fatalf("scenario must mix failed and successful commands: %d of %d failed", r.failed, len(r.records))
	}

	var w domain.World
	if err := json.Unmarshal([]byte(snapshot), &w); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	restored := NewEngine(live.Cfg, &w, persistence.NewEventLog(io.Discard))
	for _, rec := range r.records {
		_ = restored.ReplayRecord(rec)
	}
	restored.Advance(final)

	got, want := worldJSON(t, restored.World), worldJSON(t, live.World)
	if got != want {
		t.Fatalf("replayed world differs from the live one\nlive:     %.600s\nreplayed: %.600s", want, got)
	}
	if live.World.EventSeq < 5 {
		t.Fatalf("scenario fired too few events: event seq %d", live.World.EventSeq)
	}
}

// Чтение состояния игрока не меняет мир, даже если с прошлого изменения
// прошло время и стройка, тренировка или голод уже должны были сработать.
func TestReadDoesNotChangeWorld(t *testing.T) {
	e := newTestEngine(t, testT0)
	e.Cfg.World.BaseProductionPerHour = 7
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	v.Buildings["barracks"] = 1
	v.Units = map[string]int{"militia": 15}
	if err := e.StartConstruction("p1", v.ID, "hq", testT0); err != nil {
		t.Fatalf("start construction: %v", err)
	}
	v.ResourcesMilli["food"] = 10_000
	v.TrainQueue = []domain.TrainOrder{{UnitType: "militia", Count: 1}, {UnitType: "guard", Count: 1}}
	v.TrainNextFinishUnix = testT0 + 30
	v.HungerCheckUnix = testT0 + HungerIntervalSeconds
	before := worldJSON(t, e.World)
	later := testT0 + 2*HungerIntervalSeconds
	st := e.PlayerState("p1", later)
	if after := worldJSON(t, e.World); after != before {
		t.Fatal("PlayerState changed the world")
	}
	// Снимок при этом досчитан до момента чтения.
	s := st.Settlements[0]
	if s.BuildJob != nil {
		t.Fatalf("snapshot still shows the finished construction: %+v", s.BuildJob)
	}
	if s.Units["militia"] != 16 || s.Units["guard"] != 1 {
		t.Fatalf("snapshot training queue not projected: %+v", s.Units)
	}
	if !s.Hungry {
		t.Fatalf("snapshot hunger check not projected: %+v", s)
	}
	if s.Resources["concrete"].AmountMilli <= v.ResourcesMilli["concrete"] {
		t.Fatalf("snapshot resources not accrued: %d <= %d", s.Resources["concrete"].AmountMilli, v.ResourcesMilli["concrete"])
	}
}

func TestJournalReplayWithMarchesAndReinforcements(t *testing.T) {
	live := newTestEngine(t, testT0)
	live.Cfg.World.DebugMode = true
	camp := placeCamp(t, live, 6, 8, 1)
	camp.StockMilli = map[string]int64{"concrete": 200_000, "metal": 150_000}
	camp.NextAttackUnix = testT0 + 10*86400
	live.armCamp(camp, testT0)
	snapshot := worldJSON(t, live.World)

	r := &liveRun{t: t, e: live}
	r.cmd(testT0, "alice", CmdJoinPlayer, nil)
	r.cmd(testT0+1, "bob", CmdJoinPlayer, nil)
	alice, bob := r.settlement("alice"), r.settlement("bob")
	bobS := live.World.Settlements[bob]
	r.cmd(testT0+2, "alice", "add_resources", map[string]any{"settlementId": alice, "concrete": 2000, "plastic": 2000, "metal": 1000, "food": 1000})
	r.cmd(testT0+3, "alice", "upgrade_building", map[string]any{"settlementId": alice, "building": "barracks"})
	r.cmd(testT0+4, "alice", "finish_now", map[string]any{"settlementId": alice})
	r.cmd(testT0+5, "alice", "train_unit", map[string]any{"settlementId": alice, "unit": "militia", "count": 10})
	r.cmd(testT0+6, "alice", "finish_now", map[string]any{"settlementId": alice})

	// Отправка атаки на лагерь и отмена.
	r.cmd(testT0+10, "alice", "send_march", map[string]any{
		"settlementId": alice, "type": "attack", "toX": 6, "toY": 8, "unit": "militia", "count": 3,
	})
	var cancelID string
	for id, m := range live.World.Marches {
		if m.Type == domain.MarchAttack {
			cancelID = id
		}
	}
	if cancelID == "" {
		t.Fatal("expected attack march to cancel")
	}
	r.cmd(testT0+15, "alice", "cancel_march", map[string]any{"marchId": cancelID})
	r.read(testT0 + 25)

	// Повторная атака на лагерь и подкрепление к bob.
	r.cmd(testT0+30, "alice", "send_march", map[string]any{
		"settlementId": alice, "type": "attack", "toX": 6, "toY": 8, "count": 4,
	})
	r.cmd(testT0+31, "alice", "send_march", map[string]any{
		"settlementId": alice, "type": "reinforce", "toX": bobS.X, "toY": bobS.Y, "count": 3,
	})
	var reinfArrive int64
	for _, m := range live.World.Marches {
		if m.Type == domain.MarchReinforce {
			reinfArrive = m.ArriveUnix
		}
	}
	r.read(reinfArrive + 1)
	r.cmd(reinfArrive+10, "bob", "recall_reinforcement", map[string]any{
		"fromSettlementId": bob, "originSettlementId": alice, "count": 1,
	})
	r.cmd(reinfArrive+11, "alice", "recall_reinforcement", map[string]any{
		"fromSettlementId": bob, "originSettlementId": alice,
	})
	final := reinfArrive + 2*86400
	live.Advance(final)

	var w domain.World
	if err := json.Unmarshal([]byte(snapshot), &w); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	restored := NewEngine(live.Cfg, &w, persistence.NewEventLog(io.Discard))
	for _, rec := range r.records {
		_ = restored.ReplayRecord(rec)
	}
	restored.Advance(final)

	got, want := worldJSON(t, restored.World), worldJSON(t, live.World)
	if got != want {
		t.Fatalf("replayed world with marches differs from live\nlive:     %.600s\nreplayed: %.600s", want, got)
	}
	if r.failed != 0 {
		t.Fatalf("expected all commands to succeed, got %d failed", r.failed)
	}
}

func TestJournalReplayV030Gameplay(t *testing.T) {
	live := newTestEngine(t, testT0)
	live.Cfg.World.DebugMode = true
	live.Cfg.World.BaseProductionPerHour = 10
	snapshot := worldJSON(t, live.World)

	r := &liveRun{t: t, e: live}
	r.cmd(testT0, "alice", CmdJoinPlayer, nil)
	r.cmd(testT0+1, "bob", CmdJoinPlayer, nil)
	alice, bob := r.settlement("alice"), r.settlement("bob")
	bobS := live.World.Settlements[bob]

	r.cmd(testT0+2, "alice", "add_resources", map[string]any{"settlementId": alice, "concrete": 5000, "plastic": 5000, "metal": 5000, "food": 1000})
	r.cmd(testT0+3, "alice", "upgrade_building", map[string]any{"settlementId": alice, "building": "barracks"})
	r.cmd(testT0+4, "alice", "finish_now", map[string]any{"settlementId": alice})
	r.cmd(testT0+5, "alice", "upgrade_building", map[string]any{"settlementId": alice, "building": "warehouse"})
	r.cmd(testT0+6, "alice", "finish_now", map[string]any{"settlementId": alice})
	r.cmd(testT0+7, "alice", "train_unit", map[string]any{"settlementId": alice, "unit": "militia", "count": 15})
	r.cmd(testT0+8, "alice", "train_unit", map[string]any{"settlementId": alice, "unit": "guard", "count": 5})
	r.read(testT0 + 100)
	r.cmd(testT0+200, "alice", "finish_now", map[string]any{"settlementId": alice})
	// PvP-нападение и грабёж поселения bob.
	r.cmd(testT0+210, "alice", "send_march", map[string]any{
		"settlementId": alice, "type": "attack", "toX": bobS.X, "toY": bobS.Y, "units": map[string]any{"militia": 5, "guard": 2},
	})
	// Пропускаем несколько часов, чтобы прошли бой, возврат и голод (10 еды/ч vs 13 прокорм).
	r.cmd(testT0+300, "alice", "skip_time", map[string]any{"seconds": 4 * 3600})
	r.read(testT0 + 301)
	final := testT0 + 6*3600
	live.Advance(final)

	var w domain.World
	if err := json.Unmarshal([]byte(snapshot), &w); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	restored := NewEngine(live.Cfg, &w, persistence.NewEventLog(io.Discard))
	for _, rec := range r.records {
		_ = restored.ReplayRecord(rec)
	}
	restored.Advance(final)

	got, want := worldJSON(t, restored.World), worldJSON(t, live.World)
	if got != want {
		t.Fatalf("replayed v0.3.0 world differs from live\nlive:     %.600s\nreplayed: %.600s", want, got)
	}
	if r.failed != 0 {
		t.Fatalf("expected all v0.3.0 commands to succeed, got %d failed", r.failed)
	}
}

func TestJournalReplayV031FieldsAndSpiral(t *testing.T) {
	live := newTestEngine(t, testT0)
	live.Cfg.World.DebugMode = true
	live.Cfg.World.BaseProductionPerHour = 10
	snapshot := worldJSON(t, live.World)

	r := &liveRun{t: t, e: live}
	r.cmd(testT0, "alice", CmdJoinPlayer, nil)
	r.cmd(testT0+1, "bob", CmdJoinPlayer, nil)
	r.cmd(testT0+2, "carol", CmdJoinPlayer, nil)
	alice := r.settlement("alice")
	bobS := live.World.Settlements[r.settlement("bob")]

	r.cmd(testT0+3, "alice", "add_resources", map[string]any{"settlementId": alice, "concrete": 15000, "plastic": 15000, "metal": 15000, "food": 15000})
	// Прокачиваем первое поле rubble_crusher до 5 ур., чтобы открыть concrete_plant.
	for lvl := 1; lvl <= 5; lvl++ {
		r.cmd(testT0+int64(10+lvl*2), "alice", "upgrade_field", map[string]any{"settlementId": alice, "fieldIndex": 0})
		r.cmd(testT0+int64(11+lvl*2), "alice", "finish_now", map[string]any{"settlementId": alice})
	}
	// Поднимаем hq до 5 ур. и строим concrete_plant.
	for lvl := 2; lvl <= 5; lvl++ {
		r.cmd(testT0+int64(30+lvl*2), "alice", "upgrade_building", map[string]any{"settlementId": alice, "building": "hq"})
		r.cmd(testT0+int64(31+lvl*2), "alice", "finish_now", map[string]any{"settlementId": alice})
	}
	r.cmd(testT0+50, "alice", "upgrade_building", map[string]any{"settlementId": alice, "building": "concrete_plant"})
	r.cmd(testT0+51, "alice", "finish_now", map[string]any{"settlementId": alice})
	r.cmd(testT0+52, "alice", "upgrade_building", map[string]any{"settlementId": alice, "building": "barracks"})
	r.cmd(testT0+53, "alice", "finish_now", map[string]any{"settlementId": alice})
	r.cmd(testT0+54, "alice", "train_unit", map[string]any{"settlementId": alice, "unit": "militia", "count": 4})
	r.cmd(testT0+55, "alice", "train_unit", map[string]any{"settlementId": alice, "unit": "guard", "count": 2})
	r.cmd(testT0+56, "alice", "finish_now", map[string]any{"settlementId": alice})
	r.cmd(testT0+60, "alice", "send_march", map[string]any{
		"settlementId": alice, "type": "attack", "toX": bobS.X, "toY": bobS.Y,
		"units": map[string]any{"militia": 3, "guard": 1},
	})
	r.read(testT0 + 70)
	final := testT0 + 12*3600
	live.Advance(final)

	var w domain.World
	if err := json.Unmarshal([]byte(snapshot), &w); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	restored := NewEngine(live.Cfg, &w, persistence.NewEventLog(io.Discard))
	for _, rec := range r.records {
		_ = restored.ReplayRecord(rec)
	}
	restored.Advance(final)

	got, want := worldJSON(t, restored.World), worldJSON(t, live.World)
	if got != want {
		t.Fatalf("replayed v0.3.1 world differs from live\nlive:     %.600s\nreplayed: %.600s", want, got)
	}
	if r.failed != 0 {
		t.Fatalf("expected all v0.3.1 commands to succeed, got %d failed", r.failed)
	}
}
