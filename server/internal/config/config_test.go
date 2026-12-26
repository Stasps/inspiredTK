package config

import (
	"strings"
	"testing"
)

func validConfig() *Config {
	return &Config{
		Resources: ResourcesFile{Resources: []ResourceConfig{
			{ID: "concrete", Category: "nonfood"},
			{ID: "food", Category: "food"},
		}},
		Buildings: BuildingsFile{Buildings: []BuildingConfig{
			{
				ID: "hq", MaxLevel: 2,
				Levels: []LevelConfig{
					{Level: 1, Cost: map[string]int64{"concrete": 10}, BuildSeconds: 10, BuildFactorPerMille: 1000},
					{Level: 2, Cost: map[string]int64{"concrete": 20}, BuildSeconds: 20, BuildFactorPerMille: 900},
				},
			},
			{
				ID: "rubble_crusher", MaxLevel: 1, IsField: true, ProductionResource: "concrete",
				Levels: []LevelConfig{{Level: 1, Cost: map[string]int64{"concrete": 10}, BuildSeconds: 10, ProductionPerHour: 5}},
			},
			{
				ID: "greenhouse", MaxLevel: 1, IsField: true, ProductionResource: "food",
				Levels: []LevelConfig{{Level: 1, Cost: map[string]int64{"concrete": 10}, BuildSeconds: 10, ProductionPerHour: 5}},
			},
			{
				ID: "barracks", MaxLevel: 1, Requires: map[string]int{"hq": 1},
				Levels: []LevelConfig{{Level: 1, Cost: map[string]int64{"concrete": 20}, BuildSeconds: 10}},
			},
		}},
		Units: UnitsFile{Units: []UnitConfig{
			{
				ID: "militia", Faction: "commonwealth", Attack: 10, Defense: 10,
				SpeedCellsPerHour: 6, CarryCapacity: 50, Upkeep: 1,
				Cost: map[string]int64{"concrete": 100}, TrainSeconds: 30,
				TrainBuilding: "barracks", RequiredLevel: 1,
			},
		}},
		Combat: CombatFile{
			DefenseModifierNoWallsPerMille:   1500,
			DefenseModifierMaxWallsPerMille:  3000,
			RaidSuperiorityThresholdPerMille: 2000,
			RaidLossFactorPerMille:           500,
			ProvisionTiers: []ProvisionTier{
				{MaxDistanceCells: 10, FoodPerUnit: 10},
				{MaxDistanceCells: 0, FoodPerUnit: 50},
			},
		},
		World: WorldFile{
			MapSize:                     101,
			CampCountMin:                5,
			CampCountMax:                10,
			CampArmyMin:                 10,
			CampArmyMax:                 50,
			MarauderAttackIntervalHours: 24,
			SnapshotIntervalSeconds:     300,
			SnapshotPath:                "data/snapshot.json",
			EventLogPath:                "data/events.jsonl",
			JournalPath:                 "data/journal.jsonl",
			StartResources:              map[string]int64{"concrete": 500, "food": 500},
			StorageCapacityFood:         1000,
			StorageCapacityNonFood:      1000,
			WindowHours:                 3,
			WindowsPerPlayer:            2,
			StarterLayout:               "layout_9_9",
			SpawnRingWidth:              3,
			MinSpawnSpacing:             3,
			RadarBases: []RadarBaseConfig{
				{ID: "radar_center", X: 0, Y: 0, DeadZoneRadius: 10, UninhabitableRadius: 3},
			},
			FieldLayouts: []FieldLayoutConfig{
				{ID: "layout_9_9", Weight: 1, Fields: map[string]int{"rubble_crusher": 9, "greenhouse": 9}},
			},
		},
	}
}

func TestLoadShippedConfigs(t *testing.T) {
	cfg, err := Load("../../configs")
	if err != nil {
		t.Fatalf("shipped configs must load: %v", err)
	}
	if len(cfg.Buildings.Buildings) != 17 {
		t.Fatalf("expected 17 buildings, got %d", len(cfg.Buildings.Buildings))
	}
	if len(cfg.Units.Units) != 12 {
		t.Fatalf("expected 12 units (7 commonwealth + 5 marauders), got %d", len(cfg.Units.Units))
	}
	maxCap := int64(0)
	for _, b := range cfg.Buildings.Buildings {
		if b.StorageCategory == "nonfood" {
			maxCap = b.Levels[len(b.Levels)-1].Capacity
		}
	}
	for _, b := range cfg.Buildings.Buildings {
		for _, lvl := range b.Levels {
			for res, amount := range lvl.Cost {
				if cfg.ResourceByID[res].Category == "nonfood" && amount >= maxCap {
					t.Fatalf("building %s level %d cost %s=%d exceeds max warehouse capacity %d", b.ID, lvl.Level, res, amount, maxCap)
				}
			}
		}
	}
}

func TestValidateAcceptsValidConfig(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestValidateDuplicateResourceID(t *testing.T) {
	cfg := validConfig()
	cfg.Resources.Resources = append(cfg.Resources.Resources, ResourceConfig{ID: "concrete", Category: "food"})
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "duplicate resource id") {
		t.Fatalf("want duplicate resource id error, got %v", err)
	}
}

