package server

import (
	"encoding/json"
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
)

// Прод 12.12.2026: владелица утвердила неделю и удалила три еды малыша — утверждённый план получил ~16 slot_gone, и
// вся неделя просила «пересобрать». Убрать еду (удалить регулярную, пауза, «Не делать», убрать блюдо) не ломает
// остальной план: слоты этой еды уходят, готовки, что их кормили, становятся меньше или уходят, остальное как было.
// Краевые случаи — docs/релиз-20/корнер-кейсы-план.md (A–D); разбор готовок без базы — internal/plans/pruned_test.go.

// goneHome — дом newWP (ужин пн–сб 19:00) и, как у владелицы: семейный завтрак 08:00, «Alice 1» 07:30 — часть
// завтрака до соли (from_meal), «Alice 3» 11:30 — своя готовка, обед 13:00; всё пн–сб, неделя 16.11 утверждена,
// дни заведены до 22.11.
type goneHome struct {
	*wp
	breakfast, alice1, alice3, lunch float64
	plan                             map[string]any
}

func newGoneHome(t *testing.T, tag string) *goneHome {
	h := &goneHome{wp: newWP(t, tag, false)}
	s := h.wp
	bType := s.dishType(s.o, "Завтрак")
	for _, n := range []string{"Каша", "Сырники", "Омлет", "Оладьи"} {
		s.recipeOfType(n, "Мука — 100 г", uint(bType))
	}
	s.db.Model(&models.Recipe{}).Where("organization_id = ?", s.o.Org).Update("kid_ok", true)
	mk := func(title, at string, dishType, servings float64, extra map[string]any) float64 {
		body := map[string]any{"kind": "food", "title": title, "repeat_kind": "weekdays",
			"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{at},
			"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": dishType, "servings": servings}}}
		for k, v := range extra {
			body[k] = v
		}
		return s.twice.routine(s.o, body)
	}
	h.breakfast = mk("Завтрак", "08:00", bType, 2, nil)
	h.alice1 = mk("Alice 1", "07:30", bType, 0.5, map[string]any{"for_kid": true, "feed_mode": "from_meal",
		"feed_from_routine_id": h.breakfast})
	h.alice3 = mk("Alice 3", "11:30", bType, 0.5, map[string]any{"for_kid": true})
	h.lunch = mk("Обед", "13:00", s.dinner, 2, nil)
	h.plan = s.approve(s.build("2026-11-16", 0))
	return h
}

func (h *goneHome) del(routine float64) {
	h.t.Helper()
	h.expect("удалить регулярную", h.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/routines/%.0f", routine),
		token: h.o.Token, org: h.o.Org}), 200)
}

func (h *goneHome) pause(routine float64, on bool) {
	h.t.Helper()
	h.must("PATCH", fmt.Sprintf("/routines/%.0f/active", routine), map[string]any{"active": !on})
}

// skipDay — «Не делать» еды регулярной routine в день date (как в приложении: убрать задачу дня).
func (h *goneHome) skipDay(routine float64, date string) {
	h.t.Helper()
	for _, x := range h.dayTasks(h.o, date) {
		if x["routine_id"] == routine {
			h.expect("«Не делать»", h.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/custom-tasks/%.0f", x["id"]),
				token: h.o.Token, org: h.o.Org}), 200)
			return
		}
	}
	h.t.Fatalf("нет еды %v в %s", routine, date)
}

func (h *goneHome) approved() map[string]any {
	h.t.Helper()
	p, _ := h.weekPlans(h.o, "2026-11-16")["approved"].(map[string]any)
	if p == nil {
		h.t.Fatal("нет утверждённого плана")
	}
	return p
}

// keyOf — «рутина/дата/время/номер» слота или части.
func keyOf(k map[string]any) string {
	return fmt.Sprintf("%.0f/%v/%v/%.0f", k["routine_id"], k["date"], k["time"], k["position"])
}

func slotsBy(p map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, sl := range objs(p["slots"]) {
		out[keyOf(sl["key"].(map[string]any))] = sl
	}
	return out
}

func routineOf(sl map[string]any) float64 { return sl["key"].(map[string]any)["routine_id"].(float64) }
func dateOf(sl map[string]any) string     { return sl["key"].(map[string]any)["date"].(string) }

