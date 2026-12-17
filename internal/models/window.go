package models

import "time"

// Окно «пока вкусно» (П-1, PRD «еда без лишнего»): до какого дня порцию готовки можно поставить в еду. Одна функция
// для всего бэкенда: план недели, «Запас», замены, ночная проверка.

// PortionWindow — сколько дней после дня готовки (день готовки — 0) порцию можно поставить в еду, включительно.
// fridgeDays — «безопасно» (recipes.fridge_days; nil или 0 — 1 день), keepsDays — «вкусно» (recipes.keeps_days;
// nil — 0). Взрослая порция — меньшее из двух: keeps 0 — только день готовки. Детская — день готовки и следующий,
// всегда; потом план предлагает её взрослым или «Выбросить».
func PortionWindow(fridgeDays, keepsDays *int, kid bool) int {
	if kid {
		return 1
	}
	safe := 1
	if fridgeDays != nil && *fridgeDays > 0 {
		safe = *fridgeDays
	}
	tasty := 0
	if keepsDays != nil && *keepsDays > 0 {
		tasty = *keepsDays
	}
	return min(safe, tasty)
}

// EatBy — последний календарный день (включительно), когда порцию готовки рецепта r можно поставить в еду.
// cookDate — день готовки в часовом поясе дома (Organization.Timezone); время дня отбрасывается, ответ — полночь
// того же пояса (переход на летнее время не сдвигает день).
func EatBy(r Recipe, cookDate time.Time, kid bool) time.Time {
	y, m, d := cookDate.Date()
	return time.Date(y, m, d+PortionWindow(r.FridgeDays, r.KeepsDays, kid), 0, 0, 0, 0, cookDate.Location())
}

// sameOrBefore — календарный день a не позже дня b (часы и пояс не важны: сравниваем числа дат).
func sameOrBefore(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return time.Date(ay, am, ad, 0, 0, 0, 0, time.UTC).Compare(time.Date(by, bm, bd, 0, 0, 0, 0, time.UTC)) <= 0
}

// PlaceIn — где часть рецепта r ждёт своей еды по окну П-1 (дом с пачкой «еда без лишнего»): в день готовки —
// «сразу», в окне порции — холодильник, дальше — морозилка. cook, eat — календарные дни дома. Без пачки — PlaceFor.
func PlaceIn(r Recipe, cook, eat time.Time, kid bool) string {
	if sameOrBefore(eat, cook) {
		return PlaceNow
	}
	if sameOrBefore(eat, EatBy(r, cook, kid)) {
		return PlaceFridge
	}
	return PlaceFreezer
}

// PackLimitIn — PackLimit по окну П-1, если window (дом с пачкой): холодильник — до EatBy (детская порция — до
// завтра), морозилка — как раньше. Без пачки — PackLimit.
func PackLimitIn(window bool, place string, made time.Time, r Recipe, beforeSalt bool) time.Time {
	if window && place == PlaceFridge {
		return EatBy(r, made, beforeSalt)
	}
	return PackLimit(place, made, r, beforeSalt)
}

// CheckBestBeforeIn — CheckBestBefore с пределом PackLimitIn.
func CheckBestBeforeIn(window bool, place string, made, bestBefore time.Time, r Recipe, beforeSalt bool) error {
	if !window {
		return CheckBestBefore(place, made, bestBefore, r, beforeSalt)
	}
	switch {
	case bestBefore.Before(made):
		return ErrExpired
	case sameOrBefore(bestBefore, PackLimitIn(true, place, made, r, beforeSalt)):
		return nil
	case place == PlaceFridge:
		return ErrFridgeTooLong
	default:
		return ErrFreezerTooLong
	}
}

// KidOfferHour — к этому часу второго дня (день готовки + 1) детскую порцию в холодильнике не съели: админ получает
// предложение «во взрослую еду» или «Выбросить» (П-1, CR-03).
const KidOfferHour = 18

// KidOfferAt — когда детской порции, приготовленной в день cook, пора предложить взрослую еду: 18:00 следующего дня
// в поясе дома loc.
func KidOfferAt(cook time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	y, m, d := cook.Date()
	return time.Date(y, m, d+1, KidOfferHour, 0, 0, 0, loc)
}
