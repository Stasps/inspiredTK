package sim

import (
	"fmt"

	"inspiredtk/server/internal/config"
	"inspiredtk/server/internal/domain"
	"inspiredtk/server/internal/util"
)

// NewWorld генерирует новый мир по конфигу: карта mapSize x mapSize
// и лагеря мародёров - детерминированно по seed из конфига.
// Parameters:
//   - cfg: валидированные конфиги
//   - now: серверное время создания мира
func NewWorld(cfg *config.Config, now int64) *domain.World {
	size := cfg.World.MapSize
	half := size / 2
	w := &domain.World{
		Seed:        cfg.World.Seed,
		CreatedUnix: now,
		MapSize:     size,
		Cells:       make([]*domain.Cell, 0, size*size),
		Players:     map[string]*domain.Player{},
		Settlements: map[string]*domain.Settlement{},
		Camps:       map[string]*domain.Camp{},
		Marches:     map[string]*domain.March{},
		Events:      []*domain.ScheduledEvent{},
	}
	for y := -half; y <= half; y++ {
		for x := -half; x <= half; x++ {
			w.Cells = append(w.Cells, &domain.Cell{X: x, Y: y})
		}
	}
	placeRadarBases(cfg, w)
	assignFieldLayouts(cfg, w)
	spawnCamps(cfg, w, now)
	return w
}

// placeRadarBases отмечает 5 площадок Satellite Station (Radar Base) и
// незаселяемые квадраты wasteland вокруг каждой из них.
func placeRadarBases(cfg *config.Config, w *domain.World) {
	for _, rb := range cfg.World.RadarBases {
		center := w.CellAt(rb.X, rb.Y)
		if center != nil {
			center.Type = domain.CellRadarBase
			center.RadarID = rb.ID
			center.Layout = ""
		}
		r := rb.UninhabitableRadius
		for dy := -r; dy <= r; dy++ {
			for dx := -r; dx <= r; dx++ {
				if dx == 0 && dy == 0 {
					continue
				}
				c := w.CellAt(rb.X+dx, rb.Y+dy)
				if c == nil || c.Type == domain.CellRadarBase {
					continue
				}
				c.Type = domain.CellWasteland
				c.Layout = ""
			}
		}
	}
}

// assignFieldLayouts помечает все остальные клетки как settleable и назначает
// им раскладку 18 ресурсных полей по весам из world.json.
func assignFieldLayouts(cfg *config.Config, w *domain.World) {
	var totalWeight int64
	for _, l := range cfg.World.FieldLayouts {
		totalWeight += l.Weight
	}
	pickLayout := func() string {
		roll := w.NextRandom(totalWeight)
		var acc int64
		for _, l := range cfg.World.FieldLayouts {
			acc += l.Weight
			if roll < acc {
				return l.ID
			}
		}
		return cfg.World.FieldLayouts[len(cfg.World.FieldLayouts)-1].ID
	}
	for _, c := range w.Cells {
		if c.Type != "" {
			continue
		}
		c.Type = domain.CellSettleable
		c.Layout = pickLayout()
	}
}

func spawnCamps(cfg *config.Config, w *domain.World, now int64) {
	count := cfg.World.CampCountMin +
		int(w.NextRandom(int64(cfg.World.CampCountMax-cfg.World.CampCountMin+1)))
	interval := cfg.World.MarauderAttackIntervalHours * 3600
	for i := 0; i < count; i++ {
		cell := findFreeCell(w)
		if cell == nil {
			return
		}
		army := cfg.World.CampArmyMin +
			int(w.NextRandom(int64(cfg.World.CampArmyMax-cfg.World.CampArmyMin+1)))
		stock := make(map[string]int64, len(cfg.World.CampRewardStock))
		for resID, amount := range cfg.World.CampRewardStock {
			stock[resID] = util.UnitsToMilli(amount)
		}
		campID := fmt.Sprintf("c%d", i+1)
		w.Camps[campID] = &domain.Camp{
			ID:             campID,
			X:              cell.X,
			Y:              cell.Y,
			Infantry:       army,
			StockMilli:     stock,
			NextAttackUnix: now + interval,
		}
		cell.CampID = campID
	}
}

func findFreeCell(w *domain.World) *domain.Cell {
	half := w.MapHalf()
	for attempts := 0; attempts < 1000; attempts++ {
		x := int(w.NextRandom(int64(w.MapSize))) - half
		y := int(w.NextRandom(int64(w.MapSize))) - half
		cell := w.CellAt(x, y)
		if cell != nil && cell.Type == domain.CellSettleable && cell.CampID == "" && cell.SettlementID == "" {
			return cell
		}
	}
	return nil
}
