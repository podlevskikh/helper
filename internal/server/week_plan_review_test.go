package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
)

// Ревью релиза 20 (12.12.2026): краевые случаи сверки утверждённого плана с днями.

// planVersion — версия утверждённого плана недели week.
func (s *wp) planVersion(week string) int {
	s.t.Helper()
	var v int
	s.db.Model(&models.WeekPlan{}).Where("organization_id = ? AND state = ? AND week = ?", s.o.Org, models.PlanApproved, week).
		Pluck("version", &v)
	return v
}

// M1: еда в заведённом дне без единого блюда (все блюда убрали) — слот уходит из плана один раз; дальше сверка
// (Tick раз в 10 минут) план не переписывает: версия та же, список покупок не трогается.
func TestWeekPlanMealWithoutDishesSettles(t *testing.T) {
	h := newGoneHome(t, "rv-nodish")
	var task uint
	for _, x := range h.dayTasks(h.o, "2026-11-18") {
		if x["routine_id"] == h.lunch {
			task = uint(x["id"].(float64))
		}
	}
	if task == 0 {
		t.Fatal("нет обеда 18.11")
	}
	h.db.Where("task_id = ?", task).Delete(&models.TaskDish{})
	h.db.Exec("DELETE FROM meal_recipes WHERE schedule_task_id = ?", task)
	plans.Tick(h.db)
	v := h.planVersion("2026-11-16")
	for i := 0; i < 3; i++ {
		plans.Tick(h.db)
	}
	if got := h.planVersion("2026-11-16"); got != v {
		t.Errorf("сверка переписывает план: версия %d → %d", v, got)
	}
	pl := h.approved()
	if pl["needs_rebuild"] != false {
		t.Errorf("нужно пересобрать: %v", pl["rebuild"])
	}
	for k, sl := range slotsBy(pl) {
		if routineOf(sl) == h.lunch && dateOf(sl) == "2026-11-18" {
			t.Errorf("слот обеда без блюд остался: %s", k)
		}
	}
}

