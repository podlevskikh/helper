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
