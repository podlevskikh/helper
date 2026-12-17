package server

import (
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// PL-B94: еду, в которую часть готовки впрок поставил план (блюдо было пустым), поменяли руками: в еде только новое
// блюдо (не «Рыба, Суп»), часть отменена и не возвращается, готовка впрок без неё, заготовки на месте.
func TestWeekPlanProjectedPrepPartReplaced(t *testing.T) {
	s := &wp{twice: newTwice(t, "wp-prep-replace")}
	withNow(t, "2026-11-19T07:00:00Z")
	s.prepLink()
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "fresh_dinners": 1})
	dinner := uint(s.dishType(s.o, "Ужин"))
	s.keeps(s.recipeOfType("Рагу", "Говядина — 200 г", dinner), 3, 3, true)
	s.keeps(s.recipeOfType("Суп", "Картофель — 2 шт", dinner), 3, 3, true)
	fish := s.keeps(s.recipeOfType("Рыба", "Треска — 300 г", dinner), 1, 1, false)
	s.twice.routine(s.o, map[string]any{"kind": "food", "title": "Ужин", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"19:00"},
		"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": dinner, "servings": 2}}})
	s.prepRoutine(1)
	s.approve(s.build("2026-11-23", 0))

	// Часть готовки впрок в ужине после дня заготовки (блюдо было пустым, часть поставил план).
	var part models.Batch
	s.db.Joins("JOIN cooks c ON c.id = batches.cook_id").
		Where("batches.organization_id = ? AND c.prep AND batches.eat_task_id IS NOT NULL AND batches.state = ? AND batches.eat_date > ?",
			s.o.Org, models.BatchPlanned, "2026-11-23").Order("batches.id").First(&part)
	if part.ID == 0 || part.PrevRecipeID != nil {
		t.Fatalf("нет части в пустом блюде после дня заготовки: %+v", part)
	}
	var cook models.Cook
	s.db.First(&cook, part.CookID)
	var others int64
	s.db.Model(&models.Batch{}).Where("cook_id = ? AND state <> ? AND id <> ? AND eat_task_id IS NOT NULL", cook.ID,
		models.BatchCancelled, part.ID).Count(&others)
	packs := s.prepPacks()

	s.swap(part.EatTaskID, part.RecipeID, fish)
	s.wantDishes("еда после замены", part.EatTaskID, "Рыба")
	s.quietAfter("замена части")
	s.wantDishes("еда после сверок", part.EatTaskID, "Рыба")
	if n := s.liveEats(part.EatTaskID); n != 0 {
		t.Errorf("часть вернулась: живых частей %d", n)
	}
	var left int64
	s.db.Model(&models.Batch{}).Where("cook_id = ? AND state <> ? AND eat_task_id IS NOT NULL", cook.ID, models.BatchCancelled).Count(&left)
	if left != others {
		t.Errorf("частей у готовки %s: %d, ждали %d", cook.RecipeName, left, others)
	}
	if got := s.prepPacks(); got != packs {
		t.Errorf("заготовки: было %s, стало %s", packs, got)
	}
}
