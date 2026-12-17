package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// Баги логики после релиза 20 (docs/релиз-20/итог-корнер-кейсов-qa.md).

// S1 (WP-74): день заготовки, открытый заранее, пустой — «Готовок пока нет», хотя план пишет «готовится в день
// заготовки». Готовка вставала в день заготовки, только когда заводили день еды, которая её ест.
func TestWeekPlanPrepDayOpenedAhead(t *testing.T) {
	s := &wp{twice: newTwice(t, "wp-prep-ahead")}
	withNow(t, "2026-11-19T07:00:00Z") // чт: заведены дни до ср 25
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	dinner := s.dishType(s.o, "Ужин")
	stew := s.recipeOfType("Рагу", "Говядина — 200 г", uint(dinner))
	s.db.Model(&models.Recipe{}).Where("id = ?", stew).Updates(map[string]any{"make_ahead": true, "freezer_ok": true,
		"freezer_months": 2, "fridge_days": 3})
	s.prepRoutine(5) // пт 12:30–14:00
	s.twice.routine(s.o, map[string]any{"kind": "food", "title": "Ужин из запаса", "repeat_kind": "weekdays", "weekdays": []int{6},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"19:00"}, "feed_mode": "stock",
		"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": dinner, "servings": 2}}})
	plan := s.approve(s.build("2026-11-23", 0))
	sat := slotOf(plan, "2026-11-28")
	if sat == nil || sat["recipe_name"] != "Рагу" || !strings.Contains(str(sat["source"]), "part") {
		t.Fatalf("план: ужин сб из дня заготовки пт: %v", sat)
	}

	// Пт 27 открыли заранее (сб 28 ещё не заведён): в дне заготовки — рагу на субботу.
	if got := s.cooksOf(s.o, s.prepID("2026-11-27")); !strings.HasPrefix(got, "Рагу 2 planned") || !strings.Contains(got, "2026-11-28") {
		t.Fatalf("день заготовки, открытый заранее: %q", got)
	}
	var flagged models.WeekPlan
	s.db.Where("organization_id = ? AND week = ? AND state = ?", s.o.Org, "2026-11-23", models.PlanApproved).First(&flagged)
	if flagged.NeedsRebuild {
		t.Errorf("открытие дня заготовки пометило план: %s", flagged.Rebuild)
	}
}

// RT-75: обед делят на «в будни» и «в выходные» вечером, когда время обеда сегодня уже прошло (QA релиза 20,
// перепроверка 2). Сегодняшнее блюдо переходит к новому обеду в то же время — и тогда, когда новая еда встала без
// блюда (её время прошло, подбирать нечего), а не только когда ей уже подобрали своё.
func TestRoutineSplitAfterMealTime(t *testing.T) {
	for _, autoplan := range []bool{false, true} {
		t.Run(fmt.Sprintf("автоплан=%v", autoplan), func(t *testing.T) {
			x := newSoupHome(t, fmt.Sprintf("rtlate%v", autoplan))
			if autoplan {
				x.e.expect("автоплан", x.e.do(req{method: "PUT", path: "/admin/api/kitchen-rules", token: x.hm.o.Token,
					org: x.hm.o.Org, body: map[string]any{"autoplan": true}}), 200)
			}
			old := x.e.routine(x.hm.o, x.lunch("Обед", []int{1, 2, 3, 4, 5, 6, 7}, 2))
			if autoplan { // неделя утверждена: блюда дней ставит план, прошедшее сегодня он не трогает
				w := x.e.do(req{method: "POST", path: "/admin/api/week-plans/build", token: x.hm.o.Token, org: x.hm.o.Org,
					body: map[string]any{"week": "2026-11-30", "version": 0}})
				x.e.expect("план", w, 200)
				p := x.e.json(w)
				x.e.expect("утвердить", x.e.do(req{method: "POST", path: fmt.Sprintf("/admin/api/week-plans/%.0f/approve", p["id"]),
					token: x.hm.o.Token, org: x.hm.o.Org, body: map[string]any{"version": p["version"]}}), 200)
			}
			was := x.soupOn(lunchDay, "Обед")
			if was <= 0 {
				t.Fatalf("сегодняшний обед без супа: %v", was)
			}
			withNow(t, "2026-12-05T20:00:00Z") // сб вечер: обед в 13:00 прошёл
			x.e.routine(x.hm.o, x.lunch("Обед в будни", []int{1, 2, 3, 4, 5}, 2))
			x.e.routine(x.hm.o, x.lunch("Обед в выходные", []int{6, 7}, 2))
			x.e.expect("удалить старый обед", x.e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/routines/%v", old),
				token: x.hm.o.Token, org: x.hm.o.Org}), 200)
			if got := x.soupOn(lunchDay, "Обед в выходные"); got != was {
				t.Fatalf("сегодняшний обед после деления: был «%s», стал %v", x.rec[was], got)
			}
		})
	}
}

