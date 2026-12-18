package server

import (
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// CR-17: время готовки впрок необязательно; у готовки «в течение дня» длительность не показываем, значит и «Не успеть»
// (over) не ставим — сравнивать минуты не с чем. С временем «Не успеть» остаётся.
func TestPrepUntimedNeverOver(t *testing.T) {
	s := newTwice(t, "prepnoover")
	s.prepLink()
	stew := s.recipe("Рагу", "Говядина — 200 г")
	s.db.Model(&models.Recipe{}).Where("id = ?", stew).Updates(map[string]any{"freezer_months": 2, "active_min": 120})
	for _, c := range []struct {
		date, time string
		over       bool
	}{{"2026-11-20", "", false}, {"2026-11-21", "10:00", true}} {
		r := s.api(s.o, "POST", "/custom-tasks", map[string]any{"date": c.date, "time": c.time, "task_type": "prep"})
		if r["_code"] != 201 {
			t.Fatalf("готовка впрок %q: %v", c.time, r)
		}
		id := uint(r["id"].(float64))
		if r := s.addCook(s.o, id, map[string]any{"recipe_id": stew, "packs": 2, "pack_servings": 1, "place": "freezer"}); r["_code"] != 200 {
			t.Fatalf("рагу: %v", r)
		}
		if v := s.prepView(s.o, id); v["minutes"] != 120.0 || v["over"] != c.over {
			t.Errorf("время %q: minutes %v over %v, ждали over %v", c.time, v["minutes"], v["over"], c.over)
		}
	}
}
