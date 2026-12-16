package server

import (
	"fmt"
	"strings"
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

// mealOn — задача дня регулярной routine (первая).
func (s *wp) mealOn(routine float64, date string) uint {
	s.t.Helper()
	for _, x := range s.dayTasks(s.o, date) {
		if x["routine_id"] == routine {
			return uint(x["id"].(float64))
		}
	}
	s.t.Fatalf("нет еды %v в %s", routine, date)
	return 0
}

// S0 (QA 12.12.2026): ручной пакет из запаса («Запас → + Пакет») поставили в еду малыша утверждённой недели; потом
// удалили другую еду — план лечится сам (раньше H9: готовка «положили руками» без дня заготовки → «нужно
// пересобрать»), а «Обновить меню» собирает черновик, а не 500.
func TestWeekPlanManualPackHeals(t *testing.T) {
	h := newGoneHome(t, "rv-manual-pack")
	task := h.mealOn(h.alice3, "2026-11-17")
	pack := h.addPack(h.recipeID("Каша"), "fridge", map[string]any{"servings_half": 1, "before_salt": true})
	if m := h.put(h.o, pack, task, 0); m["_code"] != 200 {
		t.Fatalf("пакет в еду: %v", m)
	}
	before := h.approved()
	if before["needs_rebuild"] != false {
		t.Fatalf("после пакета: %v", before["rebuild"])
	}
	h.del(h.lunch)
	wantClean(t, before, h.approved(), "2026-11-17", h.lunch)
	if m := h.api(h.o, "POST", "/week-plans/build", map[string]any{"week": "2026-11-16", "version": h.approved()["version"]}); m["_code"] != 200 {
		t.Errorf("«Обновить меню»: %v", m["_code"])
	}
}

// A2 (QA 12.12.2026): у малыша стоит недетское блюдо, приготовленное «на несколько раз» (так сделали в днях руками);
// удалили другую еду — план лечится сам, а не просит пересобрать всю неделю (H4 у готовки из дней — выбор человека).
func TestWeekPlanKidTwiceNotKidOKHeals(t *testing.T) {
	h := newGoneHome(t, "rv-kid-twice")
	kid, eat := h.mealOn(h.alice3, "2026-11-17"), h.mealOn(h.lunch, "2026-11-18")
	var rec uint
	h.db.Model(&models.TaskDish{}).Where("task_id = ?", kid).Pluck("recipe_id", &rec)
	h.set(kid, rec, eat)
	h.db.Model(&models.Recipe{}).Where("id = ?", rec).Update("kid_ok", false)
	plans.Tick(h.db)
	before := h.approved()
	h.del(h.routine)
	wantClean(t, before, h.approved(), "2026-11-17", h.routine)
	// Рецепт перестал быть детским у малыша, который ест его из готовки плана: слот подбирается заново, неделя цела.
	h.db.Model(&models.Recipe{}).Where("organization_id = ? AND kid_ok", h.o.Org).Where("id IN (?)",
		h.db.Model(&models.TaskDish{}).Select("recipe_id").Where("task_id = ?", h.mealOn(h.alice1, "2026-11-19"))).
		Update("kid_ok", false)
	h.del(h.alice3)
	if pl := h.approved(); pl["needs_rebuild"] != false {
		t.Errorf("недетский рецепт у малыша: %v", pl["rebuild"])
	}
}

// A13 (QA 12.12.2026): «Alice 1» (часть семейного завтрака) удалили и завели заново. Сегодняшняя сделанная остаётся
// одна (новая не встаёт второй в то же время), а в утверждённых неделях новая еда берёт часть завтрака, как при
// свежей сборке, — и в заведённых днях, и в незаведённых.
func TestWeekPlanKidMealRecreated(t *testing.T) {
	h := newGoneHome(t, "rv-kid-again")
	var bType uint
	h.db.Model(&models.DishType{}).Where("organization_id = ? AND name = ?", h.o.Org, "Завтрак").Pluck("id", &bType)
	next := h.approve(h.build("2026-11-23", 0))
	h.complete(h.mealOn(h.alice1, "2026-11-16"), true)
	h.del(h.alice1)
	again := h.twice.routine(h.o, map[string]any{"kind": "food", "title": "Alice 1", "repeat_kind": "weekdays",
		"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{"07:30"},
		"assigned_to_user_id": h.h.UserID, "dishes": []map[string]any{{"dish_type_id": bType, "servings": 0.5}},
		"for_kid": true, "feed_mode": "from_meal", "feed_from_routine_id": h.breakfast})
	h.del(h.lunch) // любая правка недели после этого (план лечится и в незаведённой неделе)
	n := 0
	for _, x := range h.dayTasks(h.o, "2026-11-16") {
		if x["title"] == "Alice 1" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("сегодня «Alice 1»: %d", n)
	}
	for _, c := range []struct {
		week, from string
		before     map[string]any
	}{{"2026-11-16", "2026-11-17", h.plan}, {"2026-11-23", "2026-11-23", next}} {
		pl := h.weekPlans(h.o, c.week)["approved"].(map[string]any)
		if pl["needs_rebuild"] != false {
			t.Errorf("%s: нужно пересобрать: %v", c.week, pl["rebuild"])
		}
		got := 0
		for _, sl := range objs(pl["slots"]) {
			if routineOf(sl) != again || dateOf(sl) < c.from {
				continue
			}
			got++
			if src, _ := sl["source"].(map[string]any); sl["recipe_id"] == nil || src["kind"] != "part" {
				t.Errorf("%s: новая «Alice 1» без части завтрака: %v %v", dateOf(sl), sl["recipe_name"], sl["source"])
			}
		}
		if got == 0 {
			t.Errorf("%s: слотов новой «Alice 1» нет", c.week)
		}
		wantCleanBut(t, c.before, pl, c.from, func(sl map[string]any) bool {
			return routineOf(sl) == h.alice1 || routineOf(sl) == h.lunch
		})
	}
}

// B1 (QA 12.12.2026): время еды поменяли — в незаведённых днях утверждённой недели блюда те же (раньше тихо
// менялись), «нужно пересобрать» нет.
func TestWeekPlanTimeChangeAheadKeepsDishes(t *testing.T) {
	s := newWP(t, "rv-time-ahead", true)
	before := s.approve(s.build("2026-11-23", 0))
	s.must("PUT", fmt.Sprintf("/routines/%.0f", s.routine), map[string]any{"kind": "food", "title": "Ужин",
		"repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact",
		"times": []string{"20:00"}, "assigned_to_user_id": s.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": s.dinner, "servings": 2}}})
	after := s.weekPlans(s.o, "2026-11-23")["approved"].(map[string]any)
	if after["needs_rebuild"] != false {
		t.Fatalf("нужно пересобрать: %v", after["rebuild"])
	}
	if len(objs(after["slots"])) != len(objs(before["slots"])) {
		t.Errorf("слотов было %d, стало %d: %v", len(objs(before["slots"])), len(objs(after["slots"])), slots(after))
	}
	for _, sl := range objs(before["slots"]) {
		got := slotOf(after, dateOf(sl))
		if got == nil || got["at"] != "20:00" || got["recipe_id"] != sl["recipe_id"] {
			t.Errorf("%s: было %v в %v, стало %v", dateOf(sl), sl["recipe_name"], sl["at"], got)
		}
	}
}

// B2 (QA 12.12.2026): новой еде («Полдник») сначала дали тип блюда без рецептов, потом добавили тип с рецептами — в
// незаведённых днях утверждённой недели блюда появляются сами (раньше «нет подходящего рецепта» до заведения дня).
func TestWeekPlanNewTypeAheadFills(t *testing.T) {
	h := newGoneHome(t, "rv-snack")
	next := h.approve(h.build("2026-11-23", 0))
	snack := h.dishType(h.o, "Перекус")
	body := func(types ...float64) map[string]any {
		return map[string]any{"kind": "food", "title": "Полдник", "repeat_kind": "weekdays",
			"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{"16:00"},
			"assigned_to_user_id": h.h.UserID, "dishes": []map[string]any{{"dish_type_id": types[0], "dish_types": types, "servings": 2}}}
	}
	id := h.twice.routine(h.o, body(snack))
	h.del(h.lunch) // правка недели: план берёт «Полдник» и в незаведённую неделю
	empty := 0
	for _, sl := range objs(h.weekPlans(h.o, "2026-11-23")["approved"].(map[string]any)["slots"]) {
		if routineOf(sl) == id && sl["recipe_id"] == nil {
			empty++
		}
	}
	if empty == 0 {
		t.Fatalf("«Полдник» в неделе 23.11 не встал без блюда: %v", slots(h.weekPlans(h.o, "2026-11-23")["approved"].(map[string]any)))
	}
	h.must("PUT", fmt.Sprintf("/routines/%.0f", id), body(snack, h.dinner))
	pl := h.weekPlans(h.o, "2026-11-23")["approved"].(map[string]any)
	if pl["needs_rebuild"] != false {
		t.Errorf("нужно пересобрать: %v", pl["rebuild"])
	}
	for _, sl := range objs(pl["slots"]) {
		if routineOf(sl) == id && sl["recipe_id"] == nil {
			t.Errorf("%s: «Полдник» без блюда: %v", dateOf(sl), sl["reasons"])
		}
	}
	wantCleanBut(t, next, pl, "2026-11-23", func(sl map[string]any) bool { return routineOf(sl) == h.lunch })
}

// C1 (QA 12.12.2026): рецепт убрали в незаведённый день — у замены пометка «рецепт убран»; правка недели после этого
// (время еды поменяли) её не стирает.
func TestWeekPlanRemovedMarkSurvivesHeal(t *testing.T) {
	s := newWP(t, "rv-removed-mark", true)
	s.approve(s.build("2026-11-23", 0))
	name := slotOf(s.planOf("approved"), "2026-11-28")["recipe_name"]
	s.rate(s.recipeID(fmt.Sprint(name)), 1)
	marked := func(when string) {
		t.Helper()
		sl := slotOf(s.planOf("approved"), "2026-11-28")
		if !strings.Contains(fmt.Sprint(sl["reasons"]), "recipe_removed") {
			t.Errorf("%s: у замены нет пометки recipe_removed: %v", when, sl)
		}
	}
	marked("убрали")
	s.must("PUT", fmt.Sprintf("/routines/%.0f", s.routine), map[string]any{"kind": "food", "title": "Ужин",
		"repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact",
		"times": []string{"20:00"}, "assigned_to_user_id": s.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": s.dinner, "servings": 2}}})
	marked("время поменяли")
}

// A10 (QA 12.12.2026, раунд 2): в четверг блюдо «Alice 3» заменили руками, потом регулярную удалили — задача четверга
// уходит из дня, как и остальные, план без «нужно пересобрать». Пометка «новая еда» про задачу, которой больше нет,
// снимается сама.
func TestWeekPlanDeleteMealWithHandSwap(t *testing.T) {
	h := newGoneHome(t, "rv-swap-del")
	task := h.mealOn(h.alice3, "2026-11-19")
	var from uint
	h.db.Model(&models.TaskDish{}).Where("task_id = ?", task).Pluck("recipe_id", &from)
	to := h.recipeID("Оладьи")
	if from == to {
		to = h.recipeID("Сырники")
	}
	h.swap(task, from, to)
	before := h.approved()
	h.del(h.alice3)
	for _, x := range h.dayTasks(h.o, "2026-11-19") {
		if x["title"] == "Alice 3" {
			t.Errorf("задача удалённой еды осталась в дне: %v", x["id"])
		}
	}
	wantClean(t, before, h.approved(), "2026-11-17", h.alice3)

	// Пометка, оставшаяся с прошлого раза: «новая еда» в четверг, которой в дне нет.
	var row models.WeekPlan
	h.db.Where("organization_id = ? AND state = ?", h.o.Org, models.PlanApproved).First(&row)
	h.db.Model(&row).Updates(map[string]any{"needs_rebuild": true,
		"rebuild": fmt.Sprintf(`[{"code":"slot_new","params":{"slot":"%.0f/2026-11-19/11:30/1"}}]`, h.alice3)})
	plans.Tick(h.db)
	if pl := h.approved(); pl["needs_rebuild"] != false {
		t.Errorf("пометка о еде, которой нет, осталась: %v", pl["rebuild"])
	}
}

// QA 12.12.2026, раунд 2: удалили еду и через минуту завели другую того же типа блюда — новая в другое время блюда
// удалённой не берёт (carried); новая в то же время берёт (обед заменили новым, деление на будни и выходные —
// TestRoutineSplitKeepsTodaySoup).
func TestNewMealTakesRemovedDishesOnlyAtSameTime(t *testing.T) {
	for _, c := range []struct {
		name, at string
		carry    bool
	}{{"другое_время", "16:00", false}, {"то_же_время", "13:00", true}} {
		t.Run(c.name, func(t *testing.T) {
			s := newWP(t, "rv-carry-"+c.name, false)
			mk := func(title, at string) float64 {
				return s.twice.routine(s.o, map[string]any{"kind": "food", "title": title, "repeat_kind": "weekdays",
					"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{at},
					"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": s.dinner, "servings": 2}}})
			}
			lunch := mk("Обед", "13:00")
			s.expect("удалить обед", s.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/routines/%.0f", lunch),
				token: s.o.Token, org: s.o.Org}), 200)
			mk("Полдник", c.at)
			var n int64
			s.db.Model(&models.RecipeChange{}).Where("organization_id = ? AND task_title = ? AND reason = ?", s.o.Org,
				"Полдник", "carry_over").Count(&n)
			if (n > 0) != c.carry {
				t.Errorf("«Полдник» в %s взял блюда удалённого обеда: %d раз, ждали %v", c.at, n, c.carry)
			}
		})
	}
}

// Прод 13.12.2026, план 4: пометки «еды больше нет» про слоты, которые в плане есть и с днём совпадают (день завели
// заново после пометки), — красная плашка навсегда: «Обновить меню» её не снимала. Сверка снимает их сама, одной
// правкой плана; повтор сверки ничего не меняет. Повторы одной и той же пометки сводятся к одной.
func TestWeekPlanStaleFlagsCleared(t *testing.T) {
	h := newGoneHome(t, "rv-stale-flags")
	h.mealOn(h.lunch, "2026-11-19") // день заведён
	by := slotsBy(h.approved())
	var keys []string
	for k, sl := range by {
		if dateOf(sl) == "2026-11-19" && (routineOf(sl) == h.lunch || routineOf(sl) == h.routine) {
			keys = append(keys, k)
		}
	}
	if len(keys) != 2 {
		t.Fatalf("слоты обеда и ужина в четверг: %v", keys)
	}
	set := func(rebuild string) float64 {
		var row models.WeekPlan
		h.db.Where("organization_id = ? AND state = ?", h.o.Org, models.PlanApproved).First(&row)
		h.db.Model(&row).Updates(map[string]any{"needs_rebuild": true, "rebuild": rebuild})
		return h.approved()["version"].(float64)
	}
	v := set(fmt.Sprintf(`[{"code":"slot_gone","params":{"slot":%q}},{"code":"project_fail","params":{"slot":%q,"error":"bad_day"}},`+
		`{"code":"slot_moved","params":{"slot":%q,"to":"14:00"}},{"code":"recipe_gone","params":{"slot":%q,"recipe_id":1}}]`,
		keys[0], keys[0], keys[1], keys[1]))
	plans.Tick(h.db)
	pl := h.approved()
	if pl["needs_rebuild"] != false {
		t.Errorf("пометки про слоты, совпавшие с днём, остались: %v", pl["rebuild"])
	}
	if pl["version"].(float64) != v+1 {
		t.Errorf("версия %v → %v, ждали +1", v, pl["version"])
	}
	plans.Tick(h.db)
	if again := h.approved(); again["version"] != pl["version"] {
		t.Errorf("повтор сверки снова поменял план: %v → %v", pl["version"], again["version"])
	}

	// Повторы: «день заготовки не состоялся» три раза — одна пометка (она про день, а не про слот: остаётся).
	set(`[{"code":"prep_missed","params":{"date":"2026-11-20"}},{"code":"prep_missed","params":{"date":"2026-11-20"}},` +
		`{"code":"prep_missed","params":{"date":"2026-11-20"}}]`)
	plans.Tick(h.db)
	if r := objs(h.approved()["rebuild"]); len(r) != 1 {
		t.Errorf("повторы пометки не свелись к одной: %v", r)
	}

	// Постмортем 20.2: ~20 одинаковых «не встал в день» на один слот — не больше одной (слот встал — ни одной).
	var ahead string
	for k, sl := range by {
		if dateOf(sl) == "2026-11-21" {
			ahead = k
			break
		}
	}
	if ahead == "" {
		t.Fatalf("нет слота в субботу: %v", by)
	}
	fail := fmt.Sprintf(`{"code":"project_fail","params":{"slot":%q,"error":"bad_day"}}`, ahead)
	set("[" + strings.Repeat(fail+",", 19) + fail + "]")
	plans.Tick(h.db)
	if r := objs(h.approved()["rebuild"]); len(r) > 1 {
		t.Errorf("20 одинаковых project_fail не свелись к одной: %v", r)
	}
}