// wantClean — план утверждён, без «нужно пересобрать»; с from слотов регулярных gone нет; слоты остальных регулярных с
// from — те же блюда, что в before; каждая часть готовки — в слоте плана, и слот берёт еду из этой готовки; итог
// готовки — сумма частей и пакетов.
func wantClean(t *testing.T, before, after map[string]any, from string, gone ...float64) {
	t.Helper()
	wantCleanBut(t, before, after, from, func(sl map[string]any) bool {
		for _, g := range gone {
			if routineOf(sl) == g {
				return true
			}
		}
		return false
	})
}

// wantCleanBut — wantClean, где ушедшие слоты (с from) — те, для которых isGone.
func wantCleanBut(t *testing.T, before, after map[string]any, from string, isGone func(map[string]any) bool) {
	t.Helper()
	if after["state"] != "approved" || after["needs_rebuild"] != false {
		t.Fatalf("план: %v, needs_rebuild %v, %v", after["state"], after["needs_rebuild"], after["rebuild"])
	}
	now := slotsBy(after)
	for k, sl := range now {
		if isGone(sl) && dateOf(sl) >= from {
			t.Errorf("слот убранной еды остался: %s", k)
		}
	}
	for k, sl := range slotsBy(before) {
		if isGone(sl) || dateOf(sl) < from {
			continue
		}
		if got := now[k]; got == nil || got["recipe_id"] != sl["recipe_id"] {
			t.Errorf("слот %s поменялся: был %v, стал %v", k, sl["recipe_name"], got)
		}
	}
	for _, c := range objs(after["cooks"]) {
		var total float64
		for _, part := range objs(c["parts"]) {
			total += part["servings"].(float64)
			key := keyOf(part["slot"].(map[string]any))
			sl := now[key]
			if sl == nil {
				t.Errorf("готовка %v кормит слот, которого нет: %s", c["id"], key)
				continue
			}
			if src := sl["source"].(map[string]any); src["cook_id"] != c["id"] {
				t.Errorf("готовка %v кормит %s, а слот берёт из %v", c["id"], key, src)
			}
		}
		for _, pk := range objs(c["packs"]) {
			total += pk["servings"].(float64)
		}
		if c["fixed"] != true && total != c["total"] {
			t.Errorf("готовка %v: итог %v, частей и пакетов %v", c["id"], c["total"], total)
		}
	}
}

func (h *goneHome) noRebuildPush() {
	h.t.Helper()
	var n int64
	h.db.Model(&models.Notification{}).Where("organization_id = ? AND kind = ?", h.o.Org, "plan_rebuild").Count(&n)
	if n != 0 {
		h.t.Errorf("пришло «нужно пересобрать»: %d", n)
	}
}

