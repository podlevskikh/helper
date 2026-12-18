package models

import (
	"testing"
	"time"
)

// SVC-03, подмена часов: сроки порций («съесть до», предложение детской порции, «Достать» + 24 ч) по часам дома в 23:59
// и 00:01, в ночи перехода на летнее (вс 28.03.2027) и зимнее время (вс 31.10.2027), на границе вс → пн.
func TestClockDeadlinesAcrossMidnightAndDST(t *testing.T) {
	nic, err := time.LoadLocation("Europe/Nicosia")
	if err != nil {
		t.Skip(err)
	}
	n := func(v int) *int { return &v }
	soup := Recipe{FridgeDays: n(3), KeepsDays: n(3)}
	at := func(y int, m time.Month, d, h, min int) time.Time { return time.Date(y, m, d, h, min, 0, 0, nic) }

	for _, c := range []struct {
		name string
		cook time.Time
		kid  bool
		want string
	}{
		{"сб 23:59 перед летним временем", at(2027, 3, 27, 23, 59), false, "2027-03-30"},
		{"вс 00:01 — уже вс", at(2027, 3, 28, 0, 1), false, "2027-03-31"},
		{"вс 04:01 летнего", at(2027, 3, 28, 4, 1), false, "2027-03-31"},
		{"вс 23:59 зимнего, через границу недели", at(2027, 10, 31, 23, 59), false, "2027-11-03"},
		{"пн 00:01", at(2027, 11, 1, 0, 1), false, "2027-11-04"},
		{"детская вс 23:59 — до пн", at(2027, 10, 31, 23, 59), true, "2027-11-01"},
	} {
		got := EatBy(soup, c.cook, c.kid)
		if got.Format(time.DateOnly) != c.want || got.Hour() != 0 || got.Location() != nic {
			t.Errorf("EatBy %s: %s, ждали %s 00:00", c.name, got, c.want)
		}
	}
	if got := KidOfferAt(at(2027, 3, 27, 19, 0), nic); got.Format("2006-01-02 15:04 -0700") != "2027-03-28 18:00 +0300" {
		t.Errorf("KidOfferAt через летнее время: %s", got)
	}
	if got := KidOfferAt(at(2027, 10, 31, 23, 59), nic); got.Format("2006-01-02 15:04 -0700") != "2027-11-01 18:00 +0200" {
		t.Errorf("KidOfferAt вс → пн: %s", got)
	}

	// «Съесть до» вс 28.03 включительно: в 23:59 вс ещё можно, в 00:01 пн — просрочено (по часам дома, не UTC).
	bb := time.Date(2027, 3, 28, 0, 0, 0, 0, time.UTC)
	pack := Batch{BestBefore: &bb}
	utc := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	if PackExpired(pack, utc("2027-03-28T20:59:00Z"), nic) {
		t.Error("вс 23:59 EEST: «съесть до вс» уже просрочено")
	}
	if !PackExpired(pack, utc("2027-03-28T21:01:00Z"), nic) {
		t.Error("пн 00:01 EEST: «съесть до вс» ещё не просрочено")
	}
	// «Достать» сб 30.10 12:00 (EEST) + 24 ч — по прошедшему времени: вс 11:30 (EET) — это 24,5 ч, уже нельзя.
	thawed := at(2027, 10, 30, 12, 0)
	if !PackExpired(Batch{ThawedAt: &thawed}, at(2027, 10, 31, 11, 30), nic) {
		t.Error("24,5 ч после «Достать» через зимнее время — не просрочено")
	}
	if PackExpired(Batch{ThawedAt: &thawed}, at(2027, 10, 31, 10, 59), nic) {
		t.Error("23 ч 59 мин после «Достать» — просрочено")
	}
}
