package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// PL-B40..B43 (NEW-06): «Добавить готовую еду» — покупные пельмени с типом встают в ужин; без типа лежат с подсказкой.
func TestReadyAddFood(t *testing.T) {
	s := newTwice(t, "rfood")
	chicken := s.recipe("Курица", "Курица — 150 г")
	s.typed("Ужин", chicken)
	var typ uint
	s.db.Model(&models.DishType{}).Where("organization_id = ? AND name = ?", s.o.Org, "Ужин").Pluck("id", &typ)
	tue := s.meal(1, "Ужин", chicken, 2)
	add := func(body map[string]any) map[string]any {
		r := s.api(s.o, "POST", "/stock", body)
		if r["_code"] != 201 {
			t.Fatalf("добавить: %v", r)
		}
		return r
	}
	// Без флага — как было: лежит в запасе.
	r := add(map[string]any{"label": "Пельмени", "servings_half": 4, "place": "fridge", "best_before": "2026-11-20", "dish_type_id": typ})
	if r["placed"] != nil || r["no_place"] != nil {
		t.Errorf("без флага: %v", r)
	}
	s.must("POST", fmt.Sprintf("/stock/%d/close", uint(r["id"].(float64))), map[string]any{"state": "eaten"})
	s.prepLink()
	r = add(map[string]any{"label": "Пельмени", "servings_half": 4, "place": "fridge", "best_before": "2026-11-20",
		"dish_type_id": typ, "meal_role": "needs_side"})
	if p, _ := r["placed"].(map[string]any); p["task_id"] != float64(tue.ID) || p["replaces"] != "Курица" || r["meal_role"] != "needs_side" {
		t.Fatalf("встали в ужин вт: %v", r)
	}
	s.wantDishes("ужин вт: курицы нет, пельмени — блюдо без рецепта", tue.ID, "")
	// Без типа — лежат, подсказка; тип указали — места больше нет (вт занят готовым), говорим сразу.
	r = add(map[string]any{"label": "Вареники", "servings_half": 2, "place": "fridge", "best_before": "2026-11-20"})
	if r["needs_type"] != true || r["no_place"] != false {
		t.Errorf("без типа: %v", r)
	}
	r = s.must("PUT", fmt.Sprintf("/stock/%d/type", uint(r["id"].(float64))), map[string]any{"dish_type_id": typ})
	if r["no_place"] != true || r["needs_type"] != nil {
		t.Errorf("тип указали, места нет: %v", r)
	}
	if r := s.api(s.o, "POST", "/stock", map[string]any{"label": "x", "servings_half": 2, "place": "fridge", "meal_role": "soup"}); r["code"] != "bad_meal_role" {
		t.Errorf("роль: %v", r)
	}
}