// A1–A3: удалили «Alice 1» (часть завтрака до соли), «Alice 3» (своя готовка) и обед — как у владелицы. План утверждён
// без «нужно пересобрать», остальные блюда те же; готовка завтрака меньше на детскую часть, блюдо то же; готовки
// «Alice 3» и обеда ушли; пуша «нужно пересобрать» нет.
func TestWeekPlanMealGone(t *testing.T) {
	h := newGoneHome(t, "wp-gone")
	before := h.approved()
	// A1: готовка завтрака (по его слоту) → порций детской части.
	kidPart := map[string]float64{}
	for _, c := range objs(before["cooks"]) {
		for _, part := range objs(c["parts"]) {
			if part["slot"].(map[string]any)["routine_id"] == h.alice1 && c["slot"] != nil {
				kidPart[keyOf(c["slot"].(map[string]any))] = part["servings"].(float64)
			}
		}
	}
	if len(kidPart) == 0 {
		t.Fatalf("«Alice 1» не ест часть завтрака: %v", slots(before))
	}
	cookOf := func(p map[string]any) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, c := range objs(p["cooks"]) {
			if c["slot"] != nil {
				out[keyOf(c["slot"].(map[string]any))] = c
			}
		}
		return out
	}
	h.del(h.alice1)
	h.del(h.alice3)
	h.del(h.lunch)
	after := h.approved()
	wantClean(t, before, after, "2026-11-17", h.alice1, h.alice3, h.lunch)
	was, now := cookOf(before), cookOf(after)
	for k, half := range kidPart {
		if was[k]["date"].(string) < "2026-11-17" {
			continue
		}
		if now[k] == nil || now[k]["total"] != was[k]["total"].(float64)-half || now[k]["recipe_id"] != was[k]["recipe_id"] {
			t.Errorf("A1: готовка завтрака %s: было %v, стало %v", k, was[k], now[k])
		}
	}
	for _, c := range objs(after["cooks"]) {
		if c["slot"] == nil {
			continue
		}
		if r := c["slot"].(map[string]any)["routine_id"]; (r == h.alice3 || r == h.lunch) && c["date"].(string) >= "2026-11-17" {
			t.Errorf("A2: готовка ушедшей еды осталась: %v", c["id"])
		}
	}
	h.noRebuildPush()
	// D1: «Заменить» после этого — 200.
	sl := slotOf(after, "2026-11-20")
	for _, x := range objs(after["slots"]) {
		if routineOf(x) == h.routine && dateOf(x) == "2026-11-20" {
			sl = x
		}
	}
	to := h.other(fmt.Sprint(sl["recipe_name"]))
	h.must("POST", fmt.Sprintf("/week-plans/%.0f/edit", after["id"]), map[string]any{"version": after["version"],
		"action": "replace", "slot": sl["key"], "recipe_id": to})
}

// A7, A8, A11, B2: пауза ужина — слоты ушли; снятие паузы — слоты вернулись с блюдами сами; «Не делать» в один день —
// ушёл только этот день; убрать все еды одного дня — день пустой, остальные не тронуты; новая еда посреди недели
// получает блюда сама. Нигде нет «нужно пересобрать».
func TestWeekPlanMealPauseSkip(t *testing.T) {
	h := newGoneHome(t, "wp-gone-pause")
	before := h.approved()
	h.pause(h.routine, true)
	wantClean(t, before, h.approved(), "2026-11-17", h.routine)
	h.pause(h.routine, false)
	back := h.approved()
	wantClean(t, back, back, "2026-11-17")
	for _, d := range []string{"2026-11-18", "2026-11-21"} {
		found := false
		for _, sl := range objs(back["slots"]) {
			found = found || (routineOf(sl) == h.routine && dateOf(sl) == d && sl["recipe_id"] != nil)
		}
		if !found {
			t.Errorf("A7: после паузы ужина %s нет в плане: %v", d, slots(back))
		}
	}

	// A8: «Не делать» ужин в четверг — ушёл только он.
	before = h.approved()
	h.skipDay(h.routine, "2026-11-19")
	after := h.approved()
	wantCleanBut(t, before, after, "2026-11-17", func(sl map[string]any) bool {
		return routineOf(sl) == h.routine && dateOf(sl) == "2026-11-19"
	})
	for k, sl := range slotsBy(after) {
		if routineOf(sl) == h.routine && dateOf(sl) == "2026-11-19" {
			t.Errorf("A8: ужин 19.11 в плане: %s", k)
		}
	}
	if len(objs(after["slots"])) != len(objs(before["slots"]))-1 {
		t.Errorf("A8: ушло слотов %d, ждали 1", len(objs(before["slots"]))-len(objs(after["slots"])))
	}

	// A11: все еды пятницы.
	before = h.approved()
	for _, r := range []float64{h.alice1, h.breakfast, h.alice3, h.lunch, h.routine} {
		h.skipDay(r, "2026-11-20")
	}
	after = h.approved()
	wantCleanBut(t, before, after, "2026-11-17", func(sl map[string]any) bool { return dateOf(sl) == "2026-11-20" })
	for k, sl := range slotsBy(after) {
		if dateOf(sl) == "2026-11-20" {
			t.Errorf("A11: в пятнице остался слот %s", k)
		}
	}
	for k, sl := range slotsBy(before) {
		if dateOf(sl) != "2026-11-20" && slotsBy(after)[k] == nil {
			t.Errorf("A11: ушёл слот другого дня %s", k)
		}
	}

	// B2: новая еда посреди утверждённой недели.
	before = h.approved()
	snack := h.twice.routine(h.o, map[string]any{"kind": "food", "title": "Перекус", "repeat_kind": "weekdays",
		"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{"16:00"},
		"assigned_to_user_id": h.h.UserID, "dishes": []map[string]any{{"dish_type_id": h.dinner, "servings": 1}}})
	after = h.approved()
	wantClean(t, before, after, "2026-11-17")
	got := 0
	for _, sl := range objs(after["slots"]) {
		if routineOf(sl) == snack && dateOf(sl) >= "2026-11-17" && sl["recipe_id"] != nil {
			got++
		}
	}
	if got == 0 {
		t.Errorf("B2: новой еды нет в плане: %v", slots(after))
	}
	h.noRebuildPush()
}

