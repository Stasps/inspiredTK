// Package config - слой Data: загрузка и валидация файлов конфигов игры.
// Контент игры живёт только здесь, в коде он не хардкодится (см. documentation/architecture.md, «НЕЛЬЗЯ»).
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// FieldsPerSettlement - количество ресурсных полей в каждой заселяемой клетке.
const FieldsPerSettlement = 18

// ResourceConfig - конфиг одного ресурса.
type ResourceConfig struct {
	ID       string `json:"id"`
	Category string `json:"category"` // "food" или "nonfood"
}

// ResourcesFile - файл resources.json.
type ResourcesFile struct {
	Resources []ResourceConfig `json:"resources"`
}

// LevelConfig - конфиг одного уровня здания (cost - в целых единицах ресурсов).
type LevelConfig struct {
	Level                   int              `json:"level"`
	Cost                    map[string]int64 `json:"cost"`
	BuildSeconds            int64            `json:"buildSeconds"`
	ProductionPerHour       int64            `json:"productionPerHour,omitempty"`
	ProductionBonusPerMille int64            `json:"productionBonusPerMille,omitempty"`
	BuildFactorPerMille     int64            `json:"buildFactorPerMille,omitempty"`
	Capacity                int64            `json:"capacity,omitempty"`
}

// BuildingConfig - конфиг одного типа здания.
type BuildingConfig struct {
	ID                 string         `json:"id"`
	MaxLevel           int            `json:"maxLevel"`
	IsField            bool           `json:"isField,omitempty"`
	ProductionResource string         `json:"productionResource,omitempty"`
	StorageCategory    string         `json:"storageCategory,omitempty"`
	BonusResource      string         `json:"bonusResource,omitempty"`
	IsWall             bool           `json:"isWall,omitempty"`
	Requires           map[string]int `json:"requires,omitempty"`
	Levels             []LevelConfig  `json:"levels"`
}

// BuildingsFile - файл buildings.json.
type BuildingsFile struct {
	BalanceNote string           `json:"balanceNote"`
	Buildings   []BuildingConfig `json:"buildings"`
}

// UnitConfig - конфиг одного типа юнита (cost - в целых единицах ресурсов).
type UnitConfig struct {
	ID                string           `json:"id"`
	Faction           string           `json:"faction"`
	Attack            int64            `json:"attack"`
	Defense           int64            `json:"defense"`
	SpeedCellsPerHour int64            `json:"speedCellsPerHour"`
	CarryCapacity     int64            `json:"carryCapacity"`
	Upkeep            int64            `json:"upkeep"`
	Cost              map[string]int64 `json:"cost"`
	TrainSeconds      int64            `json:"trainSeconds"`
	TrainBuilding     string           `json:"trainBuilding,omitempty"`
	RequiredLevel     int              `json:"requiredLevel,omitempty"`
}

// UnitsFile - файл units.json.
type UnitsFile struct {
	BalanceNote string       `json:"balanceNote,omitempty"`
	Units       []UnitConfig `json:"units"`
}

// ProvisionTier - тариф провианта: MaxDistanceCells 0 означает «без верхней границы».
type ProvisionTier struct {
	MaxDistanceCells int64 `json:"maxDistanceCells"`
	FoodPerUnit      int64 `json:"foodPerUnit"`
}

// CombatFile - файл combat.json.
type CombatFile struct {
	BalanceNote                      string          `json:"balanceNote"`
	DefenseModifierNoWallsPerMille   int64           `json:"defenseModifierNoWallsPerMille"`
	DefenseModifierMaxWallsPerMille  int64           `json:"defenseModifierMaxWallsPerMille"`
	RaidSuperiorityThresholdPerMille int64           `json:"raidSuperiorityThresholdPerMille"`
	RaidLossFactorPerMille           int64           `json:"raidLossFactorPerMille"`
	ProvisionTiers                   []ProvisionTier `json:"provisionTiers"`
}

