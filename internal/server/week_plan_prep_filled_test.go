package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
)

// prepFilledHome — дом с флагом пачки (сегодня чт 19.11, заведены дни до ср 25): ужин пн–сб в 19:00, дни 23–25 уже
// заполнены блюдами (автоплана ещё нет): пн рагу, вт суп, ср рыба. Рагу и суп держат вкус 3 дня, рыба — к столу.
func prepFilledHome(t *testing.T, tag string) (s *wp, stew, soup, fish uint) {
	s = &wp{twice: newTwice(t, tag)}
	withNow(t, "2026-11-19T07:00:00Z")
	s.prepLink()
	dinner := uint(s.dishType(s.o, "Ужин"))
	stew = s.keeps(s.recipeOfType("Рагу", "Говядина — 200 г", dinner), 3, 3, true)
	soup = s.keeps(s.recipeOfType("Суп", "Картофель — 2 шт", dinner), 3, 3, true)
	fish = s.keeps(s.recipeOfType("Рыба", "Треска — 300 г", dinner), 1, 1, false)
	s.twice.routine(s.o, map[string]any{"kind": "food", "title": "Ужин", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"19:00"},
		"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": dinner, "servings": 2}}})
	for d, want := range map[string]uint{"2026-11-23": stew, "2026-11-24": soup, "2026-11-25": fish} {
		id := s.dinnerID(d)
		var dish models.TaskDish
		s.db.Where("task_id = ?", id).First(&dish)
		if dish.RecipeID == nil {
			t.Fatalf("%s: ужин без блюда до автоплана", d)
		}
		if *dish.RecipeID != want {
			s.swap(id, *dish.RecipeID, want)
		}
	}
	return s, stew, soup, fish
}

func (s *wp) dinnerID(date string) uint {
	s.t.Helper()
	id, _ := s.dinnerOn(date)
	if id == 0 {
		s.t.Fatalf("нет ужина %s", date)
	}
	return id
}

// prepCooks — живые готовки дня заготовки из базы: рецепт → еды частей; у каждой — план недели plan.
func (s *wp) prepCooks(prep, plan uint) map[uint]string {
	s.t.Helper()
	var cooks []models.Cook
	s.db.Where("task_id = ? AND prep AND state <> ?", prep, models.CookCancelled).Order("id").Find(&cooks)
	out := map[uint]string{}
	for _, c := range cooks {
		if c.WeekPlanID == nil || *c.WeekPlanID != plan {
			s.t.Errorf("готовка %s без плана недели: %v", c.RecipeName, c.WeekPlanID)
		}
		if _, dup := out[c.RecipeID]; dup {
			s.t.Errorf("две готовки %s в дне заготовки", c.RecipeName)
		}
		var eats []uint
		s.db.Model(&models.Batch{}).Where("cook_id = ? AND state <> ? AND eat_task_id IS NOT NULL", c.ID, models.BatchCancelled).
			Order("eat_task_id").Pluck("eat_task_id", &eats)
		out[c.RecipeID] = fmt.Sprint(eats)
	}
	return out
}

var prepFilledWeek = time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)

