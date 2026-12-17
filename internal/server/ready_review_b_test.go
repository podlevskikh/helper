package server

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
)

// PL-B73..B75 (ревью части B, 1 и 6): помощник меню не меняет; без флага поля готовой еды не действуют.
func TestReviewBHelperNoPlacement(t *testing.T) {
	s := newTwice(t, "rvbplace")
	chicken := s.recipe("Курица", "Курица — 150 г")
	s.typed("Ужин", chicken)
	var typ uint
	s.db.Model(&models.DishType{}).Where("organization_id = ? AND name = ?", s.o.Org, "Ужин").Pluck("id", &typ)
	tue := s.meal(1, "Ужин", chicken, 2)
	// Без флага: роль, тип и еда игнорируются (как до NEW-06), 400 не бывает.
	r := s.api(s.o, "POST", "/stock", map[string]any{"label": "x", "servings_half": 2, "place": "fridge", "meal_role": "soup",
		"task_id": tue.ID, "best_before": "2026-11-20"})
	if r["_code"] != 201 || r["eat_task_id"] != nil {
		t.Errorf("без флага: %v", r)
	}
	s.wantDishes("без флага ужин тот же", tue.ID, "Курица")
	s.prepLink()
	r = s.api(s.h, "POST", "/stock", map[string]any{"label": "Пельмени", "servings_half": 4, "place": "fridge",
		"best_before": "2026-11-20", "dish_type_id": typ})
	if r["_code"] != 201 || r["placed"] != nil || r["no_place"] != true {
		t.Fatalf("помощник: %v", r)
	}
	s.wantDishes("помощник ужин не поменял", tue.ID, "Курица")
	r = s.api(s.h, "POST", "/stock", map[string]any{"label": "Вареники", "servings_half": 2, "place": "fridge", "best_before": "2026-11-20"})
	r = s.api(s.h, "PUT", fmt.Sprintf("/stock/%d/type", uint(r["id"].(float64))), map[string]any{"dish_type_id": typ})
	if r["_code"] != 200 || r["placed"] != nil || r["dish_type_id"] != float64(typ) {
		t.Errorf("тип от помощника: %v", r)
	}
	s.wantDishes("и тип от помощника ужин не меняет", tue.ID, "Курица")
	if r := s.api(s.o, "POST", "/stock", map[string]any{"label": "x", "servings_half": 2, "place": "fridge", "meal_role": "soup"}); r["code"] != "bad_meal_role" {
		t.Errorf("с флагом роль проверяется: %v", r)
	}
}

// PL-B76 (ревью 2): «Вернуть» ответ не затирает правку рецепта после ответа.
func TestReviewBUndoKeepsRecipe(t *testing.T) {
	s := newTwice(t, "rvbundo")
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	mon := s.meal(0, "Ужин", soup, 2)
	cook := s.cookOfTask2(mon.ID, soup)
	s.prepLink()
	if r := s.api(s.o, "POST", fmt.Sprintf("/cooks/%d/yield", cook), map[string]any{"pieces": 100000}); r["code"] != "bad_pieces" {
		t.Errorf("100000 штук: %v", r) // PL-B81
	}
	s.must("POST", fmt.Sprintf("/cooks/%d/yield", cook), map[string]any{"servings": 1.5, "fix_recipe": false})
	s.db.Model(&models.Recipe{}).Where("id = ?", soup).Updates(map[string]any{"servings": 10, "yield_last": "8:6"})
	s.must("POST", fmt.Sprintf("/cooks/%d/yield/undo", cook), nil)
	var rec models.Recipe
	s.db.First(&rec, soup)
	if rec.Servings != 10 || rec.YieldLast != "8:6" {
		t.Errorf("рецепт после «Вернуть»: %d %q", rec.Servings, rec.YieldLast)
	}
	// Без чужих правок — возвращается своё: «вышло меньше» записало yield_last, «Вернуть» его снимает.
	c2 := s.cookOfTask2(s.meal(0, "Обед", soup, 2).ID, soup)
	s.db.Model(&models.Recipe{}).Where("id = ?", soup).Update("yield_last", "")
	s.must("POST", fmt.Sprintf("/cooks/%d/yield", c2), map[string]any{"servings": 1.5, "fix_recipe": false})
	s.must("POST", fmt.Sprintf("/cooks/%d/yield/undo", c2), nil)
	s.db.First(&rec, soup)
	if rec.YieldLast != "" || rec.Servings != 10 {
		t.Errorf("своё не вернулось: %d %q", rec.Servings, rec.YieldLast)
	}
}

