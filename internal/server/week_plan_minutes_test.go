package server

import (
	"encoding/json"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Готовка на несколько едой, уже заведённая в дни, при пересчёте плана приходит из базы (db:…) — с минутами рецепта и
// с тем, кто готовит. Раньше было 0 минут и «ни за кем» (24.12.2026: 503 минуты в неделе вместо 688).
func TestWeekPlanKeepsMinutesOfDayCooks(t *testing.T) {
	s, stew, soup, fish := prepFilledHome(t, "wp-minutes")
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{stew, soup, fish}).Update("active_min", 25)
	s.prepRoutine(1)
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "fresh_dinners": 1})
	s.approve(s.build("2026-11-23", 0))
	s.swap(s.dinnerID("2026-11-24"), soup, fish)
	s.quietAfter("правка")

	var rows []models.WeekPlanCook
	s.db.Where("week_plan_id = ?", s.approvedRow().ID).Find(&rows)
	fromDays, minutes := 0, 0
	for _, c := range rows {
		if c.Fixed {
			fromDays++
		}
		minutes += c.ActiveMin
		if c.ActiveMin != 25 || c.PersonID == 0 {
			t.Errorf("готовка %d %s (из дней: %v): %d мин, человек %d", c.RecipeID, c.Date.Format("02.01"), c.Fixed, c.ActiveMin, c.PersonID)
		}
	}
	if fromDays == 0 {
		t.Fatal("в плане нет готовок из дней: проверять нечего")
	}
	var plan []weekplan.DayMinutes
	raw, _ := json.Marshal(s.weekPlans(s.o, "2026-11-23")["approved"].(map[string]any)["minutes"])
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	sum := 0
	for _, m := range plan {
		sum += m.CookMin + m.PrepMin
	}
	if sum != minutes || sum == 0 {
		t.Errorf("минуты плана %d, готовок %d", sum, minutes)
	}
}