// A9: сделанное и прошлое не меняются — среда; ужин среды отмечен сделанным; пауза ужина убирает четверг–субботу,
// а пн–ср остаются как были.
func TestWeekPlanMealGoneKeepsDone(t *testing.T) {
	h := newGoneHome(t, "wp-gone-done")
	withNow(t, "2026-11-18T10:00:00Z")
	task, _ := h.dinnerOn("2026-11-18")
	h.expect("сделано", h.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%d/complete", task), token: h.h.Token,
		org: h.h.Org}), 200)
	before := h.approved()
	h.pause(h.routine, true)
	after := h.approved()
	wantClean(t, before, after, "2026-11-19", h.routine)
	now := slotsBy(after)
	for k, sl := range slotsBy(before) {
		if routineOf(sl) == h.routine && dateOf(sl) <= "2026-11-18" {
			if got := now[k]; got == nil || got["recipe_id"] != sl["recipe_id"] {
				t.Errorf("A9: прошлое или сделанное %s поменялось: %v", k, got)
			}
		}
	}
}

// C4: убранный рецепт и удалённая еда в одной неделе — оба исправлены за раз.
func TestWeekPlanMealGoneAndRecipeRemoved(t *testing.T) {
	h := newGoneHome(t, "wp-gone-recipe")
	before := h.approved()
	var x float64
	for _, sl := range objs(before["slots"]) {
		if routineOf(sl) == h.routine && dateOf(sl) == "2026-11-21" {
			x = sl["recipe_id"].(float64)
		}
	}
	h.del(h.lunch)
	h.rate(uint(x), 1)
	after := h.approved()
	if after["needs_rebuild"] != false {
		t.Fatalf("C4: %v", after["rebuild"])
	}
	for _, sl := range objs(after["slots"]) {
		if routineOf(sl) == h.lunch && dateOf(sl) >= "2026-11-17" {
			t.Errorf("C4: слот обеда остался: %v", sl["key"])
		}
		if sl["recipe_id"] == x && dateOf(sl) >= "2026-11-17" {
			t.Errorf("C4: убранный рецепт в плане: %v", sl["key"])
		}
	}
}

// План, помеченный раньше (на проде: slot_gone по удалённым еде, регулярной уже нет), лечится сам обходом Tick:
// слоты уходят, пометки снимаются. slot_edited по слоту, чьё блюдо в дне уже закреплено, — тоже.
func TestWeekPlanGoneFlagHeals(t *testing.T) {
	h := newGoneHome(t, "wp-gone-heal")
	before := h.approved()
	id := uint(before["id"].(float64))
	var slotRows []models.WeekPlanSlot
	var cookRows []models.WeekPlanCook
	h.db.Where("week_plan_id = ?", id).Find(&slotRows)
	h.db.Where("week_plan_id = ?", id).Find(&cookRows)
	h.del(h.alice3)
	h.del(h.lunch)
	// Как было до исправления: план тот же, что до удаления, и помечен slot_gone по каждому слоту ушедших еды
	// и slot_edited по ужину четверга.
	var reasons []map[string]any
	for _, sl := range slotRows {
		key := fmt.Sprintf("%d/%s/%s/%d", sl.RoutineID, sl.Date.Format("2006-01-02"), sl.Time, sl.Position)
		if float64(sl.RoutineID) == h.alice3 || float64(sl.RoutineID) == h.lunch {
			reasons = append(reasons, map[string]any{"code": plans.RebuildSlotGone, "params": map[string]any{"slot": key}})
		}
		if float64(sl.RoutineID) == h.routine && sl.Date.Format("2006-01-02") == "2026-11-19" {
			reasons = append(reasons, map[string]any{"code": plans.RebuildSlotEdited, "params": map[string]any{"slot": key,
				"recipe_id": sl.RecipeID}})
		}
	}
	raw, _ := json.Marshal(reasons)
	h.db.Where("week_plan_id = ?", id).Delete(&models.WeekPlanSlot{})
	h.db.Where("week_plan_id = ?", id).Delete(&models.WeekPlanCook{})
	h.db.Create(&slotRows)
	h.db.Create(&cookRows)
	h.db.Model(&models.WeekPlan{}).Where("id = ?", id).Updates(map[string]any{"needs_rebuild": true, "rebuild": string(raw)})
	if pl := h.approved(); pl["needs_rebuild"] != true {
		t.Fatalf("не помечен: %v", pl["rebuild"])
	}
	plans.Tick(h.db)
	wantClean(t, before, h.approved(), "2026-11-17", h.alice3, h.lunch)
	h.noRebuildPush()
}