// PL-B77..B79 (ревью 5): разовая при убранной постоянной; правка времени — prep_changed; два запроса — одна разовая.
func TestReviewBOneOffPrep(t *testing.T) {
	s := newTwice(t, "rvbprep")
	s.prepRoutine(5) // пт 20.11
	fri := s.prepID("2026-11-20")
	if r := s.api(s.o, "DELETE", fmt.Sprintf("/custom-tasks/%d", fri), nil); r["_code"] != 200 {
		t.Fatalf("убрать постоянную на пт: %v", r)
	}
	s.prepLink()
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	plan := models.WeekPlan{OrganizationID: s.o.Org, Week: time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC), State: models.PlanApproved, BuiltAt: time.Now()}
	s.db.Create(&plan)
	body := map[string]any{"date": "2026-11-20", "time": "10:00", "task_type": "prep"}
	r := s.api(s.o, "POST", "/custom-tasks", body)
	if r["_code"] != 201 {
		t.Fatalf("постоянную на пт убрали — разовая можно: %v", r)
	}
	id := uint(r["id"].(float64))
	s.db.Model(&models.WeekPlan{}).Where("id = ?", plan.ID).Updates(map[string]any{"rebuild": "[]", "needs_rebuild": false})
	s.must("PUT", fmt.Sprintf("/tasks/%d", id), map[string]any{"time": "15:00", "title": r["title"]})
	var got models.WeekPlan
	s.db.First(&got, plan.ID)
	if !got.NeedsRebuild || !strings.Contains(got.Rebuild, "prep_changed") {
		t.Errorf("правка времени: %v %s", got.NeedsRebuild, got.Rebuild)
	}
	// Два запроса сразу на сб — одна разовая.
	var wg sync.WaitGroup
	codes := make([]any, 2)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = s.api(s.o, "POST", "/custom-tasks", map[string]any{"date": "2026-11-21", "task_type": "prep"})["_code"]
		}(i)
	}
	wg.Wait()
	var n int64
	s.db.Model(&models.ScheduleTask{}).Where("organization_id = ? AND task_type = ? AND routine_id IS NULL", s.o.Org, "prep").Count(&n)
	if n != 2 { // пт и одна сб
		t.Errorf("две разовые в один день: %d (%v)", n, codes)
	}
}

// PL-B80 (ревью 3): MCP правит и удаляет разовую готовку впрок.
func TestReviewBMCPOneOffPrep(t *testing.T) {
	s := newMCPWP(t, "rvbmcp")
	t.Cleanup(features.SetPrepLinkHomes(s.o.Org))
	r := s.api(s.o, "POST", "/custom-tasks", map[string]any{"date": "2026-11-20", "time": "10:00", "task_type": "prep"})
	if r["_code"] != 201 {
		t.Fatalf("разовая: %v", r)
	}
	id := r["id"].(float64)
	version := func() any {
		for _, x := range objs(s.named(s.all, "get_day", map[string]any{"date": "2026-11-20"})["tasks"]) {
			if x["id"] == id {
				return x["version"]
			}
		}
		t.Fatalf("нет в get_day")
		return nil
	}
	u := s.call(s.all, "update_task", map[string]any{"id": id, "version": version(), "time": "11:00"})
	if u["time"] != "11:00" || u["kind"] != "one_off" {
		t.Fatalf("правка: %v", u)
	}
	if d := s.call(s.all, "delete_task", map[string]any{"id": id, "version": version()}); d["deleted"] == nil {
		t.Errorf("удаление: %v", d)
	}
}