// RadarBaseConfig - конфиг площадки Satellite Station (Radar Base).
type RadarBaseConfig struct {
	ID                  string `json:"id"`
	X                   int    `json:"x"`
	Y                   int    `json:"y"`
	DeadZoneRadius      int    `json:"deadZoneRadius"`
	UninhabitableRadius int    `json:"uninhabitableRadius"`
}

// FieldLayoutConfig - конфиг раскладки 18 ресурсных полей клетки карты.
type FieldLayoutConfig struct {
	ID     string         `json:"id"`
	Weight int64          `json:"weight"`
	Fields map[string]int `json:"fields"`
}

// WorldFile - файл world.json.
type WorldFile struct {
	BalanceNote                 string              `json:"balanceNote"`
	MapSize                     int                 `json:"mapSize"`
	Seed                        int64               `json:"seed"`
	CampCountMin                int                 `json:"campCountMin"`
	CampCountMax                int                 `json:"campCountMax"`
	CampArmyMin                 int                 `json:"campArmyMin"`
	CampArmyMax                 int                 `json:"campArmyMax"`
	MarauderAttackIntervalHours int64               `json:"marauderAttackIntervalHours"`
	SnapshotIntervalSeconds     int64               `json:"snapshotIntervalSeconds"`
	SnapshotPath                string              `json:"snapshotPath"`
	EventLogPath                string              `json:"eventLogPath"`
	JournalPath                 string              `json:"journalPath"`
	DebugMode                   bool                `json:"debugMode"`
	BaseProductionPerHour       int64               `json:"baseProductionPerHour"`
	StartResources              map[string]int64    `json:"startResources"`
	StorageCapacityFood         int64               `json:"storageCapacityFood"`
	StorageCapacityNonFood      int64               `json:"storageCapacityNonFood"`
	CampRewardStock             map[string]int64    `json:"campRewardStock"`
	WindowHours                 int64               `json:"windowHours"`
	WindowsPerPlayer            int                 `json:"windowsPerPlayer"`
	StarterLayout               string              `json:"starterLayout"`
	SpawnRingWidth              int                 `json:"spawnRingWidth"`
	MinSpawnSpacing             int                 `json:"minSpawnSpacing"`
	RadarBases                  []RadarBaseConfig   `json:"radarBases"`
	FieldLayouts                []FieldLayoutConfig `json:"fieldLayouts"`
}

// Config - все конфиги игры с индексами по ID.
type Config struct {
	Resources ResourcesFile
	Buildings BuildingsFile
	Units     UnitsFile
	Combat    CombatFile
	World     WorldFile

	ResourceByID            map[string]ResourceConfig
	BuildingByID            map[string]BuildingConfig
	UnitByID                map[string]UnitConfig
	LayoutByID              map[string]FieldLayoutConfig
	FieldBuildingByResource map[string]string

	// Hash - отпечаток содержимого файлов конфигов (sha256). Пишется в
	// снапшот: журнал команд повторяется только с теми конфигами, с которыми
	// он записан.
	Hash string
}

// ExpandLayout разворачивает раскладку layoutID в срез из 18 id ресурсных полей
// в каноническом порядке Resources.Resources.
func (c *Config) ExpandLayout(layoutID string) []string {
	layout, ok := c.LayoutByID[layoutID]
	if !ok {
		return nil
	}
	out := make([]string, 0, FieldsPerSettlement)
	for _, r := range c.Resources.Resources {
		bID := c.FieldBuildingByResource[r.ID]
		if bID == "" {
			continue
		}
		count := layout.Fields[bID]
		for i := 0; i < count; i++ {
			out = append(out, bID)
		}
	}
	return out
}

// Load читает все конфиги из каталога и валидирует их.
// Parameters:
//   - dir: каталог с файлами resources.json, buildings.json, units.json, combat.json, world.json
//
// Returns: собранный конфиг или ошибка с именем файла.
func Load(dir string) (*Config, error) {
	cfg := &Config{}
	hash := sha256.New()
	files := []struct {
		name string
		dst  any
	}{
		{"resources.json", &cfg.Resources},
		{"buildings.json", &cfg.Buildings},
		{"units.json", &cfg.Units},
		{"combat.json", &cfg.Combat},
		{"world.json", &cfg.World},
	}
	for _, f := range files {
		data, err := decodeFile(filepath.Join(dir, f.name), f.dst)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(hash, "%s %d\n", f.name, len(data))
		hash.Write(data)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cfg.Hash = hex.EncodeToString(hash.Sum(nil))
	return cfg, nil
}

// decodeFile читает и разбирает файл конфига.
// Returns: исходные байты файла (для отпечатка Hash).
func decodeFile(path string, dst any) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	return data, nil
}

