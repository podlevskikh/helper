package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
)

// CR-20 (прод 14–18.12.2026, дом «Cyprus»): неделя утверждена 12.12, 14.12 в 07:31 «Обновить меню» (POST
// week-plans/build) собрало рядом черновик заново: он поменял блюда утверждённой недели, в том числе прошедших дней,
// и до конца недели висела плашка «В меню есть изменения». Черновик рядом с утверждённым планом берёт его блюда как
// есть, заново ставит только новую еду; ничего не отличается с сегодняшнего дня — черновика нет; «Оставить как было»
// убирает черновик. Кейсы WP-91, WP-92.

// cr20Home — goneHome, неделя 23.11 утверждена в чт 19.11; потом завели «Второй завтрак» пн и пт 10:00 (новая еда,
// как завтрак 18.12 на проде).
type cr20Home struct {
	*goneHome
	next   map[string]any // утверждённый план недели 23.11
	second float64        // «Второй завтрак»
}

func newCR20Home(t *testing.T, tag string) *cr20Home {
	h := &cr20Home{goneHome: newGoneHome(t, tag)}
	withNow(t, "2026-11-19T07:00:00Z")
	h.next = h.approve(h.build("2026-11-23", 0))
	return h
}

func (h *cr20Home) addSecondBreakfast() {
	h.t.Helper()
	var dt models.DishType
	h.db.Where("organization_id = ? AND name = ?", h.o.Org, "Завтрак").First(&dt)
	h.second = h.twice.routine(h.o, map[string]any{"kind": "food", "title": "Второй завтрак", "repeat_kind": "weekdays",
		"weekdays": []int{1, 5}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{"10:00"},
		"assigned_to_user_id": h.h.UserID, "dishes": []map[string]any{{"dish_type_id": float64(dt.ID), "servings": 2}}})
}

// dropFromApproved — снимок прода: новой еды date в утверждённом плане нет (сверка её не взяла, «нужно пересобрать»).
func (h *cr20Home) dropFromApproved(date string) {
	h.t.Helper()
	row := h.approvedRow23()
	h.db.Where("week_plan_id = ? AND routine_id = ? AND date = ?", row.ID, uint(h.second), date).Delete(&models.WeekPlanSlot{})
	h.db.Where("week_plan_id = ? AND slot_routine_id = ? AND date = ?", row.ID, uint(h.second), date).Delete(&models.WeekPlanCook{})
	h.db.Model(&models.WeekPlan{}).Where("id = ?", row.ID).Updates(map[string]any{"needs_rebuild": true,
		"rebuild": fmt.Sprintf(`[{"code":"slot_new","params":{"slot":"%.0f/%s/10:00/1"}}]`, h.second, date)})
}

func (h *cr20Home) approvedRow23() models.WeekPlan {
	var row models.WeekPlan
	h.db.Where("organization_id = ? AND week = ? AND state = ?", h.o.Org, "2026-11-23", models.PlanApproved).First(&row)
	return row
}

func (h *cr20Home) week23() (draft, approved map[string]any) {
	h.t.Helper()
	m := h.weekPlans(h.o, "2026-11-23")
	draft, _ = m["draft"].(map[string]any)
	approved, _ = m["approved"].(map[string]any)
	if approved == nil {
		h.t.Fatal("нет утверждённого плана недели 23.11")
	}
	return draft, approved
}

// sameDishesFrom — у каждого слота утверждённого плана с from то же блюдо и порции в черновике.
func sameDishesFrom(t *testing.T, approved, draft map[string]any, from string) {
	t.Helper()
	got := slotsBy(draft)
	for k, a := range slotsBy(approved) {
		if dateOf(a) < from {
			continue
		}
		d := got[k]
		if d == nil || fmt.Sprint(d["recipe_id"]) != fmt.Sprint(a["recipe_id"]) || fmt.Sprint(d["servings"]) != fmt.Sprint(a["servings"]) {
			t.Errorf("черновик поменял блюдо утверждённого плана %s: было %v, стало %v", k, a["recipe_name"], d)
		}
	}
}