// M2: время ужина поменяли, а блюда в заведённых днях ещё ждали план (пустые) — еда в новое время получает то блюдо,
// что план показывал в старое время.
func TestWeekPlanTimeChangeKeepsPlannedDish(t *testing.T) {
	s := newWP(t, "rv-time", true) // автоплан: блюда дней ждут план
	before := s.approve(s.build("2026-11-16", 0))
	was := map[string]any{}
	for _, sl := range objs(before["slots"]) {
		if d := dateOf(sl); d >= "2026-11-17" {
			was[d] = sl["recipe_id"]
		}
	}
	// Блюда ужина 17–21.11 ещё ждут план.
	var ids []uint
	s.db.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.routine_id = ? AND ds.date BETWEEN ? AND ?", uint(s.routine), "2026-11-17", "2026-11-21").
		Pluck("schedule_tasks.id", &ids)
	s.db.Model(&models.TaskDish{}).Where("task_id IN ?", ids).Update("recipe_id", nil)
	s.db.Exec("DELETE FROM meal_recipes WHERE schedule_task_id IN ?", ids)
	s.db.Model(&models.ScheduleTask{}).Where("id IN ?", ids).Update("recipe_id", nil)
	s.must("PUT", fmt.Sprintf("/routines/%.0f", s.routine), map[string]any{"kind": "food", "title": "Ужин",
		"repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact",
		"times": []string{"20:00"}, "assigned_to_user_id": s.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": s.dinner, "servings": 2}}})
	after := s.weekPlans(s.o, "2026-11-16")["approved"].(map[string]any)
	if after["needs_rebuild"] != false {
		t.Fatalf("нужно пересобрать: %v", after["rebuild"])
	}
	for _, sl := range objs(after["slots"]) {
		d := dateOf(sl)
		if d < "2026-11-17" {
			continue
		}
		if sl["at"] != "20:00" {
			t.Errorf("слот %s в %v", d, sl["at"])
		}
		if sl["recipe_id"] != was[d] {
			t.Errorf("%s: план показывал %v, стало %v (%v)", d, was[d], sl["recipe_id"], sl["recipe_name"])
		}
	}
	for d, r := range was {
		if d > "2026-11-21" {
			continue
		}
		task, _ := s.dinnerOn(d)
		var got []uint
		s.db.Model(&models.TaskDish{}).Where("task_id = ?", task).Pluck("recipe_id", &got)
		if len(got) != 1 || float64(got[0]) != r {
			t.Errorf("%s: в дне %v, в плане было %v", d, got, r)
		}
	}
}

// M3: удалили еду, чья готовка кормила и другую (завтрак, из которого «Alice 1» берёт часть до соли), — та держит
// то же блюдо, а готовка у неё своя; и в заведённой неделе, и в незаведённой.
func TestWeekPlanDeleteCookOwnerKeepsFedDish(t *testing.T) {
	h := newGoneHome(t, "rv-orphan")
	next := h.approve(h.build("2026-11-23", 0))
	for _, p := range []map[string]any{h.plan, next} {
		fed := 0
		for _, c := range objs(p["cooks"]) {
			if own, _ := c["slot"].(map[string]any); own == nil || own["routine_id"] != h.breakfast {
				continue
			}
			for _, pt := range objs(c["parts"]) {
				if pt["slot"].(map[string]any)["routine_id"] == h.alice1 {
					fed++
				}
			}
		}
		if fed < 5 {
			t.Fatalf("завтрак кормит «Alice 1» в %d днях: %v", fed, slots(p))
		}
	}
	h.del(h.breakfast)
	wantClean(t, h.plan, h.approved(), "2026-11-17", h.breakfast)
	wantClean(t, next, h.weekPlans(h.o, "2026-11-23")["approved"].(map[string]any), "2026-11-23", h.breakfast)
	h.noRebuildPush()
}

// L1: «Не делать» в незаведённый день (выходной помощницы) — слот уходит из плана сразу, а не когда день заведётся:
// и через приложение, и когда решение уже есть, а день не заведён (сверка Tick, ahead).
func TestWeekPlanSkipAheadDropsSlot(t *testing.T) {
	s := newWP(t, "rv-skip-ahead", true)
	before := s.approve(s.build("2026-11-23", 0))
	for _, d := range []string{"2026-11-25", "2026-11-26"} {
		if slotOf(before, d) == nil {
			t.Fatalf("нет ужина %s в плане", d)
		}
	}
	s.expect("выходной в среду", s.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", s.o.Org,
		s.h.UserID), token: s.o.Token, org: s.o.Org, body: map[string]any{"days_off": []int{3, 7}}}), 200)
	s.decide(s.o, s.routine, "2026-11-25", "skip", 0, 200)
	// Решение на четверг уже стоит, день не заведён.
	s.db.Create(&models.RoutineDayDecision{RoutineID: uint(s.routine), Date: mustDay("2026-11-26"),
		Action: models.DecisionSkip, DecidedBy: s.o.UserID})
	if err := plans.Sync(s.db, s.o.Org, mustDay("2026-11-26")); err != nil {
		t.Fatal(err)
	}
	var made int64
	s.db.Model(&models.DailySchedule{}).Where("organization_id = ? AND date = ?", s.o.Org, "2026-11-26").Count(&made)
	if made != 0 {
		t.Fatal("четверг заведён: проверяем не ту сверку")
	}
	after := s.weekPlans(s.o, "2026-11-23")["approved"].(map[string]any)
	if after["needs_rebuild"] != false {
		t.Errorf("нужно пересобрать: %v", after["rebuild"])
	}
	for _, sl := range objs(before["slots"]) {
		d := dateOf(sl)
		got := slotOf(after, d)
		switch {
		case d == "2026-11-25" || d == "2026-11-26":
			if got != nil {
				t.Errorf("слот «Не делать» %s остался: %v", d, got["recipe_name"])
			}
		case got == nil || got["recipe_id"] != sl["recipe_id"]:
			t.Errorf("%s: было %v, стало %v", d, sl["recipe_name"], got)
		}
	}
}