// Validate проверяет конфиги: уникальные ID, диапазоны, ссылки между файлами.
// Ошибка всегда содержит имя файла и идентификатор сущности.
func (c *Config) Validate() error {
	if err := c.validateResources(); err != nil {
		return err
	}
	c.buildIndexes()
	if err := c.validateBuildings(); err != nil {
		return err
	}
	if err := c.validateUnits(); err != nil {
		return err
	}
	if err := c.validateCombat(); err != nil {
		return err
	}
	return c.validateWorld()
}

func (c *Config) buildIndexes() {
	c.ResourceByID = make(map[string]ResourceConfig, len(c.Resources.Resources))
	for _, r := range c.Resources.Resources {
		c.ResourceByID[r.ID] = r
	}
	c.BuildingByID = make(map[string]BuildingConfig, len(c.Buildings.Buildings))
	for _, b := range c.Buildings.Buildings {
		c.BuildingByID[b.ID] = b
	}
	c.UnitByID = make(map[string]UnitConfig, len(c.Units.Units))
	for _, u := range c.Units.Units {
		c.UnitByID[u.ID] = u
	}
	c.LayoutByID = make(map[string]FieldLayoutConfig, len(c.World.FieldLayouts))
	for _, l := range c.World.FieldLayouts {
		c.LayoutByID[l.ID] = l
	}
	c.FieldBuildingByResource = make(map[string]string, len(c.Resources.Resources))
	for _, b := range c.Buildings.Buildings {
		if b.IsField && b.ProductionResource != "" {
			c.FieldBuildingByResource[b.ProductionResource] = b.ID
		}
	}
}

func (c *Config) validateResources() error {
	if len(c.Resources.Resources) == 0 {
		return fmt.Errorf("resources.json: empty resources list")
	}
	seen := make(map[string]bool, len(c.Resources.Resources))
	for _, r := range c.Resources.Resources {
		if r.ID == "" {
			return fmt.Errorf("resources.json: resource with empty id")
		}
		if seen[r.ID] {
			return fmt.Errorf("resources.json: duplicate resource id %q", r.ID)
		}
		seen[r.ID] = true
		if r.Category != "food" && r.Category != "nonfood" {
			return fmt.Errorf("resources.json: resource %q: unknown category %q", r.ID, r.Category)
		}
	}
	return nil
}

func (c *Config) validateCost(file, id string, cost map[string]int64) error {
	for resID, amount := range cost {
		if _, ok := c.ResourceByID[resID]; !ok {
			return fmt.Errorf("%s: %s: cost references unknown resource %q", file, id, resID)
		}
		if amount < 0 {
			return fmt.Errorf("%s: %s: negative cost of %q", file, id, resID)
		}
	}
	return nil
}

