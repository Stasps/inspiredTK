package sim

import "testing"

// Область карты содержит только непустые клетки внутри границ.
func TestGetMapArea(t *testing.T) {
	e := newTestEngine(t, testT0)
	v := newPlayerSettlement(t, e, "p1", 10, 10, testT0)
	newPlayerSettlement(t, e, "p2", -40, -40, testT0)

	area, err := e.GetMapArea(-5, -5, 25, 25)
	if err != nil {
		t.Fatalf("area: %v", err)
	}
	found := false
	for _, c := range area.Cells {
		if c.X < -5 || c.X > 25 || c.Y < -5 || c.Y > 25 || c.Type == "" {
			t.Fatalf("cell %+v is empty or outside the area", c)
		}
		if c.ID == v.ID {
			found = c.Owner == "p1" && c.Name == "Settlement of Player p1"
		}
	}
	if !found {
		t.Fatalf("own settlement %s not in area", v.ID)
	}
}

// Слишком большая, перевёрнутая и выходящая за карту область отклоняется.
func TestGetMapAreaRejects(t *testing.T) {
	e := newTestEngine(t, testT0)
	for name, a := range map[string][4]int{
		"too wide":  {0, 0, MaxMapAreaSide, 0},
		"too tall":  {0, 0, 0, MaxMapAreaSide},
		"reversed":  {5, 0, 4, 0},
		"outside":   {40, 40, 51, 50},
		"far below": {-1 << 62, 0, 1 << 62, 0},
	} {
		if _, err := e.GetMapArea(a[0], a[1], a[2], a[3]); err == nil {
			t.Errorf("%s: area %v accepted", name, a)
		}
	}
	if _, err := e.GetMapArea(20, 20, 20+MaxMapAreaSide-1, 50); err != nil {
		t.Errorf("max size area rejected: %v", err)
	}
}
