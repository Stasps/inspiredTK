package persistence_test

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/persistence"
)

func testWorld() *domain.World {
	return &domain.World{
		Seed:       42,
		RngCounter: 7,
		IDCounter:  3,
		EventSeq:   2,
		Events: []*domain.ScheduledEvent{
			{ID: "e2", Seq: 2, Kind: domain.EventMarchArrive, EntityType: "march", EntityID: "m1", FireUnix: 1_700_000_600},
			{ID: "e1", Seq: 1, Kind: domain.EventBuildFinish, EntityType: "settlement", EntityID: "s1", FireUnix: 1_700_010_000},
		},
		CreatedUnix: 1_700_000_000,
		MapSize:     2,
		Cells: []*domain.Cell{
			{X: 0, Y: 0, Type: domain.CellRadarBase, RadarID: "radar_center"},
			{X: 1, Y: 0, Type: domain.CellWasteland},
			{X: 0, Y: 1, Type: domain.CellSettleable, Layout: "layout_4_4_4_6", SettlementID: "s1"},
			{X: 1, Y: 1, Type: domain.CellSettleable, Layout: "layout_4_4_4_6", CampID: "c1"},
		},
		Players: map[string]*domain.Player{
			"p1": {ID: "p1", Name: "P1", Windows: [2]int{10, 19}, SettlementIDs: []string{"s1"}},
		},
		Settlements: map[string]*domain.Settlement{
			"s1": {
				ID: "s1", PlayerID: "p1", Name: "Settlement of P1", X: 0, Y: 1,
				Layout:              "layout_4_4_4_6",
				Fields:              []domain.ResourceField{{BuildingKey: "rubble_crusher", Level: 2}, {BuildingKey: "greenhouse", Level: 1}},
				Buildings:           map[string]int{"hq": 1},
				ResourcesMilli:      map[string]int64{"concrete": 510_000, "food": 999_999},
				LastSettledUnix:     1_700_003_600,
				BuildJob:            &domain.BuildJob{BuildingKey: "greenhouse", FieldIndex: 1, TargetLevel: 2, FinishUnix: 1_700_010_000, EventID: "e1"},
				TrainQueue:          []domain.TrainOrder{{UnitType: "militia", Count: 2}},
				TrainNextFinishUnix: 1_700_004_000,
				Units:               map[string]int{"militia": 5},
			},
		},
		Camps: map[string]*domain.Camp{
			"c1": {ID: "c1", X: 1, Y: 1, Infantry: 25, StockMilli: map[string]int64{"concrete": 300_000}, NextAttackUnix: 1_700_086_400},
		},
		Marches: map[string]*domain.March{
			"m1": {
				ID: "m1", PlayerID: "p1", Type: domain.MarchAttack, Infantry: 4,
				FromX: 0, FromY: 1, ToX: 1, ToY: 1,
				OriginSettlementID: "s1", TargetCampID: "c1",
				DepartUnix: 1_700_000_000, ArriveUnix: 1_700_000_600, ProvisionMilli: 40_000, EventID: "e2",
			},
		},
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	path := t.TempDir() + "/snapshot.json"
	snap := persistence.NewSnapshot(testWorld(), 1_700_005_000, 17, "cfg-hash")
	if err := persistence.SaveSnapshot(path, snap); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, _, _, err := persistence.LoadSnapshot(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal original: %v", err)
	}
	got, err := json.Marshal(loaded)
	if err != nil {
		t.Fatalf("marshal loaded: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("round trip mismatch:\ngot  %s\nwant %s", got, want)
	}
}

func TestSnapshotHasVersionAndMetadata(t *testing.T) {
	path := t.TempDir() + "/snapshot.json"
	if err := persistence.SaveSnapshot(path, persistence.NewSnapshot(testWorld(), 1_700_005_000, 17, "cfg-hash")); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, _, _, err := persistence.LoadSnapshot(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.Version != domain.SnapshotVersion {
		t.Fatalf("version: got %d", loaded.Version)
	}
	if loaded.ServerTimeUnix != 1_700_005_000 || loaded.LastEventID != 17 || loaded.ConfigHash != "cfg-hash" {
		t.Fatalf("metadata lost: time %d, last event %d, config hash %q", loaded.ServerTimeUnix, loaded.LastEventID, loaded.ConfigHash)
	}
	// Планировщик - часть состояния: события и счётчик переживают снапшот.
	if loaded.World.EventSeq != 2 || len(loaded.World.Events) != 2 {
		t.Fatalf("scheduler lost: seq %d, %d events", loaded.World.EventSeq, len(loaded.World.Events))
	}
}

func TestSnapshotRejectsUnknownVersion(t *testing.T) {
	path := t.TempDir() + "/snapshot.json"
	raw := `{"version": 999, "tick": 0, "serverTimeUnix": 0, "world": {}}`
	if err := writeFile(path, raw); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, _, _, err := persistence.LoadSnapshot(path)
	if !errors.Is(err, persistence.ErrSnapshotVersion) {
		t.Fatalf("want version error, got %v", err)
	}
}

func TestLoadMissingSnapshotReturnsNil(t *testing.T) {
	snap, _, _, err := persistence.LoadSnapshot(t.TempDir() + "/no-such-file.json")
	if err != nil || snap != nil {
		t.Fatalf("missing snapshot must be (nil, nil), got %v, %v", snap, err)
	}
}

func TestEventLogAppendsJSONLines(t *testing.T) {
	var buf strings.Builder
	log := persistence.NewEventLog(&buf)
	ev := persistence.BattleEvent{
		EventID: "e1", TimeUnix: 2, Mode: "attack", MarchID: "m1",
		AttackerID: "p1", DefenderID: "c1",
		AttackerBefore: 10, DefenderBefore: 3,
		AttackerLosses: 4, DefenderLosses: 3, AttackerWon: true,
	}
	if err := log.LogBattle(ev); err != nil {
		t.Fatalf("log: %v", err)
	}
	if err := log.LogBattle(ev); err != nil {
		t.Fatalf("log: %v", err)
	}
	ev.EventID = "e2"
	if err := log.LogBattle(ev); err != nil {
		t.Fatalf("log: %v", err)
	}
	// Повтор боя с тем же EventID (повтор журнала команд) не дублируется.
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 JSONL lines, got %d", len(lines))
	}
	for _, line := range lines {
		var decoded persistence.BattleEvent
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("invalid JSONL line: %v", err)
		}
		if decoded.Type != "battle" {
			t.Fatalf("event type: %q", decoded.Type)
		}
	}
}

func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o644)
}