// WP-91 (сервер): «Обновить меню» у утверждённой недели, где ничего не поменялось, — черновика нет, ответ — сам
// утверждённый план. Неделя без утверждённого плана — черновик, как раньше (REG-00).
func TestWeekPlanRebuildApprovedNoChange(t *testing.T) {
	h := newCR20Home(t, "cr20-same")
	withNow(t, "2026-11-25T07:00:00Z") // ср: пн и вт прошли
	_, ap := h.week23()
	got := h.build("2026-11-23", ap["version"])
	if got["state"] != models.PlanApproved || fmt.Sprint(got["id"]) != fmt.Sprint(ap["id"]) {
		t.Fatalf("пересборка без изменений: ждали утверждённый план %v, пришёл %v %v", ap["id"], got["state"], got["id"])
	}
	if d, _ := h.week23(); d != nil {
		t.Fatalf("черновик без причины: %v", slots(d))
	}
	// Неделя без утверждённого плана: черновик собирается как раньше.
	if p := h.build("2026-11-30", 0); p["state"] != models.PlanDraft {
		t.Fatalf("неделя без плана: %v", p["state"])
	}
}

// WP-91, WP-92 (сервер): снимок прода — утверждённый план, потом новая еда (в утверждённом её нет), сегодня середина
// недели. Черновик держит блюда утверждённого, заполняет только новую еду, прошлые дни не трогает; «Оставить как
// было» убирает черновик; новая еда прошла — черновик уходит сам.
func TestWeekPlanDraftBesideApproved(t *testing.T) {
	h := newCR20Home(t, "cr20-beside")
	h.addSecondBreakfast()
	h.dropFromApproved("2026-11-27")
	withNow(t, "2026-11-25T07:00:00Z") // ср: пн и вт прошли
	_, ap := h.week23()
	if slotsBy(ap)[fmt.Sprintf("%.0f/2026-11-27/10:00/1", h.second)] != nil {
		t.Fatal("снимок: новой еды пт 27.11 в утверждённом плане быть не должно")
	}

	d := h.build("2026-11-23", ap["version"])
	if d["state"] != models.PlanDraft {
		t.Fatalf("новая еда — ждали черновик: %v", d["state"])
	}
	sameDishesFrom(t, ap, d, "2026-11-23") // и прошлые дни, и будущие — как в утверждённом
	nw := slotsBy(d)[fmt.Sprintf("%.0f/2026-11-27/10:00/1", h.second)]
	if nw == nil || nw["recipe_id"] == nil {
		t.Fatalf("новая еда пт 27.11 без блюда: %v", nw)
	}

	// SyncDrafts (правка распорядка) — тоже от утверждённого: блюдо, которое черновик сменил сам, возвращается.
	dinner := h.draftDinner("2026-11-26")
	other := h.otherDinner(dinner.recipe)
	h.db.Model(&models.WeekPlanSlot{}).Where("id = ?", dinner.slotID).Update("recipe_id", other)
	h.db.Model(&models.WeekPlanCook{}).Where("week_plan_id = ? AND key = ?", dinner.plan, dinner.cook).Update("recipe_id", other)
	plans.SyncDrafts(h.db, h.o.Org)
	d, _ = h.week23()
	if d == nil {
		t.Fatal("SyncDrafts убрал черновик с новой едой")
	}
	sameDishesFrom(t, ap, d, "2026-11-25")

	// «Оставить как было»: помощница не может, владелица — черновика нет, утверждённый как был.
	path := fmt.Sprintf("/week-plans/%.0f/discard", d["id"])
	if m := h.api(h.h, "POST", path, map[string]any{"version": d["version"]}); m["_code"] != 403 {
		t.Fatalf("помощница убрала черновик: %v", m["_code"])
	}
	if m := h.api(h.o, "POST", fmt.Sprintf("/week-plans/%.0f/discard", ap["id"]), map[string]any{"version": ap["version"]}); m["_code"] != 400 || m["code"] != "bad_state" {
		t.Fatalf("«Оставить как было» у утверждённого плана: %v", m["_code"])
	}
	if m := h.api(h.o, "POST", path, map[string]any{"version": 999}); m["_code"] != 409 {
		t.Fatalf("старая версия: %v", m["_code"])
	}
	kept := h.must("POST", path, map[string]any{"version": d["version"]})
	if kept["state"] != models.PlanApproved || fmt.Sprint(kept["id"]) != fmt.Sprint(ap["id"]) {
		t.Fatalf("«Оставить как было» вернул %v %v", kept["state"], kept["id"])
	}
	if d2, ap2 := h.week23(); d2 != nil || fmt.Sprint(ap2["version"]) != fmt.Sprint(ap["version"]) {
		t.Fatalf("после «Оставить как было»: черновик %v, версия утверждённого %v (была %v)", d2 != nil, ap2["version"], ap["version"])
	}

	// Новая еда прошла (сб 28.11): черновик с сегодняшнего дня равен утверждённому — обход планировщика его убирает.
	h.build("2026-11-23", ap["version"])
	withNow(t, "2026-11-28T07:00:00Z")
	h.runPlans(1)
	if d, _ := h.week23(); d != nil {
		t.Fatalf("черновик, равный утверждённому с сегодня, остался: %v", slots(d))
	}
}

