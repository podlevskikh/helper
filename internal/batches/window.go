package batches

import (
	"time"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
)

// Окно порции (П-1, CR-03 PRD «еда без лишнего»): в домах пачки (features.PrepLink) часть готовки лежит в холодильнике
// до models.EatBy рецепта, дальше — морозилка, и только у блюда, которое морозится и держит вкус (П-3). Без пачки —
// прежнее правило: холодильник на завтра (models.PlaceFor).

// link — дому включена пачка «еда без лишнего».
func link(org uint) bool { return features.PrepLink(org) }

// placeFor — где часть рецепта rec, приготовленная в день cook, ждёт еды дня eat.
func placeFor(org uint, rec models.Recipe, cook, eat time.Time, kid bool) string {
	if link(org) {
		return models.PlaceIn(rec, cook, eat, kid)
	}
	return models.PlaceFor(cook, eat)
}

// keepsDays — «сколько дней вкусно» рецепта (nil — 0, «к столу»).
func keepsDays(rec models.Recipe) int {
	if rec.KeepsDays == nil {
		return 0
	}
	return *rec.KeepsDays
}

// partOK — взрослую часть можно положить в place: в домах пачки морозилка — только у блюда, которое морозится и не
// «к столу» (П-3: keeps_days = 0 не бывает в «на два раза» и «впрок»). Детская — по kidDayOK.
func partOK(org uint, rec models.Recipe, place string, kid bool) bool {
	if kid || place != models.PlaceFreezer || !link(org) {
		return true
	}
	return rec.FreezerOK && keepsDays(rec) >= 1
}

// adultEatBy — до какого дня взрослым можно порцию рецепта rec из готовки дня cook (П-1).
func adultEatBy(rec models.Recipe, cook time.Time) time.Time {
	return models.EatBy(rec, cook, false)
}
