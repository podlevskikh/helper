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

// CR-03 (PL-B01): место части и срок пакета по окну П-1, детская порция — предложение в 18:00 второго дня.
func TestPlaceInWindow(t *testing.T) {
	n := func(v int) *int { return &v }
	day := func(s string) time.Time { d, _ := time.Parse(time.DateOnly, s); return d }
	soup := Recipe{FridgeDays: n(3), KeepsDays: n(3)}
	rice := Recipe{FridgeDays: n(3), KeepsDays: n(0)}
	mon := day("2026-12-14")
	cases := []struct {
		name string
		r    Recipe
		eat  string
		kid  bool
		want string
	}{
		{"тот же день", soup, "2026-12-14", false, PlaceNow},
		{"суп в чт — холодильник", soup, "2026-12-17", false, PlaceFridge},
		{"суп в пт — морозилка", soup, "2026-12-18", false, PlaceFreezer},
		{"рис назавтра — морозилка (окна нет)", rice, "2026-12-15", false, PlaceFreezer},
		{"детская назавтра — холодильник", soup, "2026-12-15", true, PlaceFridge},
		{"детская послезавтра — морозилка", soup, "2026-12-16", true, PlaceFreezer},
	}
	for _, c := range cases {
		if got := PlaceIn(c.r, mon, day(c.eat), c.kid); got != c.want {
			t.Errorf("%s: %s, хотели %s", c.name, got, c.want)
		}
	}
	if got := PackLimitIn(true, PlaceFridge, mon, soup, false); got.Format(time.DateOnly) != "2026-12-17" {
		t.Errorf("холодильник по окну: %s", got)
	}
	if got := PackLimitIn(false, PlaceFridge, mon, soup, false); got.Format(time.DateOnly) != "2026-12-15" {
		t.Errorf("без пачки — до завтра: %s", got)
	}
	if got := PackLimitIn(true, PlaceFridge, mon, soup, true); got.Format(time.DateOnly) != "2026-12-15" {
		t.Errorf("детская — до завтра: %s", got)
	}
	if CheckBestBeforeIn(true, PlaceFridge, mon, day("2026-12-17"), soup, false) != nil ||
		CheckBestBeforeIn(true, PlaceFridge, mon, day("2026-12-18"), soup, false) != ErrFridgeTooLong ||
		CheckBestBeforeIn(false, PlaceFridge, mon, day("2026-12-17"), soup, false) != ErrFridgeTooLong {
		t.Error("CheckBestBeforeIn")
	}
	nic, err := time.LoadLocation("Asia/Nicosia")
	if err != nil {
		t.Skip(err)
	}
	if got := KidOfferAt(mon, nic); got.Format("2006-01-02 15:04") != "2026-12-15 18:00" || got.Location() != nic {
		t.Errorf("KidOfferAt: %s", got)
	}
}
