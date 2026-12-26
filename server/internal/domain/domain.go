// Package domain содержит типы состояния мира Inspired Kingdoms.
// Сериализация - только целые числа (см. documentation/save-structure.md): количества
// ресурсов хранятся в милли-единицах (x1000), время - в unix-секундах.
package domain

// SnapshotVersion - текущая версия формата снапшота (documentation/save-structure.md).
const SnapshotVersion = 3

// Типы клеток карты (documentation/entity-ids.md).
const (
	CellSettleable = "settleable"
	CellRadarBase  = "radar_base"
	CellWasteland  = "wasteland"
)

// Категории складов (documentation/game-design.md, «Склады»).
const (
	CategoryFood    = "food"
	CategoryNonFood = "nonfood"
)

// Cell - клетка карты мира.
type Cell struct {
	X            int    `json:"x"`
	Y            int    `json:"y"`
	Type         string `json:"type"`
	Layout       string `json:"layout,omitempty"`
	RadarID      string `json:"radarId,omitempty"`
	SettlementID string `json:"settlementId,omitempty"`
	CampID       string `json:"campId,omitempty"`
}

// ResourceField - один из 18 слотов ресурсных полей поселения.
type ResourceField struct {
	BuildingKey string `json:"buildingKey"`
	Level       int    `json:"level"`
}

// Player - аккаунт игрока. Windows - часы начала боевых окон (UTC), каждое
// окно длиной windowHours из конфига мира.
type Player struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Windows       [2]int          `json:"windows"`
	SettlementIDs []string        `json:"settlementIds"`
	Reports       []*BattleReport `json:"reports,omitempty"`
}

// ReportRole - роль игрока в отчёте о бое.
type ReportRole string

// Роли участников боя.
const (
	ReportRoleAttacker      ReportRole = "attacker"
	ReportRoleDefender      ReportRole = "defender"
	ReportRoleReinforcement ReportRole = "reinforcement"
)

// BattleReport - отчёт о бое, хранимый у участника (атакующего, защитника
// или владельца союзного подкрепления).
type BattleReport struct {
	ID               string           `json:"id"`
	TimeUnix         int64            `json:"timeUnix"`
	Role             ReportRole       `json:"role"`
	MarchType        MarchType        `json:"marchType"`
	AttackerPlayerID string           `json:"attackerPlayerId,omitempty"`
	AttackerLabel    string           `json:"attackerLabel"`
	AttackerX        int              `json:"attackerX"`
	AttackerY        int              `json:"attackerY"`
	DefenderPlayerID string           `json:"defenderPlayerId,omitempty"`
	DefenderLabel    string           `json:"defenderLabel"`
	DefenderX        int              `json:"defenderX"`
	DefenderY        int              `json:"defenderY"`
	AttackerSent     int              `json:"attackerSent"`
	AttackerLosses   int              `json:"attackerLosses"`
	DefenderTotal    int              `json:"defenderTotal"`
	DefenderLosses   int              `json:"defenderLosses"`
	AttackerWon      bool             `json:"attackerWon"`
	LootMilli        map[string]int64 `json:"lootMilli,omitempty"`
	OwnBefore        int              `json:"ownBefore,omitempty"`
	OwnLosses        int              `json:"ownLosses,omitempty"`
}

// BuildJob - активное строительство (один слот на поселение).
// FieldIndex равен -1 для внутреннего здания или 0..17 для слота ресурсного поля.
type BuildJob struct {
	BuildingKey string `json:"buildingKey"`
	FieldIndex  int    `json:"fieldIndex"`
	TargetLevel int    `json:"targetLevel"`
	StartUnix   int64  `json:"startUnix"`
	FinishUnix  int64  `json:"finishUnix"`
	// EventID - id события планировщика, которое завершит стройку.
	EventID string `json:"eventId,omitempty"`
}

// TrainOrder - позиция в очереди тренировки поселения.
type TrainOrder struct {
	UnitType string `json:"unitType"`
	Count    int    `json:"count"`
}