type draftSlot struct {
	slotID, plan uint
	recipe       uint
	cook         string
}

// draftDinner — ужин дня в черновике недели 23.11.
func (h *cr20Home) draftDinner(date string) draftSlot {
	h.t.Helper()
	var row models.WeekPlan
	h.db.Where("organization_id = ? AND week = ? AND state = ?", h.o.Org, "2026-11-23", models.PlanDraft).First(&row)
	var sl models.WeekPlanSlot
	h.db.Where("week_plan_id = ? AND routine_id = ? AND date = ?", row.ID, uint(h.routine), date).First(&sl)
	if sl.ID == 0 || sl.RecipeID == nil || sl.CookKey == "" {
		h.t.Fatalf("нет ужина %s в черновике: %+v", date, sl)
	}
	return draftSlot{slotID: sl.ID, plan: row.ID, recipe: *sl.RecipeID, cook: sl.CookKey}
}

func (h *cr20Home) otherDinner(not uint) uint {
	var ids []uint
	h.db.Model(&models.Recipe{}).Where("organization_id = ? AND dish_type_id = ? AND id <> ?", h.o.Org, uint(h.dinner), not).
		Order("id").Pluck("id", &ids)
	if len(ids) == 0 {
		h.t.Fatal("нет другого рецепта ужина")
	}
	return ids[0]
}

// WP-92 (MCP): edit_week_plan action discard — «Оставить как было» в два шага; утверждённый план не убирается.
func TestMCPWeekPlanDiscard(t *testing.T) {
	s := newMCPWP(t, "mcp-wp-discard")
	ap := s.approve(s.build("2026-11-16", 0))
	// Снимок прода: еды сб 21.11 в утверждённом плане нет — «Обновить меню» даёт черновик, который её заполняет.
	var row models.WeekPlan
	s.db.Where("organization_id = ? AND week = ? AND state = ?", s.o.Org, "2026-11-16", models.PlanApproved).First(&row)
	s.db.Where("week_plan_id = ? AND date = ?", row.ID, "2026-11-21").Delete(&models.WeekPlanSlot{})
	s.db.Where("week_plan_id = ? AND date = ?", row.ID, "2026-11-21").Delete(&models.WeekPlanCook{})
	ap = s.weekPlans(s.o, "2026-11-16")["approved"].(map[string]any)
	d := s.build("2026-11-16", ap["version"])
	if d["state"] != models.PlanDraft {
		t.Fatalf("ждали черновик рядом с утверждённым: %v", d["state"])
	}

	s.fails(s.tok, "bad_state", "edit_week_plan", map[string]any{"plan_id": ap["id"], "version": ap["version"], "action": "discard"})
	first, done := s.confirmWith(s.tok, "edit_week_plan", map[string]any{"plan_id": d["id"], "version": d["version"], "action": "discard"})
	if !strings.Contains(str(first), "approved plan of the week and the days stay") {
		t.Errorf("подтверждение не говорит, что утверждённый остаётся: %v", first)
	}
	if p, _ := done["plan"].(map[string]any); p == nil || p["state"] != models.PlanApproved || fmt.Sprint(p["id"]) != fmt.Sprint(ap["id"]) {
		t.Fatalf("discard вернул не утверждённый план: %v", done)
	}
	if w := s.call(s.tok, "get_week_plan", map[string]any{"week": "2026-11-16"}); w["draft"] != nil || w["approved"] == nil {
		t.Fatalf("после discard: %v", w)
	}
}

