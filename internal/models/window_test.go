package models

import (
	"testing"
	"time"
)

// П-1 (PL-06): окно порции — меньшее из «безопасно» и «вкусно», детская — день готовки и следующий.
func TestEatBy(t *testing.T) {
	n := func(v int) *int { return &v }
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	cook := time.Date(2026, 12, 14, 19, 30, 0, 0, berlin) // пн, вечер
	cases := []struct {
		name          string
		fridge, keeps *int
		kid           bool
		want          string
	}{
		{"суп: 3 и 3", n(3), n(3), false, "2026-12-17"},
		{"мясо: холодильник 4, вкус 3", n(4), n(3), false, "2026-12-17"},
		{"рис: вкус 0 — только день готовки", n(3), n(0), false, "2026-12-14"},
		{"без вкуса — 0", n(3), nil, false, "2026-12-14"},
		{"на завтра", n(3), n(1), false, "2026-12-15"},
		{"без срока холодильника — 1 день", nil, n(3), false, "2026-12-15"},
		{"срок 0 — как неизвестно", n(0), n(3), false, "2026-12-15"},
		{"холодильник короче вкуса", n(2), n(3), false, "2026-12-16"},
		{"детская — день готовки и следующий", n(3), n(3), true, "2026-12-15"},
		{"детская даже у «к столу»", n(3), n(0), true, "2026-12-15"},
		{"детская без сроков", nil, nil, true, "2026-12-15"},
	}
	for _, c := range cases {
		got := EatBy(Recipe{FridgeDays: c.fridge, KeepsDays: c.keeps}, cook, c.kid)
		if got.Format(time.DateOnly) != c.want || got.Location() != berlin || got.Hour() != 0 {
			t.Errorf("%s: %s, хотели %s", c.name, got, c.want)
		}
	}
	// Переход на летнее время (29.03.2026 в Берлине): день остаётся календарным.
	spring := EatBy(Recipe{FridgeDays: n(3), KeepsDays: n(3)}, time.Date(2026, 3, 28, 12, 0, 0, 0, berlin), false)
	if spring.Format(time.DateOnly) != "2026-03-31" || spring.Hour() != 0 {
		t.Errorf("летнее время: %s", spring)
	}
	if PortionWindow(n(5), n(3), false) != 3 || PortionWindow(nil, nil, false) != 0 || PortionWindow(nil, nil, true) != 1 {
		t.Error("PortionWindow")
	}
}
