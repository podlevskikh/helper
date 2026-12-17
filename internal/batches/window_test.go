package batches

import (
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
)

// CR-03 (PL-B01, B02): место части по окну П-1 и запрет морозилки у «к столу» — только в доме пачки.
func TestPlaceForAndPartOK(t *testing.T) {
	n := func(v int) *int { return &v }
	soup := models.Recipe{FridgeDays: n(3), KeepsDays: n(3), FreezerOK: true}
	rice := models.Recipe{FridgeDays: n(3), KeepsDays: n(0), FreezerOK: true}
	plain := models.Recipe{FridgeDays: n(3), KeepsDays: n(3)}
	mon := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	wed := mon.AddDate(0, 0, 2)
	defer features.SetPrepLinkHomes(7)()
	if placeFor(8, soup, mon, wed, false) != models.PlaceFreezer || placeFor(7, soup, mon, wed, false) != models.PlaceFridge {
		t.Error("суп в ср: без пачки морозилка, с пачкой холодильник")
	}
	if !partOK(8, rice, models.PlaceFreezer, false) || partOK(7, rice, models.PlaceFreezer, false) {
		t.Error("рис в морозилку: без пачки можно, с пачкой нельзя")
	}
	if partOK(7, plain, models.PlaceFreezer, false) || !partOK(7, soup, models.PlaceFreezer, false) || !partOK(7, rice, models.PlaceFreezer, true) {
		t.Error("морозилка: только морозится и держит вкус; детская — по kidDayOK")
	}
	if !kidDayOK(mon, mon.AddDate(0, 0, 1), false) || kidDayOK(mon, wed, false) || !kidDayOK(mon, wed, true) {
		t.Error("kidDayOK: завтра можно, дальше — только морозилка")
	}
}
