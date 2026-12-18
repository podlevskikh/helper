package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
)

// NEW-06 (STOCK-1, PL-W53…W56): покупные пельмени с типом «Ужин» план недели ставит в ужин, как заготовку; «Нужен
// гарнир» — к ним свежий гарнир в тот же ужин, его продукты идут в покупки, а пельменей в покупках нет.
func TestWeekPlanBoughtFood(t *testing.T) {
	s := newWP(t, "wp-new06", true)
	defer features.SetPrepLinkHomes(s.o.Org)()
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "fresh_dinners": 0})
	side := s.dishType(s.o, "Гарнир")
	s.recipeOfType("Гречка", "Гречневая крупа — 200 г", uint(side))
	add := func(label string, role string) uint {
		r := s.api(s.o, "POST", "/stock", map[string]any{"label": label, "servings_half": 4, "place": "freezer",
			"best_before": "2026-12-31", "dish_type_id": s.dinner, "meal_role": role})
		if r["_code"] != 201 {
			t.Fatalf("добавить %s: %v", label, r)
		}
		return uint(r["id"].(float64))
	}
	dumplings := add("Пельмени", "needs_side")
	p := s.build("2026-11-16", 0)
	got := packDates(p, dumplings)
	if len(got) != 1 {
		t.Fatalf("пельмени не встали в ужин: %v", slots(p))
	}
	sl := slotOf(p, got[0])
	if hasCode(sl, "side_added") == nil {
		t.Fatalf("нет гарнира: %v", sl["reasons"])
	}
	a := s.approve(p)
	if a["needs_rebuild"] != false {
		t.Fatalf("после утверждения «нужно пересобрать»: %v", a["rebuild"])
	}
	task, dishes := s.dinnerOn(got[0])
	if dishes != "Гречка" {
		t.Errorf("ужин %s: %q, ждали гречку к пельменям", got[0], dishes)
	}
	var pk models.Batch
	s.db.First(&pk, dumplings)
	if pk.EatTaskID != task {
		t.Errorf("пельмени не в ужине %s: eat_task %d, ужин %d", got[0], pk.EatTaskID, task)
	}
	// Сверка дня с планом второй раз ничего не меняет: пельмени не ставятся снова, гарнир не удваивается.
	if p2 := s.plan(a["id"]); p2["needs_rebuild"] != false {
		t.Errorf("после сверки «нужно пересобрать»: %v", p2["rebuild"])
	}
	var n int64
	s.db.Model(&models.TaskDish{}).Where("task_id = ?", task).Count(&n)
	if n != 2 {
		t.Errorf("блюд в ужине %d, ждали пельмени и гарнир", n)
	}
	list := fmt.Sprint(s.ok(s.o, "GET", "/menu?days=7", nil, 200))
	if !strings.Contains(list, "Гречневая крупа") || strings.Contains(list, "Пельмени") {
		t.Errorf("в покупках: %s", list)
	}
}