// draftBeside — черновик недели week рядом с утверждённым approved (CR-20: только с причиной). Причина — новая еда
// «Поздний ужин» сб 21:00, которой в утверждённом плане нет (как на проде: сверка её не взяла), черновик её ставит.
// Слоты ужина в 19:00 идут в плане раньше: slotOf(…, дата) по-прежнему находит ужин.
func (s *wp) draftBeside(week string, approved map[string]any) map[string]any {
	s.t.Helper()
	late := s.twice.routine(s.o, map[string]any{"kind": "food", "title": "Поздний ужин", "repeat_kind": "weekdays", "weekdays": []int{6},
		"start_date": week, "time_mode": "exact", "times": []string{"21:00"}, "assigned_to_user_id": s.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": s.dinner, "servings": 2}}})
	var row models.WeekPlan
	s.db.Where("organization_id = ? AND week = ? AND state = ?", s.o.Org, week, models.PlanApproved).First(&row)
	s.db.Where("week_plan_id = ? AND routine_id = ?", row.ID, uint(late)).Delete(&models.WeekPlanSlot{})
	s.db.Where("week_plan_id = ? AND slot_routine_id = ?", row.ID, uint(late)).Delete(&models.WeekPlanCook{})
	var v int
	s.db.Model(&models.WeekPlan{}).Where("id = ?", row.ID).Pluck("version", &v)
	d := s.build(week, v)
	if d["state"] != models.PlanDraft {
		s.t.Fatalf("ждали черновик рядом с утверждённым: %v", d["state"])
	}
	return d
}

// rebuildApprove — «Обновить меню» и утвердить. С сегодня ничего не поменялось — черновика нет (CR-20), ответ —
// утверждённый план.
func (s *wp) rebuildApprove(week string, p map[string]any) map[string]any {
	s.t.Helper()
	d := s.build(week, p["version"])
	if d["state"] != models.PlanDraft {
		return d
	}
	return s.approve(d)
}

// Проверка безопасности 115147de: закреплённое в черновике блюдо, рецепт которого потом ушёл из дома (в обход чистки,
// как в week_plan_gone_test / plan_audit), не держится при «Обновить меню» и не попадает в дни после утверждения.
func TestWeekPlanDraftBesidePinGone(t *testing.T) {
	s := newWP(t, "cr20-pin-gone", false)
	ap := s.approve(s.build("2026-11-23", 0))
	d := s.draftBeside("2026-11-23", ap)
	sl := slotOf(d, "2026-11-26")
	to := s.other(fmt.Sprint(sl["recipe_name"]))
	e := s.must("POST", fmt.Sprintf("/week-plans/%.0f/edit", d["id"]), map[string]any{"version": d["version"], "action": "replace",
		"slot": sl["key"], "recipe_id": to})
	if got := slotOf(e, "2026-11-26"); got["recipe_id"] != float64(to) || got["pinned"] != true {
		t.Fatalf("замена в черновике: %v", got)
	}
	s.db.Model(&models.Recipe{}).Where("id = ?", to).Updates(map[string]any{"is_active": false, "removed_reason": "rating", "rating": 1})

	r := s.build("2026-11-23", e["version"])
	if hasRecipe(r, to) {
		t.Fatalf("«Обновить меню»: убранный рецепт %d остался в черновике: %v", to, slotOf(r, "2026-11-26"))
	}
	if r["state"] == models.PlanDraft {
		a := s.approve(r)
		if hasRecipe(a, to) {
			t.Fatalf("утверждение вернуло убранный рецепт %d: %v", to, slotOf(a, "2026-11-26"))
		}
	}
}

// hasRecipe — рецепт id в слотах или готовках плана.
func hasRecipe(p map[string]any, id uint) bool {
	for _, k := range []string{"slots", "cooks"} {
		for _, x := range objs(p[k]) {
			if x["recipe_id"] == float64(id) {
				return true
			}
		}
	}
	return false
}