// Удалили обед — блюдо обеда не переходит к сегодняшним приёмам пищи того же типа блюда, заведённым раньше
// (routines.Handover, 12.12.2026): ни давно (ужин), ни за 10 минут до удаления (завтрак), ни когда только что
// завели две новые — неясно, какая из них вместо обеда, ни новая в другое время. Одна новая в то же время,
// заведённая только что, — получает (деление обеда, как в TestRoutineSplitKeepsTodaySoup).
func TestDeleteMealKeepsOtherTodayDish(t *testing.T) {
	for _, c := range []struct {
		name  string
		ages  []string // возраст новых регулярных «Завтрак», «Перекус»…
		moved bool     // блюдо обеда перешло к «Завтраку»
	}{
		{"завтрак_за_10_минут", []string{"10 minutes"}, false},
		{"две_новые", []string{"0 seconds", "0 seconds"}, false},
		{"одна_новая_в_другое_время", []string{"0 seconds"}, false},
		{"одна_новая_в_то_же_время", []string{"0 seconds"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newWP(t, "rm-meal-ho-"+c.name, false)
			mk := func(title, at string) float64 {
				return s.twice.routine(s.o, map[string]any{"kind": "food", "title": title, "repeat_kind": "weekdays",
					"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{at},
					"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": s.dinner, "servings": 2}}})
			}
			lunch := mk("Обед", "13:00")
			// Задачу обеда на сегодня завели 3 часа назад, ужин — 2 часа назад.
			s.db.Exec("UPDATE schedule_tasks SET created_at = created_at - interval '3 hours' WHERE routine_id = ?", uint(lunch))
			s.db.Exec("UPDATE routines SET created_at = created_at - interval '2 hours' WHERE id = ?", uint(s.routine))
			titles := []string{"Завтрак", "Перекус"}
			for i, age := range c.ages {
				at := fmt.Sprintf("%02d:00", 8+2*i)
				if c.moved {
					at = "13:00" // в то же время, что обед: обед заменили новым
				}
				id := mk(titles[i], at)
				s.db.Exec("UPDATE routines SET created_at = created_at - ?::interval WHERE id = ?", age, uint(id))
			}
			today := func() map[string]string {
				out := map[string]string{}
				for _, x := range s.dayTasks(s.o, "2026-11-16") {
					out[fmt.Sprint(x["title"])] = s.dishes(uint(x["id"].(float64)))
				}
				return out
			}
			before := today()
			if before["Завтрак"] == "" || before["Ужин"] == "" || before["Обед"] == "" || before["Обед"] == before["Завтрак"] {
				t.Fatalf("сегодня: %v", before)
			}
			s.expect("удалить обед", s.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/routines/%.0f", lunch),
				token: s.o.Token, org: s.o.Org}), 200)
			want := map[string]string{}
			for k, v := range before {
				want[k] = v
			}
			delete(want, "Обед")
			if c.moved {
				want["Завтрак"] = before["Обед"]
			}
			if got := today(); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("удалили обед — сегодня: было %v, ждали %v, стало %v", before, want, got)
			}
		})
	}
}