func (c *Config) validateBuildings() error {
	if len(c.Buildings.Buildings) == 0 {
		return fmt.Errorf("buildings.json: empty buildings list")
	}
	seen := make(map[string]bool, len(c.Buildings.Buildings))
	for _, b := range c.Buildings.Buildings {
		if b.ID == "" {
			return fmt.Errorf("buildings.json: building with empty id")
		}
		if seen[b.ID] {
			return fmt.Errorf("buildings.json: duplicate building id %q", b.ID)
		}
		seen[b.ID] = true
		if b.MaxLevel <= 0 || len(b.Levels) != b.MaxLevel {
			return fmt.Errorf("buildings.json: building %q: maxLevel %d does not match %d levels", b.ID, b.MaxLevel, len(b.Levels))
		}
		if b.ProductionResource != "" {
			if _, ok := c.ResourceByID[b.ProductionResource]; !ok {
				return fmt.Errorf("buildings.json: building %q: unknown production resource %q", b.ID, b.ProductionResource)
			}
		}
		if b.StorageCategory != "" && b.StorageCategory != "food" && b.StorageCategory != "nonfood" {
			return fmt.Errorf("buildings.json: building %q: unknown storageCategory %q", b.ID, b.StorageCategory)
		}
		if b.BonusResource != "" {
			if _, ok := c.ResourceByID[b.BonusResource]; !ok {
				return fmt.Errorf("buildings.json: building %q: unknown bonus resource %q", b.ID, b.BonusResource)
			}
		}
		if b.IsField {
			if b.ProductionResource == "" {
				return fmt.Errorf("buildings.json: field building %q must set productionResource", b.ID)
			}
			if b.StorageCategory != "" || b.BonusResource != "" || b.IsWall {
				return fmt.Errorf("buildings.json: field building %q cannot be storage, bonus or wall", b.ID)
			}
		}
		var prevCap, prevBonus int64
		for i, lvl := range b.Levels {
			if lvl.Level != i+1 {
				return fmt.Errorf("buildings.json: building %q: levels must be sequential, got %d at index %d", b.ID, lvl.Level, i)
			}
			if lvl.BuildSeconds <= 0 {
				return fmt.Errorf("buildings.json: building %q level %d: buildSeconds must be positive", b.ID, lvl.Level)
			}
			if lvl.ProductionPerHour < 0 || lvl.ProductionBonusPerMille < 0 || lvl.BuildFactorPerMille < 0 || lvl.Capacity < 0 {
				return fmt.Errorf("buildings.json: building %q level %d: numeric level fields must not be negative", b.ID, lvl.Level)
			}
			if b.IsField && lvl.ProductionPerHour <= 0 {
				return fmt.Errorf("buildings.json: field building %q level %d: productionPerHour must be positive", b.ID, lvl.Level)
			}
			if b.StorageCategory != "" {
				if lvl.Capacity <= 0 {
					return fmt.Errorf("buildings.json: building %q level %d: storage building requires positive capacity", b.ID, lvl.Level)
				}
				if i > 0 && lvl.Capacity < prevCap {
					return fmt.Errorf("buildings.json: building %q level %d: capacity must not decrease", b.ID, lvl.Level)
				}
				prevCap = lvl.Capacity
			} else if lvl.Capacity != 0 {
				return fmt.Errorf("buildings.json: building %q level %d: capacity set without storageCategory", b.ID, lvl.Level)
			}
			if b.BonusResource != "" {
				if lvl.ProductionBonusPerMille <= 0 {
					return fmt.Errorf("buildings.json: building %q level %d: bonus building requires positive productionBonusPerMille", b.ID, lvl.Level)
				}
				if i > 0 && lvl.ProductionBonusPerMille < prevBonus {
					return fmt.Errorf("buildings.json: building %q level %d: productionBonusPerMille must not decrease", b.ID, lvl.Level)
				}
				prevBonus = lvl.ProductionBonusPerMille
			} else if lvl.ProductionBonusPerMille != 0 {
				return fmt.Errorf("buildings.json: building %q level %d: productionBonusPerMille set without bonusResource", b.ID, lvl.Level)
			}
			if err := c.validateCost("buildings.json", b.ID, lvl.Cost); err != nil {
				return err
			}
		}
	}
	// Проверяем, что для каждого ресурса существует ровно одно ресурсное поле.
	fieldCount := make(map[string]int, len(c.Resources.Resources))
	for _, b := range c.Buildings.Buildings {
		if b.IsField {
			fieldCount[b.ProductionResource]++
			if fieldCount[b.ProductionResource] > 1 {
				return fmt.Errorf("buildings.json: resource %q has multiple field buildings", b.ProductionResource)
			}
		}
	}
	for _, r := range c.Resources.Resources {
		if fieldCount[r.ID] != 1 {
			return fmt.Errorf("buildings.json: resource %q must have exactly one field building", r.ID)
		}
	}
	return c.validateBuildingRequires()
}