func TestValidateUnknownCostResource(t *testing.T) {
	cfg := validConfig()
	cfg.Buildings.Buildings[0].Levels[0].Cost = map[string]int64{"gold": 10}
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "unknown resource") {
		t.Fatalf("want unknown resource error, got %v", err)
	}
}

func TestValidateBuildingLevelsSequential(t *testing.T) {
	cfg := validConfig()
	cfg.Buildings.Buildings[0].MaxLevel = 3
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "maxLevel") {
		t.Fatalf("want maxLevel mismatch error, got %v", err)
	}
}

func TestValidateBuildingRequiresAndCycle(t *testing.T) {
	cfg := validConfig()
	cfg.Buildings.Buildings[2].Requires = map[string]int{"missing": 1}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "unknown building") {
		t.Fatalf("want unknown building requirement error, got %v", err)
	}

	cfg = validConfig()
	cfg.Buildings.Buildings[0].Requires = map[string]int{"barracks": 1}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "cyclic requirement") {
		t.Fatalf("want cyclic requirement error, got %v", err)
	}
}

func TestValidateStorageAndBonusBuildings(t *testing.T) {
	cfg := validConfig()
	cfg.Buildings.Buildings = append(cfg.Buildings.Buildings, BuildingConfig{
		ID: "warehouse", MaxLevel: 2, StorageCategory: "nonfood",
		Levels: []LevelConfig{
			{Level: 1, Cost: map[string]int64{"concrete": 10}, BuildSeconds: 10, Capacity: 2000},
			{Level: 2, Cost: map[string]int64{"concrete": 20}, BuildSeconds: 20, Capacity: 1500},
		},
	})
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "capacity must not decrease") {
		t.Fatalf("want decreasing capacity error, got %v", err)
	}

	cfg = validConfig()
	cfg.Buildings.Buildings = append(cfg.Buildings.Buildings, BuildingConfig{
		ID: "plant", MaxLevel: 1, BonusResource: "concrete",
		Levels: []LevelConfig{
			{Level: 1, Cost: map[string]int64{"concrete": 10}, BuildSeconds: 10, ProductionBonusPerMille: 0},
		},
	})
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "productionBonusPerMille") {
		t.Fatalf("want bonus error, got %v", err)
	}
}

func TestValidateUnitScoutAndMarauderRules(t *testing.T) {
	cfg := validConfig()
	cfg.Units.Units = append(cfg.Units.Units, UnitConfig{
		ID: "tracker", Faction: "commonwealth", Attack: 0, Defense: 8,
		SpeedCellsPerHour: 16, CarryCapacity: 0, Upkeep: 2,
		Cost: map[string]int64{"concrete": 140}, TrainSeconds: 40,
		TrainBuilding: "barracks", RequiredLevel: 1,
	})
	cfg.Units.Units = append(cfg.Units.Units, UnitConfig{
		ID: "raider", Faction: "marauders", Attack: 10, Defense: 8,
		SpeedCellsPerHour: 7, CarryCapacity: 45, Upkeep: 1,
	})
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid scout and marauder rejected: %v", err)
	}

	cfg.Units.Units[2].TrainBuilding = "barracks"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "marauder unit") {
		t.Fatalf("want marauder trainBuilding error, got %v", err)
	}
}

func TestValidateProvisionTiers(t *testing.T) {
	cfg := validConfig()
	cfg.Combat.ProvisionTiers = []ProvisionTier{
		{MaxDistanceCells: 0, FoodPerUnit: 10},
		{MaxDistanceCells: 10, FoodPerUnit: 25},
	}
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "provisionTiers") {
		t.Fatalf("want provisionTiers error, got %v", err)
	}
}

func TestValidateWindowLimits(t *testing.T) {
	cfg := validConfig()
	cfg.World.WindowsPerPlayer = 9
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "windows") {
		t.Fatalf("want window limit error, got %v", err)
	}
}

func TestValidateFieldBuildingsAndLayouts(t *testing.T) {
	cfg := validConfig()
	cfg.World.FieldLayouts[0].Fields["rubble_crusher"] = 8
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "want 18") {
		t.Fatalf("want field sum error, got %v", err)
	}

	cfg = validConfig()
	cfg.World.FieldLayouts[0].ID = "layout_wrong"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "does not match counts") {
		t.Fatalf("want layout id mismatch error, got %v", err)
	}

	cfg = validConfig()
	cfg.World.StarterLayout = "layout_missing"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "starterLayout") {
		t.Fatalf("want starterLayout error, got %v", err)
	}

	cfg = validConfig()
	cfg.World.RadarBases[0].X = 999
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "outside map") {
		t.Fatalf("want radar outside map error, got %v", err)
	}

	cfg = validConfig()
	cfg.Buildings.Buildings[1].IsField = false
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "exactly one field building") {
		t.Fatalf("want missing field building error, got %v", err)
	}
}