// Settlement - поселение игрока. ResourcesMilli - остатки ресурсов в милли-единицах.
type Settlement struct {
	ID                  string           `json:"id"`
	PlayerID            string           `json:"playerId"`
	Name                string           `json:"name"`
	X                   int              `json:"x"`
	Y                   int              `json:"y"`
	Layout              string           `json:"layout"`
	Fields              []ResourceField  `json:"fields"`
	Buildings           map[string]int   `json:"buildings"`
	ResourcesMilli      map[string]int64 `json:"resourcesMilli"`
	LastSettledUnix     int64            `json:"lastSettledUnix"`
	BuildJob            *BuildJob        `json:"buildJob,omitempty"`
	TrainQueue          []TrainOrder     `json:"trainQueue,omitempty"`
	TrainNextFinishUnix int64            `json:"trainNextFinishUnix,omitempty"`
	// TrainEventID - id события планировщика об окончании всей очереди
	// тренировки.
	TrainEventID string `json:"trainEventId,omitempty"`
	// Units - свой гарнизон поселения (unitType -> count).
	Units map[string]int `json:"units,omitempty"`
	// Reinforcements - стоящие в поселении чужие отряды
	// (originSettlementID -> unitType -> count).
	Reinforcements  map[string]map[string]int `json:"reinforcements,omitempty"`
	HungryUntilUnix int64                     `json:"hungryUntilUnix,omitempty"`
	HungerCheckUnix int64                     `json:"hungerCheckUnix,omitempty"`
	// HungerEventID - id события планировщика плановой проверки голода.
	HungerEventID string `json:"hungerEventId,omitempty"`
}

// Clone возвращает независимую копию поселения: карты, очередь тренировки и
// стройка копируются. Чтение состояния досчитывает копию, а не живое
// поселение, чтобы чтение не меняло мир (иначе повтор журнала команд дал бы
// другой мир: досчёт ресурсов округляется на каждом отрезке времени).
func (s *Settlement) Clone() *Settlement {
	c := *s
	if s.Fields != nil {
		c.Fields = make([]ResourceField, len(s.Fields))
		copy(c.Fields, s.Fields)
	}
	c.Buildings = make(map[string]int, len(s.Buildings))
	for k, v := range s.Buildings {
		c.Buildings[k] = v
	}
	c.ResourcesMilli = make(map[string]int64, len(s.ResourcesMilli))
	for k, v := range s.ResourcesMilli {
		c.ResourcesMilli[k] = v
	}
	if s.TrainQueue != nil {
		c.TrainQueue = make([]TrainOrder, len(s.TrainQueue))
		copy(c.TrainQueue, s.TrainQueue)
	}
	if s.Units != nil {
		c.Units = make(map[string]int, len(s.Units))
		for k, v := range s.Units {
			c.Units[k] = v
		}
	}
	if s.Reinforcements != nil {
		c.Reinforcements = make(map[string]map[string]int, len(s.Reinforcements))
		for originID, group := range s.Reinforcements {
			if group == nil {
				continue
			}
			dup := make(map[string]int, len(group))
			for uType, n := range group {
				dup[uType] = n
			}
			c.Reinforcements[originID] = dup
		}
	}
	if s.BuildJob != nil {
		job := *s.BuildJob
		c.BuildJob = &job
	}
	return &c
}

// MarchType - тип марша: атака, набег, подкрепление или возврат домой.
type MarchType string

// Типы маршей.
const (
	MarchAttack    MarchType = "attack"
	MarchRaid      MarchType = "raid"
	MarchReinforce MarchType = "reinforce"
	MarchReturn    MarchType = "return"
)

// March - движущийся отряд. У маршей игроков состав лежит в Units; у маршей
// лагерей мародёров (OriginCampID != "") численность пока хранится в Infantry.
type March struct {
	ID                 string           `json:"id"`
	PlayerID           string           `json:"playerId,omitempty"`
	Type               MarchType        `json:"type"`
	Units              map[string]int   `json:"units,omitempty"`
	Infantry           int              `json:"infantry,omitempty"`
	FromX              int              `json:"fromX"`
	FromY              int              `json:"fromY"`
	ToX                int              `json:"toX"`
	ToY                int              `json:"toY"`
	OriginSettlementID string           `json:"originSettlementId,omitempty"`
	OriginCampID       string           `json:"originCampId,omitempty"`
	TargetSettlementID string           `json:"targetSettlementId,omitempty"`
	TargetCampID       string           `json:"targetCampId,omitempty"`
	DepartUnix         int64            `json:"departUnix"`
	ArriveUnix         int64            `json:"arriveUnix"`
	ProvisionMilli     int64            `json:"provisionMilli"`
	LootMilli          map[string]int64 `json:"lootMilli,omitempty"`
	// EventID - id события планировщика о прибытии марша.
	EventID string `json:"eventId,omitempty"`
}