// PL-B89: готовку впрок завели после того, как дни еды уже заполнили блюдами; утвердили план, где эти блюда — части
// готовки впрок. Готовки встают в день заготовки (части — к еде, где рецепт уже стоит), день заготовки виден; повторная
// сверка не задваивает; блюдо, поменянное руками, части не получает; убранную готовку сверка не возвращает.
func TestWeekPlanPrepAfterFilledMeals(t *testing.T) {
	s, stew, soup, fish := prepFilledHome(t, "wp-prep-filled")
	s.prepRoutine(1) // пн 23 12:30–14:00
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "fresh_dinners": 1})
	plan := s.approve(s.build("2026-11-23", 0))
	planID := uint(plan["id"].(float64))
	mon, tue, wed := s.dinnerID("2026-11-23"), s.dinnerID("2026-11-24"), s.dinnerID("2026-11-25")
	for d, want := range map[string]uint{"2026-11-23": stew, "2026-11-24": soup} {
		if sl := slotOf(plan, d); sl == nil || uint(sl["recipe_id"].(float64)) != want || !strings.Contains(str(sl["source"]), "part") {
			t.Fatalf("план: ужин %s — часть готовки впрок: %v", d, sl)
		}
	}
	if sl := slotOf(plan, "2026-11-25"); sl == nil || uint(sl["recipe_id"].(float64)) != fish || strings.Contains(str(sl["source"]), "part") {
		t.Fatalf("план: рыба к столу в ср: %v", sl)
	}

	if s.prepTask("2026-11-23") == nil {
		t.Fatal("день заготовки пн пустой и скрыт: готовок плана в нём нет")
	}
	prep := s.prepID("2026-11-23")
	want := map[uint]string{stew: fmt.Sprint([]uint{mon}), soup: fmt.Sprint([]uint{tue})}
	if got := s.prepCooks(prep, planID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("готовки дня заготовки: %v, ждали %v", got, want)
	}
	s.wantDishes("пн", mon, "Рагу")
	s.wantDishes("вт", tue, "Суп")
	s.wantDishes("ср", wed, "Рыба")

	// Повторная сверка (часовой обход, сверка недели) ничего не задваивает и план не правит.
	version := s.planVersion("2026-11-23")
	if err := plans.SyncWeek(s.db, s.o.Org, prepFilledWeek); err != nil {
		t.Fatal(err)
	}
	s.runPlans(1)
	if got := s.prepCooks(prep, planID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("после повторной сверки: %v", got)
	}
	if v := s.planVersion("2026-11-23"); v != version {
		t.Errorf("сверка поменяла план: версия %d → %d", version, v)
	}

	// Суп во вторник поменяли руками на рыбу: части супа к нему нет, повторная сверка её не возвращает.
	s.swap(tue, soup, fish)
	if err := plans.SyncWeek(s.db, s.o.Org, prepFilledWeek); err != nil {
		t.Fatal(err)
	}
	s.wantDishes("вт после правки", tue, "Рыба")
	var eats int64
	s.db.Model(&models.Batch{}).Where("eat_task_id = ? AND state <> ?", tue, models.BatchCancelled).Count(&eats)
	if eats != 0 {
		t.Errorf("вт с рыбой руками получил часть готовки впрок: %d", eats)
	}
	if got := s.prepCooks(prep, planID)[stew]; got != fmt.Sprint([]uint{mon}) {
		t.Errorf("рагу после правки вт: %v", got)
	}

	// Рагу убрали из дня заготовки: в пн готовят своё рагу, сверка готовку не возвращает.
	if r := s.api(s.o, "DELETE", fmt.Sprintf("/prep-cooks/%d", s.cookID(prep, "Рагу")), nil); r["_code"] != 200 {
		t.Fatalf("убрать рагу: %v", r)
	}
	if err := plans.SyncWeek(s.db, s.o.Org, prepFilledWeek); err != nil {
		t.Fatal(err)
	}
	s.runPlans(1)
	if got := s.prepCooks(prep, planID); len(got) != 0 {
		t.Errorf("убранное рагу вернулось: %v", got)
	}
	s.wantDishes("пн после «убрать»", mon, "Рагу")
}

// PL-B90: то же с разовой готовкой впрок (NEW-07) вместо постоянной.
func TestWeekPlanOneOffPrepAfterFilledMeals(t *testing.T) {
	s, stew, soup, _ := prepFilledHome(t, "wp-oneoff-filled")
	r := s.api(s.o, "POST", "/custom-tasks", map[string]any{"date": "2026-11-23", "time": "12:30", "task_type": "prep", "duration_min": 90})
	if r["_code"] != 201 {
		t.Fatalf("разовая готовка впрок: %v", r)
	}
	prep := uint(r["id"].(float64))
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "fresh_dinners": 1})
	plan := s.approve(s.build("2026-11-23", 0))
	want := map[uint]string{stew: fmt.Sprint([]uint{s.dinnerID("2026-11-23")}), soup: fmt.Sprint([]uint{s.dinnerID("2026-11-24")})}
	if got := s.prepCooks(prep, uint(plan["id"].(float64))); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("готовки разовой готовки впрок: %v, ждали %v", got, want)
	}
}