func (c *Config) validateBuildingRequires() error {
	ids := make([]string, 0, len(c.BuildingByID))
	for id := range c.BuildingByID {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		b := c.BuildingByID[id]
		reqIDs := make([]string, 0, len(b.Requires))
		for reqID := range b.Requires {
			reqIDs = append(reqIDs, reqID)
		}
		sort.Strings(reqIDs)
		for _, reqID := range reqIDs {
			reqLvl := b.Requires[reqID]
			if reqID == b.ID {
				return fmt.Errorf("buildings.json: building %q: cannot require itself", b.ID)
			}
			target, ok := c.BuildingByID[reqID]
			if !ok {
				return fmt.Errorf("buildings.json: building %q: requires unknown building %q", b.ID, reqID)
			}
			if reqLvl < 1 || reqLvl > target.MaxLevel {
				return fmt.Errorf("buildings.json: building %q: requires %q level %d out of range [1, %d]", b.ID, reqID, reqLvl, target.MaxLevel)
			}
		}
	}

	// Проверка отсутствия циклов в графе требований (0 - не посещено, 1 - в стеке, 2 - проверено).
	color := make(map[string]int, len(ids))
	var visit func(id string) error
	visit = func(id string) error {
		color[id] = 1
		b := c.BuildingByID[id]
		reqIDs := make([]string, 0, len(b.Requires))
		for reqID := range b.Requires {
			reqIDs = append(reqIDs, reqID)
		}
		sort.Strings(reqIDs)
		for _, reqID := range reqIDs {
			switch color[reqID] {
			case 1:
				return fmt.Errorf("buildings.json: cyclic requirement involving %q and %q", id, reqID)
			case 0:
				if err := visit(reqID); err != nil {
					return err
				}
			}
		}
		color[id] = 2
		return nil
	}
	for _, id := range ids {
		if color[id] == 0 {
			if err := visit(id); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Config) validateUnits() error {
	if len(c.Units.Units) == 0 {
		return fmt.Errorf("units.json: empty units list")
	}
	seen := make(map[string]bool, len(c.Units.Units))
	for _, u := range c.Units.Units {
		if u.ID == "" {
			return fmt.Errorf("units.json: unit with empty id")
		}
		if seen[u.ID] {
			return fmt.Errorf("units.json: duplicate unit id %q", u.ID)
		}
		seen[u.ID] = true
		if u.Faction != "commonwealth" && u.Faction != "marauders" {
			return fmt.Errorf("units.json: unit %q: unknown faction %q", u.ID, u.Faction)
		}
		if u.Attack < 0 || u.Defense <= 0 {
			return fmt.Errorf("units.json: unit %q: attack must not be negative and defense must be positive", u.ID)
		}
		if u.SpeedCellsPerHour <= 0 {
			return fmt.Errorf("units.json: unit %q: speedCellsPerHour must be positive", u.ID)
		}
		if u.CarryCapacity < 0 || u.Upkeep < 0 {
			return fmt.Errorf("units.json: unit %q: carryCapacity and upkeep must not be negative", u.ID)
		}
		switch u.Faction {
		case "commonwealth":
			bc, ok := c.BuildingByID[u.TrainBuilding]
			if !ok {
				return fmt.Errorf("units.json: unit %q: unknown trainBuilding %q", u.ID, u.TrainBuilding)
			}
			if u.RequiredLevel < 1 || u.RequiredLevel > bc.MaxLevel {
				return fmt.Errorf("units.json: unit %q: requiredLevel %d out of range [1, %d] for %q", u.ID, u.RequiredLevel, bc.MaxLevel, u.TrainBuilding)
			}
			if u.TrainSeconds <= 0 {
				return fmt.Errorf("units.json: unit %q: trainSeconds must be positive", u.ID)
			}
			if u.Upkeep <= 0 {
				return fmt.Errorf("units.json: unit %q: upkeep must be positive", u.ID)
			}
			if len(u.Cost) == 0 {
				return fmt.Errorf("units.json: unit %q: trainable unit must have cost", u.ID)
			}
		case "marauders":
			if u.TrainBuilding != "" || u.RequiredLevel != 0 || u.TrainSeconds != 0 {
				return fmt.Errorf("units.json: unit %q: marauder unit must not define trainBuilding, requiredLevel or trainSeconds", u.ID)
			}
		}
		if err := c.validateCost("units.json", u.ID, u.Cost); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) validateCombat() error {
	if c.Combat.DefenseModifierNoWallsPerMille <= 0 || c.Combat.DefenseModifierMaxWallsPerMille <= 0 {
		return fmt.Errorf("combat.json: defense modifiers must be positive")
	}
	if c.Combat.DefenseModifierMaxWallsPerMille < c.Combat.DefenseModifierNoWallsPerMille {
		return fmt.Errorf("combat.json: max-walls modifier must not be below no-walls modifier")
	}
	if c.Combat.RaidSuperiorityThresholdPerMille <= 1000 {
		return fmt.Errorf("combat.json: raidSuperiorityThresholdPerMille must be above 1000")
	}
	if c.Combat.RaidLossFactorPerMille <= 0 || c.Combat.RaidLossFactorPerMille > 1000 {
		return fmt.Errorf("combat.json: raidLossFactorPerMille must be in (0, 1000]")
	}
	if len(c.Combat.ProvisionTiers) == 0 {
		return fmt.Errorf("combat.json: empty provisionTiers")
	}
	prev := int64(-1)
	for i, t := range c.Combat.ProvisionTiers {
		if t.FoodPerUnit <= 0 {
			return fmt.Errorf("combat.json: provisionTiers[%d]: foodPerUnit must be positive", i)
		}
		if t.MaxDistanceCells < 0 {
			return fmt.Errorf("combat.json: provisionTiers[%d]: negative maxDistanceCells", i)
		}
		isLast := i == len(c.Combat.ProvisionTiers)-1
		if t.MaxDistanceCells == 0 && !isLast {
			return fmt.Errorf("combat.json: provisionTiers[%d]: unlimited tier (0) must be last", i)
		}
		if isLast && t.MaxDistanceCells != 0 {
			return fmt.Errorf("combat.json: provisionTiers: last tier must be unlimited (maxDistanceCells 0)")
		}
		if t.MaxDistanceCells != 0 && t.MaxDistanceCells <= prev {
			return fmt.Errorf("combat.json: provisionTiers[%d]: tiers must ascend by maxDistanceCells", i)
		}
		prev = t.MaxDistanceCells
	}
	return nil
}

func (c *Config) validateWorld() error {
	w := c.World
	if w.MapSize <= 0 {
		return fmt.Errorf("world.json: mapSize must be positive")
	}
	if w.MapSize%2 == 0 {
		return fmt.Errorf("world.json: mapSize must be odd so the map center is a cell (coords -mapSize/2..mapSize/2)")
	}
	if w.CampCountMin <= 0 || w.CampCountMax < w.CampCountMin {
		return fmt.Errorf("world.json: invalid camp count range %d..%d", w.CampCountMin, w.CampCountMax)
	}
	if w.CampArmyMin <= 0 || w.CampArmyMax < w.CampArmyMin {
		return fmt.Errorf("world.json: invalid camp army range %d..%d", w.CampArmyMin, w.CampArmyMax)
	}
	if w.MarauderAttackIntervalHours <= 0 {
		return fmt.Errorf("world.json: marauderAttackIntervalHours must be positive")
	}
	if w.SnapshotIntervalSeconds <= 0 {
		return fmt.Errorf("world.json: snapshotIntervalSeconds must be positive")
	}
	if w.SnapshotPath == "" || w.EventLogPath == "" || w.JournalPath == "" {
		return fmt.Errorf("world.json: snapshotPath, eventLogPath and journalPath must be set")
	}
	if w.StorageCapacityFood <= 0 || w.StorageCapacityNonFood <= 0 {
		return fmt.Errorf("world.json: storage capacities must be positive")
	}
	if w.BaseProductionPerHour < 0 {
		return fmt.Errorf("world.json: baseProductionPerHour must not be negative")
	}
	if w.WindowHours <= 0 || w.WindowsPerPlayer <= 0 {
		return fmt.Errorf("world.json: windowHours and windowsPerPlayer must be positive")
	}
	if int64(w.WindowsPerPlayer)*w.WindowHours > 24 {
		return fmt.Errorf("world.json: battle windows exceed 24 hours")
	}
	if err := c.validateCost("world.json", "startResources", w.StartResources); err != nil {
		return err
	}
	if err := c.validateCost("world.json", "campRewardStock", w.CampRewardStock); err != nil {
		return err
	}
	half := w.MapSize / 2
	if len(w.RadarBases) == 0 {
		return fmt.Errorf("world.json: radarBases must not be empty")
	}
	seenRadars := make(map[string]bool, len(w.RadarBases))
	for _, rb := range w.RadarBases {
		if rb.ID == "" {
			return fmt.Errorf("world.json: radar base with empty id")
		}
		if seenRadars[rb.ID] {
			return fmt.Errorf("world.json: duplicate radar base id %q", rb.ID)
		}
		seenRadars[rb.ID] = true
		if rb.X < -half || rb.X > half || rb.Y < -half || rb.Y > half {
			return fmt.Errorf("world.json: radar base %q at (%d,%d) is outside map [-%d, %d]", rb.ID, rb.X, rb.Y, half, half)
		}
		if rb.UninhabitableRadius < 0 {
			return fmt.Errorf("world.json: radar base %q: uninhabitableRadius must not be negative", rb.ID)
		}
		if rb.DeadZoneRadius < rb.UninhabitableRadius {
			return fmt.Errorf("world.json: radar base %q: deadZoneRadius %d must be >= uninhabitableRadius %d", rb.ID, rb.DeadZoneRadius, rb.UninhabitableRadius)
		}
	}
	if w.SpawnRingWidth <= 0 {
		return fmt.Errorf("world.json: spawnRingWidth must be positive")
	}
	if w.MinSpawnSpacing < 0 {
		return fmt.Errorf("world.json: minSpawnSpacing must not be negative")
	}
	if len(w.FieldLayouts) == 0 {
		return fmt.Errorf("world.json: fieldLayouts must not be empty")
	}
	seenLayouts := make(map[string]bool, len(w.FieldLayouts))
	for _, l := range w.FieldLayouts {
		if l.ID == "" {
			return fmt.Errorf("world.json: field layout with empty id")
		}
		if seenLayouts[l.ID] {
			return fmt.Errorf("world.json: duplicate field layout id %q", l.ID)
		}
		seenLayouts[l.ID] = true
		if l.Weight <= 0 {
			return fmt.Errorf("world.json: field layout %q: weight must be positive", l.ID)
		}
		sum := 0
		for bID, cnt := range l.Fields {
			bc, ok := c.BuildingByID[bID]
			if !ok {
				return fmt.Errorf("world.json: field layout %q references unknown building %q", l.ID, bID)
			}
			if !bc.IsField {
				return fmt.Errorf("world.json: field layout %q references non-field building %q", l.ID, bID)
			}
			if cnt < 0 {
				return fmt.Errorf("world.json: field layout %q: negative field count for %q", l.ID, bID)
			}
			sum += cnt
		}
		if sum != FieldsPerSettlement {
			return fmt.Errorf("world.json: field layout %q has %d fields, want %d", l.ID, sum, FieldsPerSettlement)
		}
		parts := make([]string, 0, len(c.Resources.Resources)+1)
		parts = append(parts, "layout")
		for _, r := range c.Resources.Resources {
			bID := c.FieldBuildingByResource[r.ID]
			parts = append(parts, strconv.Itoa(l.Fields[bID]))
		}
		wantID := strings.Join(parts, "_")
		if l.ID != wantID {
			return fmt.Errorf("world.json: field layout id %q does not match counts %q", l.ID, wantID)
		}
	}
	if !seenLayouts[w.StarterLayout] {
		return fmt.Errorf("world.json: starterLayout %q not found in fieldLayouts", w.StarterLayout)
	}
	return nil
}
