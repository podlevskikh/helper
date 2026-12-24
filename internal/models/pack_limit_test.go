package models

import (
	"testing"
	"time"
)

// Конец месяца: 29.12 и 2 месяца — 28.02, а не 01.03 (проверка экранов 25.12).
func TestPackLimitMonthEnd(t *testing.T) {
	two := 2
	for made, want := range map[string]string{"2026-12-29": "2027-02-28", "2026-12-28": "2027-02-28", "2026-12-15": "2027-02-15", "2027-12-31": "2028-02-29"} {
		d, _ := time.Parse(time.DateOnly, made)
		if got := PackLimit(PlaceFreezer, d, Recipe{FreezerMonths: &two}, false).Format(time.DateOnly); got != want {
			t.Errorf("%s: %s, ждали %s", made, got, want)
		}
	}
}