// TotalUnits возвращает суммарную численность юнитов в марше.
func (m *March) TotalUnits() int {
	total := m.Infantry
	for _, n := range m.Units {
		if n > 0 {
			total += n
		}
	}
	return total
}

// Camp - статичный лагерь мародёров (PvE).
type Camp struct {
	ID                  string           `json:"id"`
	X                   int              `json:"x"`
	Y                   int              `json:"y"`
	Infantry            int              `json:"infantry"`
	StockMilli          map[string]int64 `json:"stockMilli"`
	NextAttackUnix      int64            `json:"nextAttackUnix"`
	ScheduledDepartUnix int64            `json:"scheduledDepartUnix"`
	TargetSettlementID  string           `json:"targetSettlementId,omitempty"`
	// EventID - id ожидающего события планировщика; пусто, если лагерь
	// простаивает (нет войск и нет запланированной атаки).
	EventID string `json:"eventId,omitempty"`
}

// EventKind - вид события планировщика.
type EventKind string

// Виды событий планировщика.
const (
	EventBuildFinish EventKind = "build_finish" // завершение стройки в поселении
	EventMarchArrive EventKind = "march_arrive" // прибытие марша
	EventCampAct     EventKind = "camp_act"     // лагерь планирует или отправляет атаку
	EventHireFinish  EventKind = "hire_finish"  // окончание очереди тренировки
	EventHungerCheck EventKind = "hunger_check" // плановая часовая проверка голода
)

// ScheduledEvent - запись планировщика: «жёсткий» дедлайн сущности
// (documentation/save-structure.md, «scheduled event»). Порядок срабатывания -
// по (FireUnix, Seq), поэтому он одинаков после любого перезапуска.
type ScheduledEvent struct {
	ID         string    `json:"id"`
	Seq        int64     `json:"seq"`
	Kind       EventKind `json:"kind"`
	EntityType string    `json:"entityType"`
	EntityID   string    `json:"entityId"`
	FireUnix   int64     `json:"fireUnix"`
}

// World - полное состояние симуляции.
type World struct {
	Seed       int64 `json:"seed"`
	RngCounter int64 `json:"rngCounter"`
	IDCounter  int64 `json:"idCounter"`
	// EventSeq - счётчик событий планировщика; Events - его min-heap
	// по (FireUnix, Seq). Куча лежит в состоянии и попадает в снапшот.
	EventSeq    int64                  `json:"eventSeq"`
	Events      []*ScheduledEvent      `json:"events"`
	CreatedUnix int64                  `json:"createdUnix"`
	MapSize     int                    `json:"mapSize"`
	SpawnSector int                    `json:"spawnSector"`
	Cells       []*Cell                `json:"cells"`
	Players     map[string]*Player     `json:"players"`
	Settlements map[string]*Settlement `json:"settlements"`
	Camps       map[string]*Camp       `json:"camps"`
	Marches     map[string]*March      `json:"marches"`
}

// MapHalf - полуразмер карты: логические координаты клеток идут
// от -MapHalf до +MapHalf по обеим осям, центр карты - (0,0).
func (w *World) MapHalf() int {
	return w.MapSize / 2
}

// CellAt возвращает клетку по логическим координатам или nil вне карты.
func (w *World) CellAt(x, y int) *Cell {
	half := w.MapHalf()
	if x < -half || y < -half || x > half || y > half {
		return nil
	}
	return w.Cells[(y+half)*w.MapSize+(x+half)]
}

// NextRandom возвращает детерминированное псевдослучайное число [0, n).
// Генератор - splitmix64 от (Seed, RngCounter): состояние целиком в World,
// поэтому последовательность воспроизводится после загрузки снапшота.
func (w *World) NextRandom(n int64) int64 {
	if n <= 0 {
		return 0
	}
	w.RngCounter++
	z := uint64(w.Seed) + uint64(w.RngCounter)*0x9E3779B97F4A7C15
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	z = z ^ (z >> 31)
	return int64(z % uint64(n))
}