// TWICE-19: «На несколько раз» из детской еды, где стоит недетское блюдо (QA релиза 20): источник помечен «малышу
// нельзя» (salty в ответе вариантов), поставить части — 400 salty. Отменить уже стоящее можно. «Малышу можно» — как раньше.
func TestPartsKidSourceSalty(t *testing.T) {
	s := newTwice(t, "parts-kid-src")
	curry := s.recipe("Карри", "Курица — 150 г\nСоль")
	ragu := s.recipe("Рагу", "Говядина — 200 г")
	s.db.Model(&models.Recipe{}).Where("id = ?", ragu).Update("kid_ok", true)
	monKid := s.kidMeal(0, "Ужин малыша", "17:30", curry)
	tue := s.mealAt(1, "Обед", "13:00", ragu, 2)
	tueKid := s.kidMeal(1, "Ужин малыша", "17:30", ragu)

	opts := s.must("GET", fmt.Sprintf("/tasks/%d/batch-days?recipe_id=%d", monKid.ID, curry), nil)
	if opts["salty"] != true {
		t.Errorf("карри в детской еде — источник не помечен: %v", opts)
	}
	if r := s.setParts(monKid.ID, curry, tue.ID); r["_code"] != 400 || r["code"] != "salty" {
		t.Fatalf("на несколько раз из недетского блюда малыша: %v", r)
	}
	s.wantDishes("обед вт свой", tue.ID, "Рагу")
	if r := s.setParts(monKid.ID, curry); r["_code"] != 200 {
		t.Errorf("на один раз (ничего не откладываем) — можно: %v", r)
	}
	if opts := s.must("GET", fmt.Sprintf("/tasks/%d/batch-days?recipe_id=%d", tueKid.ID, ragu), nil); opts["salty"] == true {
		t.Errorf("рагу «малышу можно» помечено: %v", opts)
	}
}

// A6 (WP-75): черновик недели не видел новые еды (и держал удалённые), пока в нём ничего не поправили: сверка после
// правок шла только по утверждённым планам. Теперь черновик дособирается сам, блюда остальных слотов — как были.
func TestWeekPlanDraftFollowsMeals(t *testing.T) {
	h := newGoneHome(t, "wp-draft-meals")
	draft := h.build("2026-11-23", 0)
	before := map[string]any{}
	for k, sl := range slotsBy(draft) {
		before[k] = sl["recipe_id"]
	}
	snack := h.twice.routine(h.o, map[string]any{"kind": "food", "title": "Полдник", "repeat_kind": "weekdays",
		"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{"16:00"},
		"assigned_to_user_id": h.h.UserID, "dishes": []map[string]any{{"dish_type_id": h.dinner, "servings": 2}}})
	h.del(h.lunch)

	got, ok := h.weekPlans(h.o, "2026-11-23")["draft"].(map[string]any)
	if !ok {
		t.Fatal("черновик недели 23 пропал")
	}
	snacks, lunches, kept, same := 0, 0, 0, 0
	for k, sl := range slotsBy(got) {
		switch routineOf(sl) {
		case snack:
			snacks++
		case h.lunch:
			lunches++
		default:
			if r, ok := before[k]; ok {
				kept++
				if fmt.Sprint(r) == fmt.Sprint(sl["recipe_id"]) {
					same++
				}
			}
		}
	}
	if snacks != 6 || lunches != 0 {
		t.Errorf("черновик: полдников %d (ждали 6), обедов %d (ждали 0)", snacks, lunches)
	}
	if kept == 0 || same != kept {
		t.Errorf("блюда остальных слотов поменялись: %d из %d те же", same, kept)
	}
}

// e (WP-76, теперь WP-88) снят 17.12.2026: с 16.12 любое блюдо можно дать малышу (fa68d5c1, FeedsKid всегда true),
// поэтому «блюдо не для малыша» при утверждении больше не бывает. Кейс заменён WP-85.

