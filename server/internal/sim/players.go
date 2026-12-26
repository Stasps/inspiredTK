package sim

import (
	"errors"
	"fmt"
	"sort"

	"inspiredtk/server/internal/domain"
)

// Вход игрока без настоящей авторизации: соединение называет id игрока,
// а сервер в debugMode создаёт незнакомого игрока со стартовым поселением.
// Регистрация и авторизация - отдельная задача.

// Боевые окна нового игрока по умолчанию (часы начала, UTC).
const (
	defaultWindow1 = 10
	defaultWindow2 = 19
)

// SettlementRef - поселение игрока в приветствии клиенту.
type SettlementRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	X    int    `json:"x"`
	Y    int    `json:"y"`
}

// PlayerInfo - приветствие сессии: кто играет и какие поселения его.
type PlayerInfo struct {
	PlayerID       string          `json:"playerId"`
	Name           string          `json:"name"`
	Settlements    []SettlementRef `json:"settlements"`
	ServerTimeUnix int64           `json:"serverTimeUnix"`
}

// JoinPlayer сопоставляет подключение с игроком. Известный игрок входит
// всегда; незнакомого в debugMode создаёт со стартовым поселением на
// ближайшей к центру свободной клетке, без debugMode отказывает.
// Parameters:
//   - playerID: id игрока из подключения
//   - now: серверное время
//
// Returns: приветствие для клиента или ошибка.
func (e *Engine) JoinPlayer(playerID string, now int64) (*PlayerInfo, error) {
	if playerID == "" {
		return nil, errors.New("player id must not be empty")
	}
	if _, ok := e.World.Players[playerID]; !ok {
		if !e.Cfg.World.DebugMode {
			return nil, fmt.Errorf("unknown player %q: registration is not implemented", playerID)
		}
		if err := e.SpawnPlayer(playerID, playerID, now); err != nil {
			return nil, err
		}
	}
	return e.PlayerInfo(playerID, now)
}

// intSqrt возвращает целочисленный floor(sqrt(n)) без использования float.
func intSqrt(n int64) int {
	if n <= 0 {
		return 0
	}
	var lo, hi int64 = 1, n
	if hi > 1<<31 {
		hi = 1 << 31
	}
	var ans int64
	for lo <= hi {
		mid := lo + (hi-lo)/2
		if mid*mid <= n {
			ans = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return int(ans)
}

// cellOctant делит карту вокруг (0, 0) на 8 непересекающихся секторов
// в порядке разноса сторон: В -> З -> С -> Ю -> СВ -> ЮЗ -> СЗ -> ЮВ.
func cellOctant(x, y int) int {
	switch {
	case x > 0 && y <= 0 && x >= -y:
		return 0
	case x < 0 && y >= 0 && -x >= y:
		return 1
	case x <= 0 && y < 0 && -y >= -x:
		return 2
	case x >= 0 && y > 0 && y >= x:
		return 3
	case x > 0 && y < 0 && x < -y:
		return 4
	case x < 0 && y > 0 && -x < y:
		return 5
	case x < 0 && y < 0 && -y < -x:
		return 6
	default:
		return 7
	}
}

func (e *Engine) isInsideDeadZone(x, y int) bool {
	for _, rb := range e.Cfg.World.RadarBases {
		dx := int64(x - rb.X)
		dy := int64(y - rb.Y)
		r := int64(rb.DeadZoneRadius)
		if dx*dx+dy*dy <= r*r {
			return true
		}
	}
	return false
}

func (e *Engine) satisfiesMinSpacing(x, y, minSpacing int) bool {
	if minSpacing <= 0 {
		return true
	}
	minDistSq := int64(minSpacing) * int64(minSpacing)
	for _, s := range e.World.Settlements {
		dx := int64(x - s.X)
		dy := int64(y - s.Y)
		if dx*dx+dy*dy < minDistSq {
			return false
		}
	}
	return true
}

// SpawnPlayer размещает нового игрока по спирали от центра (0, 0) с
// чередованием 8 секторов, пропуская занятые клетки, мёртвые зоны вокруг
// Radar Base и клетки с раскладкой, отличной от starterLayout.
func (e *Engine) SpawnPlayer(id, name string, now int64) error {
	ringWidth := e.Cfg.World.SpawnRingWidth
	if ringWidth <= 0 {
		ringWidth = 3
	}
	type bucketKey struct {
		band   int
		octant int
	}
	buckets := make(map[bucketKey][]*domain.Cell)
	maxBand := 0
	for _, c := range e.World.Cells {
		if c.Type != domain.CellSettleable || c.Layout != e.Cfg.World.StarterLayout {
			continue
		}
		if c.SettlementID != "" || c.CampID != "" {
			continue
		}
		if e.isInsideDeadZone(c.X, c.Y) {
			continue
		}
		distSq := int64(c.X)*int64(c.X) + int64(c.Y)*int64(c.Y)
		band := intSqrt(distSq) / ringWidth
		if band > maxBand {
			maxBand = band
		}
		key := bucketKey{band: band, octant: cellOctant(c.X, c.Y)}
		buckets[key] = append(buckets[key], c)
	}
	for k := range buckets {
		list := buckets[k]
		sort.Slice(list, func(i, j int) bool {
			a, b := list[i], list[j]
			da := int64(a.X)*int64(a.X) + int64(a.Y)*int64(a.Y)
			db := int64(b.X)*int64(b.X) + int64(b.Y)*int64(b.Y)
			if da != db {
				return da < db
			}
			if a.Y != b.Y {
				return a.Y < b.Y
			}
			return a.X < b.X
		})
	}

	findSpawnCell := func(minSpacing int) (*domain.Cell, int) {
		startOct := ((e.World.SpawnSector % 8) + 8) % 8
		for band := 0; band <= maxBand; band++ {
			for step := 0; step < 8; step++ {
				oct := (startOct + step) % 8
				for _, c := range buckets[bucketKey{band: band, octant: oct}] {
					if e.satisfiesMinSpacing(c.X, c.Y, minSpacing) {
						return c, oct
					}
				}
			}
		}
		return nil, 0
	}

	cell, usedOct := findSpawnCell(e.Cfg.World.MinSpawnSpacing)
	if cell == nil && e.Cfg.World.MinSpawnSpacing > 0 {
		cell, usedOct = findSpawnCell(0)
	}
	if cell == nil {
		return fmt.Errorf("player %q: no free spawn cell on the map", id)
	}
	e.World.SpawnSector = (usedOct + 1) % 8
	return e.CreatePlayer(id, name, cell.X, cell.Y, defaultWindow1, defaultWindow2, now)
}

// PlayerInfo возвращает приветствие для игрока.
func (e *Engine) PlayerInfo(playerID string, now int64) (*PlayerInfo, error) {
	p, ok := e.World.Players[playerID]
	if !ok {
		return nil, fmt.Errorf("unknown player %q", playerID)
	}
	refs := make([]SettlementRef, 0, len(p.SettlementIDs))
	for _, id := range p.SettlementIDs {
		if v, ok := e.World.Settlements[id]; ok {
			refs = append(refs, SettlementRef{ID: v.ID, Name: e.settlementName(v), X: v.X, Y: v.Y})
		}
	}
	return &PlayerInfo{PlayerID: p.ID, Name: p.Name, Settlements: refs, ServerTimeUnix: now}, nil
}
