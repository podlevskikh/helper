package server

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
)

// Задача 09 автоплана: план недели — источник правды, задачи дней — его проекция. Кейсы WP-26, WP-27, WP-29, WP-30,
// WP-33, RT-68, SHOP-48.

type wp struct {
	*twice
	dinner  float64 // тип блюда «Ужин»
	routine float64
}

// newWP — дом из newTwice (сегодня пн 16.11.2026, помощница отдыхает в вс), ужин пн–сб в 19:00 на 2 порции, пять
// рецептов с продуктами. autoplanFirst — автоплан включён до ужина (дни недели ждут план), иначе дни этой недели
// заведены по-старому (с рецептами), а автоплан включён после.
func newWP(t *testing.T, tag string, autoplanFirst bool) *wp {
	s := &wp{twice: newTwice(t, tag)}
	if autoplanFirst {
		s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	}
	s.dinner = s.dishType(s.o, "Ужин")
	for _, r := range []struct{ name, ingr string }{{"Суп", "Картофель — 2 шт"}, {"Плов", "Рис — 300 г"}, {"Рагу", "Кабачок — 1 шт"},
		{"Паста", "Макароны — 200 г"}, {"Котлеты", "Фарш — 500 г"}} {
		s.recipeOfType(r.name, r.ingr, uint(s.dinner))
	}
	s.routine = s.twice.routine(s.o, map[string]any{"kind": "food", "title": "Ужин", "repeat_kind": "weekdays",
		"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{"19:00"},
		"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": s.dinner, "servings": 2}}})
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	return s
}

// weekPlans — GET /week-plans?week=.
func (s *wp) weekPlans(a acct, week string) map[string]any {
	s.t.Helper()
	m := s.api(a, "GET", "/week-plans?week="+week, nil)
	if m["_code"] != 200 {
		s.t.Fatalf("план недели %s: %v", week, m)
	}
	return m
}

func (s *wp) build(week string, version any) map[string]any {
	s.t.Helper()
	return s.must("POST", "/week-plans/build", map[string]any{"week": week, "version": version})
}

func (s *wp) approve(p map[string]any) map[string]any {
	s.t.Helper()
	return s.must("POST", fmt.Sprintf("/week-plans/%.0f/approve", p["id"]), map[string]any{"version": p["version"]})
}

// slots — «дата время: рецепт» по слотам плана, по порядку.
func slots(p map[string]any) []string {
	out := []string{}
	for _, sl := range objs(p["slots"]) {
		k := sl["key"].(map[string]any)
		out = append(out, fmt.Sprint(k["date"], " ", sl["at"], ": ", sl["recipe_name"]))
	}
	sort.Strings(out)
	return out
}

// slotOf — слот плана на дату (у ужина один слот в день).
func slotOf(p map[string]any, date string) map[string]any {
	for _, sl := range objs(p["slots"]) {
		if sl["key"].(map[string]any)["date"] == date {
			return sl
		}
	}
	return nil
}

// dinnerOn — задача ужина дня и её блюда.
func (s *wp) dinnerOn(date string) (uint, string) {
	s.t.Helper()
	for _, x := range s.dayTasks(s.o, date) {
		if x["title"] == "Ужин" {
			id := uint(x["id"].(float64))
			return id, s.dishes(id)
		}
	}
	return 0, ""
}

// planRow — план по номеру (для проверок после событий).
func (s *wp) plan(id any) map[string]any {
	s.t.Helper()
	m := s.weekPlans(s.o, "2026-11-16")
	for _, k := range []string{"approved", "draft"} {
		if p, ok := m[k].(map[string]any); ok && fmt.Sprint(p["id"]) == fmt.Sprint(id) {
			return p
		}
	}
	s.t.Fatalf("нет плана %v: %v", id, m)
	return nil
}

// WP-27, RT-68, SHOP-48: сборка не трогает показанные блюда; утверждение ставит план в дни (7 дней — сразу, дальние —
// когда заводятся), ничего не пишет в покупки; права.
func TestWeekPlanProjection(t *testing.T) {
	s := newWP(t, "wp-proj", false)
	shown := map[string]string{}
	for _, d := range []string{"2026-11-17", "2026-11-18", "2026-11-19", "2026-11-20", "2026-11-21"} {
		_, shown[d] = s.dinnerOn(d)
		if shown[d] == "" {
			t.Fatalf("%s: ужин без блюда до автоплана", d)
		}
	}
	// Помощница и модератор план не собирают; видят все.
	for _, a := range []acct{s.h, s.m} {
		if r := s.api(a, "POST", "/week-plans/build", map[string]any{"week": "2026-11-16"}); r["_code"] != 403 {
			t.Errorf("собрал не владелец: %v", r)
		}
		s.weekPlans(a, "2026-11-16")
	}
	p := s.build("2026-11-16", 0)
	if p["state"] != "draft" || p["version"] != 1.0 {
		t.Fatalf("черновик: %v", p)
	}
	for d, name := range shown {
		sl := slotOf(p, d)
		if sl == nil || sl["recipe_name"] != name || sl["fixed"] != true || sl["task_id"] == nil {
			t.Errorf("RT-68 %s: показан %q, в плане %v", d, name, sl)
		}
	}
	// Название еды в слоте (экран недели, у помощницы нет права читать рутины).
	if sl := slotOf(p, "2026-11-18"); sl == nil || sl["title"] == "" || sl["title"] == nil {
		t.Errorf("слот без названия еды: %v", sl)
	}
	// Пересборка той же недели — показанное не меняется; старая версия — 409.
	if r := s.api(s.o, "POST", "/week-plans/build", map[string]any{"week": "2026-11-16", "version": 7}); r["_code"] != 409 || r["code"] != "version_conflict" || r["version"] != 1.0 {
		t.Errorf("пересборка со старой версией: %v", r)
	}
	// Дальше 4 недель — не собираем (сверка каждой правки не тянет годы вперёд).
	for _, w := range []string{"2026-12-21", "9999-12-27"} {
		if r := s.api(s.o, "POST", "/week-plans/build", map[string]any{"week": w}); r["code"] != "bad_week" {
			t.Errorf("неделя %s: %v", w, r)
		}
	}
	if s.list(s.o) != "" {
		t.Fatalf("список не пуст до утверждения: %q", s.list(s.o))
	}
	a := s.approve(p)
	if a["state"] != "approved" || a["needs_rebuild"] != false {
		t.Fatalf("утверждён: %v", a)
	}
	if got := s.list(s.o); got != "" {
		t.Errorf("SHOP-48: утверждение написало в список: %q", got)
	}
	for d, name := range shown {
		if _, got := s.dinnerOn(d); got != name {
			t.Errorf("после утверждения %s: %q, было %q", d, got, name)
		}
	}
	if r := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/approve", a["id"]), map[string]any{"version": a["version"]}); r["code"] != "bad_state" {
		t.Errorf("утвердили дважды: %v", r)
	}

	// Следующая неделя: дней ещё нет — план встанет в них, когда они заведутся.
	next := s.approve(s.build("2026-11-23", 0))
	if s.prepTask("2026-11-24") != nil {
		t.Fatal("лишний день заготовки")
	}
	withNow(t, "2026-11-20T07:00:00Z") // горизонт 7 дней — до 26-го
	for _, d := range []string{"2026-11-23", "2026-11-24", "2026-11-25", "2026-11-26"} {
		want := slotOf(next, d)["recipe_name"]
		if _, got := s.dinnerOn(d); got != want {
			t.Errorf("проекция %s: %q, в плане %v", d, got, want)
		}
	}
	withNow(t, "2026-11-22T07:00:00Z")
	for _, d := range []string{"2026-11-27", "2026-11-28"} {
		want := slotOf(next, d)["recipe_name"]
		if _, got := s.dinnerOn(d); got != want {
			t.Errorf("дальний день %s: %q, в плане %v", d, got, want)
		}
	}
	if got := s.list(s.o); got != "" {
		t.Errorf("SHOP-48: проекция написала в список: %q", got)
	}
	// Неделя без плана: дальше 48 часов — ужин без рецепта, «Взять из меню» называет причину waiting_plan.
	withNow(t, "2026-11-25T07:00:00Z")
	if _, got := s.dinnerOn("2026-12-01"); got != "" {
		t.Errorf("неделя без плана подобрала рецепт: %q", got)
	}
	menu := s.ok(s.o, "GET", "/menu?days=7", nil, 200)
	waiting := []string{}
	for _, d := range objs(menu["days"]) {
		if d["waiting_plan"] == true {
			waiting = append(waiting, fmt.Sprint(d["date"]))
		}
	}
	if strings.Join(waiting, ",") != "2026-11-30,2026-12-01" {
		t.Errorf("ждут план: %v (%v)", waiting, menu["days"])
	}
}

// WP-26: «Заменить» меняет только свою компоненту; слот в заведённом дне правят в дне (409 in_day); версия — 409.
func TestWeekPlanEdit(t *testing.T) {
	s := newWP(t, "wp-edit", false)
	p := s.build("2026-11-23", 0)
	before := slots(p)
	sl := slotOf(p, "2026-11-25")
	to := "Котлеты"
	if sl["recipe_name"] == to {
		to = "Суп"
	}
	var toID uint
	s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name = ?", s.o.Org, to).Pluck("id", &toID)
	e := s.must("POST", fmt.Sprintf("/week-plans/%.0f/edit", p["id"]), map[string]any{"version": p["version"], "action": "replace",
		"slot": sl["key"], "recipe_id": toID})
	after := slots(e)
	changed := []string{}
	for i := range before {
		if before[i] != after[i] {
			changed = append(changed, after[i])
		}
	}
	if len(changed) != 1 || changed[0] != "2026-11-25 19:00: "+to {
		t.Errorf("WP-26: изменилось %v", changed)
	}
	if got := slotOf(e, "2026-11-25"); got["pinned"] != true {
		t.Errorf("заменённый слот не закреплён: %v", got)
	}
	// Старая версия — 409 с текущей.
	if r := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/edit", p["id"]), map[string]any{"version": p["version"], "action": "unpin",
		"slot": sl["key"]}); r["_code"] != 409 || r["code"] != "version_conflict" || r["version"] != e["version"] {
		t.Errorf("409: %v", r)
	}
	// Солёное — не в тот тип; чужой рецепт — 400.
	if r := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/edit", p["id"]), map[string]any{"version": e["version"], "action": "replace",
		"slot": sl["key"], "recipe_id": 999999}); r["code"] != "bad_recipe" {
		t.Errorf("чужой рецепт: %v", r)
	}
	// Пересборка недели: закреплённое остаётся.
	r := s.build("2026-11-23", e["version"])
	if got := slotOf(r, "2026-11-25"); got["recipe_name"] != to || got["pinned"] != true {
		t.Errorf("пересборка сняла закреплённое: %v", got)
	}
	// Эта неделя: дни заведены — «Заменить» меняет блюдо дня сразу (WP-63, подробно — TestWeekPlanEditInDay).
	cur := s.build("2026-11-16", 0)
	_, was := s.dinnerOn("2026-11-18")
	if was == to {
		to = "Плов"
		if was == to {
			to = "Рагу"
		}
		s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name = ?", s.o.Org, to).Pluck("id", &toID)
	}
	if r := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/edit", cur["id"]), map[string]any{"version": cur["version"], "action": "replace",
		"slot": slotOf(cur, "2026-11-18")["key"], "recipe_id": toID}); r["_code"] != 200 {
		t.Errorf("замена в заведённом дне: %v", r)
	}
	if _, now := s.dinnerOn("2026-11-18"); now != to {
		t.Errorf("в дне %q, ждали %q", now, to)
	}
}

// WP-29: события после утверждения — замена в дне закрепляет слот, порции идут в план, смена времени — план следует
// сам (еда в новое время, без «нужно пересобрать» и без тихих отмен в днях), пересборка и утверждение работают.
func TestWeekPlanSync(t *testing.T) {
	s := newWP(t, "wp-sync", false)
	p := s.approve(s.build("2026-11-16", 0))
	// Замена блюда в дне: слот плана закреплён на новом рецепте.
	task, was := s.dinnerOn("2026-11-19")
	var from, to uint
	s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name = ?", s.o.Org, was).Pluck("id", &from)
	s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name <> ? AND name <> ''", s.o.Org, was).Order("id").Limit(1).Pluck("id", &to)
	s.swap(task, from, to)
	_, now := s.dinnerOn("2026-11-19")
	got := slotOf(s.plan(p["id"]), "2026-11-19")
	if got["recipe_name"] != now || got["pinned"] != true {
		t.Errorf("замена в дне: в дне %q, в плане %v", now, got)
	}
	// Порции: 3 в дне — 3 в плане.
	t20, _ := s.dinnerOn("2026-11-20")
	s.servings(t20, 3)
	if got := slotOf(s.plan(p["id"]), "2026-11-20"); got["servings"] != 3.0 {
		t.Errorf("порции в плане: %v", got)
	}
	if pl := s.plan(p["id"]); pl["needs_rebuild"] != false {
		t.Fatalf("пометка без причины: %v", pl["rebuild"])
	}
	// Время ужина 19:00 → 20:00: блюда в днях остаются, план следует сам.
	shown := map[string]string{}
	for _, d := range []string{"2026-11-18", "2026-11-19", "2026-11-21"} {
		_, shown[d] = s.dinnerOn(d)
	}
	s.must("PUT", fmt.Sprintf("/routines/%.0f", s.routine), map[string]any{"kind": "food", "title": "Ужин", "repeat_kind": "weekdays",
		"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{"20:00"},
		"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": s.dinner, "servings": 2}}})
	// Ужин с ручной заменой (чт) остаётся в 19:00 рядом с новым 20:00 (решение 6 задачи 09): блюдо — в одном из ужинов дня.
	for d, name := range shown {
		var got []string
		for _, x := range s.dayTasks(s.o, d) {
			if x["title"] == "Ужин" {
				got = append(got, s.dishes(uint(x["id"].(float64))))
			}
		}
		if !slices.Contains(got, name) {
			t.Errorf("смена времени %s: %q, было %q (тихая отмена)", d, got, name)
		}
	}
	// План следует сам (прод 12.12.2026): еда в новое время — свой слот с тем же блюдом, пересобирать руками нечего.
	pl := s.plan(p["id"])
	if pl["needs_rebuild"] != false {
		t.Fatalf("смена времени — «нужно пересобрать»: %v", pl["rebuild"])
	}
	if sl := slotOf(pl, "2026-11-18"); sl["at"] != "20:00" || sl["recipe_name"] != shown["2026-11-18"] {
		t.Errorf("смена времени: слот 18-го %v, в дне %q", sl, shown["2026-11-18"])
	}
	for _, sl := range objs(pl["slots"]) {
		if k := sl["key"].(map[string]any); k["date"] != "2026-11-19" && k["date"] != "2026-11-16" && sl["at"] == "19:00" {
			t.Errorf("слот в старое время остался: %v", k)
		}
	}
	var notes int64
	s.db.Model(&models.Notification{}).Where("organization_id = ? AND kind = ?", s.o.Org, "plan_rebuild").Count(&notes)
	if notes != 0 {
		t.Error("владелице пришло «нужно пересобрать»")
	}
	// Пересобрали и утвердили: новые ключи, показанное — то же, пометки нет.
	n := s.approve(s.build("2026-11-16", pl["version"]))
	// 18-е: ужин переехал на 20:00 с тем же блюдом. 19-е: ужин с ручной заменой остался в 19:00 (ClearFuture его не
	// трогает), и план знает обе еды.
	if n["needs_rebuild"] != false || slotOf(n, "2026-11-18")["at"] != "20:00" || slotOf(n, "2026-11-18")["recipe_name"] != shown["2026-11-18"] {
		t.Errorf("пересобрали: %v / %v", n["rebuild"], slotOf(n, "2026-11-18"))
	}
	old := s.weekPlans(s.o, "2026-11-16")
	if old["approved"].(map[string]any)["id"] != n["id"] || old["draft"] != nil {
		t.Errorf("утверждён один план: %v", old)
	}
	_ = clock.Now
}

// pending — вопросы плана недели 16.11 («день заготовки не состоялся»).
func (s *wp) pending() []map[string]any {
	s.t.Helper()
	ap, _ := s.weekPlans(s.o, "2026-11-16")["approved"].(map[string]any)
	if ap == nil {
		s.t.Fatal("нет утверждённого плана")
	}
	return objs(ap["pending"])
}

// WP-30, С5: «Не делать» у дня заготовки в неделе утверждённого плана готовки не отменяет; владелица выбирает
// «Перенести на завтра» или «Пересобрать»; без ответа через 2 часа — само; «Вернуть» возвращает день с готовками.
func TestWeekPlanPrepMissed(t *testing.T) {
	s := &wp{twice: newTwice(t, "wp-prep")}
	withNow(t, "2026-11-19T07:00:00Z") // четверг
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	stew := s.recipe("Рагу", "Говядина — 200 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	rid := s.prepRoutine(7) // воскресенье — выходной помощницы
	sun := s.prepID("2026-11-22")
	tue := s.mealAt(5, "Ужин вт", "18:30", chicken, 2)
	if r := s.addCook(s.o, sun, map[string]any{"recipe_id": stew, "packs": 2, "pack_servings": 0.5, "eat_task_ids": []uint{tue.ID}}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	plan := s.approve(s.build("2026-11-16", 0))
	decide := func(action string) {
		t.Helper()
		s.must("PUT", fmt.Sprintf("/routines/%.0f/day-decision", rid), map[string]any{"date": "2026-11-22", "action": action})
	}
	live := func() int64 {
		var n int64
		s.db.Model(&models.Cook{}).Where("organization_id = ? AND prep AND state = ?", s.o.Org, models.CookPlanned).Count(&n)
		return n
	}

	// «Не делать»: готовка жива, вторник ждёт рагу, владелице — вопрос с переносом на понедельник.
	decide("skip")
	if live() != 1 {
		t.Fatalf("«Не делать» отменило готовку")
	}
	s.wantDishes("вторник ждёт", tue.ID, "Рагу")
	pend := s.pending()
	if len(pend) != 1 || pend[0]["kind"] != "prep_missed" || pend[0]["date"] != "2026-11-22" || pend[0]["move_to"] != "2026-11-23" {
		t.Fatalf("вопрос: %v", pend)
	}
	var notes int64
	s.db.Model(&models.Notification{}).Where("organization_id = ? AND kind = ?", s.o.Org, "prep_missed").Count(&notes)
	if notes == 0 {
		t.Error("нет уведомления «день заготовки не состоялся»")
	}
	// Сверка партий (чтение дня) готовку не отменяет, пока ждём ответа.
	s.dayTasks(s.o, "2026-11-24")
	if live() != 1 {
		t.Fatal("сверка отменила ждущую готовку")
	}

	// «Вернуть» — день с готовкой, вопрос снят.
	decide("me")
	if got := s.cooksOf(s.o, s.prepID("2026-11-22")); got != "Рагу 3 planned: pack freezer 0.5; pack freezer 0.5; Ужин вт 2026-11-24 2" {
		t.Errorf("вернули: %s", got)
	}
	if len(s.pending()) != 0 {
		t.Errorf("вопрос остался: %v", s.pending())
	}

	// Снова «Не делать» и «Перенести на завтра»: готовка переехала с днём.
	decide("skip")
	if r := s.api(s.h, "POST", fmt.Sprintf("/week-plans/%.0f/prep-missed", plan["id"]), map[string]any{"routine_id": rid, "date": "2026-11-22", "action": "move"}); r["_code"] != 403 {
		t.Errorf("помощница ответила за владелицу: %v", r)
	}
	s.must("POST", fmt.Sprintf("/week-plans/%.0f/prep-missed", plan["id"]), map[string]any{"routine_id": rid, "date": "2026-11-22", "action": "move"})
	if got := s.cooksOf(s.o, s.prepID("2026-11-23")); got != "Рагу 3 planned: pack freezer 0.5; pack freezer 0.5; Ужин вт 2026-11-24 2" {
		t.Errorf("перенесли: %s", got)
	}
	if len(s.pending()) != 0 {
		t.Errorf("вопрос после переноса: %v", s.pending())
	}
}

// WP-30: без ответа 2 часа решается само; «Пересобрать» отменяет готовки дня, еды получают своё.
func TestWeekPlanPrepMissedAuto(t *testing.T) {
	s := &wp{twice: newTwice(t, "wp-prep-auto")}
	withNow(t, "2026-11-19T07:00:00Z")
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	stew := s.recipe("Рагу", "Говядина — 200 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	rid := s.prepRoutine(7)
	sun := s.prepID("2026-11-22")
	sunDinner := s.mealAt(3, "Ужин вс", "18:30", chicken, 2) // ужин того же дня — перенос не успевает
	if r := s.addCook(s.o, sun, map[string]any{"recipe_id": stew, "packs": 1, "pack_servings": 1, "eat_task_ids": []uint{sunDinner.ID}}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	plan := s.approve(s.build("2026-11-16", 0))
	s.must("PUT", fmt.Sprintf("/routines/%.0f/day-decision", rid), map[string]any{"date": "2026-11-22", "action": "skip"})
	pend := s.pending()
	if len(pend) != 1 || pend[0]["move_to"] != nil {
		t.Fatalf("переносить некуда, а предложили: %v", pend)
	}
	if r := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/prep-missed", plan["id"]), map[string]any{"routine_id": rid, "date": "2026-11-22", "action": "move"}); r["code"] != "no_move" {
		t.Errorf("перенос без дня: %v", r)
	}
	// Час — ещё ждём; через 2 часа — пересборка сама.
	withNow(t, "2026-11-19T08:00:00Z")
	plans.Tick(s.db)
	if len(s.pending()) != 1 {
		t.Fatal("решили раньше двух часов")
	}
	withNow(t, "2026-11-19T09:05:00Z")
	plans.Tick(s.db)
	if len(s.pending()) != 0 {
		t.Fatalf("через 2 часа не решилось: %v", s.pending())
	}
	var n int64
	s.db.Model(&models.Cook{}).Where("organization_id = ? AND prep AND state = ?", s.o.Org, models.CookPlanned).Count(&n)
	if n != 0 {
		t.Errorf("готовок после пересборки: %d", n)
	}
	s.wantDishes("ужин воскресенья снова свой", sunDinner.ID, "Курица")
}

// WP-33: купленное скоропортящееся из «Дома» встаёт в план до срока с причиной uses_on_hand.
func TestWeekPlanOnHand(t *testing.T) {
	s := newWP(t, "wp-onhand", true)
	if r := s.api(s.o, "POST", "/pantry", map[string]any{"product": "Кабачок", "quantity": "1 шт", "use_by": "2026-11-24"}); r["_code"] != 201 {
		t.Fatalf("дома: %v", r)
	}
	p := s.build("2026-11-23", 0) // дни следующей недели ещё не заведены: ни одно блюдо не закреплено
	var at string
	for _, sl := range objs(p["slots"]) {
		if sl["recipe_name"] != "Рагу" {
			continue
		}
		for _, r := range objs(sl["reasons"]) {
			if r["code"] == "uses_on_hand" {
				at = fmt.Sprint(sl["key"].(map[string]any)["date"])
			}
		}
		if at == "" {
			for _, c := range objs(p["cooks"]) {
				for _, r := range objs(c["reasons"]) {
					if c["recipe_name"] == "Рагу" && r["code"] == "uses_on_hand" {
						at = fmt.Sprint(c["date"])
					}
				}
			}
		}
	}
	if at == "" || at > "2026-11-24" {
		t.Fatalf("рагу с кабачком не до срока: %q\n%s", at, strings.Join(slots(p), "\n"))
	}
	s.approve(p)
	withNow(t, "2026-11-20T07:00:00Z") // дни до 26-го заводятся — из плана
	if _, got := s.dinnerOn(at); got != "Рагу" {
		t.Errorf("в дне %s: %q", at, got)
	}
}

// С5: «Не ела» убирает рецепт из детских слотов (счётчик в ответе); «Малыш на простом N дней» — детские слоты этих
// дней без готовки.
func TestWeekPlanKid(t *testing.T) {
	s := newWP(t, "wp-kid", false)
	kidType := s.dishType(s.o, "Детское")
	kid := map[string]uint{}
	for _, n := range []string{"Пюре", "Каша", "Суфле"} {
		kid[n] = s.recipeOfType(n, "Тыква — 100 г", uint(kidType))
	}
	s.db.Model(&models.Recipe{}).Where("organization_id = ? AND dish_type_id = ?", s.o.Org, uint(kidType)).Update("kid_ok", true)
	s.twice.routine(s.o, map[string]any{"kind": "food", "title": "Ужин малыша", "repeat_kind": "weekdays",
		"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{"17:30"},
		"assigned_to_user_id": s.h.UserID, "for_kid": true, "dishes": []map[string]any{{"dish_type_id": kidType, "servings": 0.5}}})
	var kidTask uint
	var refused string
	for _, x := range s.dayTasks(s.o, "2026-11-17") {
		if x["title"] == "Ужин малыша" {
			kidTask = uint(x["id"].(float64))
			refused = s.dishes(kidTask)
		}
	}
	adult, _ := s.dinnerOn("2026-11-17")
	if r := s.api(s.h, "POST", fmt.Sprintf("/tasks/%d/refused", adult), map[string]any{"recipe_id": kid["Пюре"]}); r["code"] != "not_kid_meal" {
		t.Errorf("«Не ела» у взрослого ужина: %v", r)
	}
	// Помощница отмечает «Не ела»; повтор не считается дважды.
	for i := 0; i < 2; i++ {
		if r := s.api(s.h, "POST", fmt.Sprintf("/tasks/%d/refused", kidTask), map[string]any{"recipe_id": kid[refused]}); r["_code"] != 200 || r["refusals"] != 1.0 {
			t.Fatalf("«Не ела»: %v", r)
		}
	}
	// Отметка видна в дне (refused у задачи): «Малыш сегодня» помощницы.
	for _, x := range s.dayTasks(s.h, "2026-11-17") {
		if x["title"] == "Ужин малыша" && fmt.Sprint(x["refused"]) != fmt.Sprintf("[%d]", kid[refused]) {
			t.Errorf("refused у детской еды: %v", x["refused"])
		}
	}
	p := s.build("2026-11-23", 0)
	for _, sl := range objs(p["slots"]) {
		if sl["for_kid"] == true && sl["recipe_name"] == refused {
			t.Errorf("«Не ела» %s снова в детском слоте: %v", refused, sl["key"])
		}
	}
	// Сняли по ошибке — счётчик 0.
	if r := s.api(s.h, "DELETE", fmt.Sprintf("/tasks/%d/refused", kidTask), map[string]any{"recipe_id": kid[refused]}); r["refusals"] != 0.0 {
		t.Errorf("сняли «Не ела»: %v", r)
	}

	// «Малыш на простом 10 дней» (по 25-е): детские слоты 23–25 без готовки, дальше — как обычно.
	if r := s.api(s.h, "PUT", "/kitchen-rules", map[string]any{"kid_simple_days": 10}); r["_code"] != 403 {
		t.Errorf("помощница меняет «Кухню»: %v", r)
	}
	rules := s.must("PUT", "/kitchen-rules", map[string]any{"kid_simple_days": 10})
	if rules["kid_simple_until"] != "2026-11-25" || rules["autoplan"] != true {
		t.Fatalf("правила: %v", rules)
	}
	p = s.build("2026-11-23", p["version"])
	for _, sl := range objs(p["slots"]) {
		if sl["for_kid"] != true {
			continue
		}
		d := fmt.Sprint(sl["key"].(map[string]any)["date"])
		kind := sl["source"].(map[string]any)["kind"]
		if (d <= "2026-11-25") != (kind == "nocook") {
			t.Errorf("малыш на простом %s: %v", d, kind)
		}
	}
	// Срок «на простом» — только через kid_simple_days (границы, пакеты, пересборка), не напрямую.
	if r := s.must("PUT", "/kitchen-rules", map[string]any{"kid_simple_until": "9999-12-31"}); r["kid_simple_until"] != "2026-11-25" {
		t.Errorf("срок задали напрямую: %v", r)
	}
	if r := s.api(s.o, "PUT", "/kitchen-rules", map[string]any{"budget_min": 5}); r["code"] != "bad_rules" {
		t.Errorf("бюджет вне границ: %v", r)
	}
}

// WP-29: рецепт удалили — в незаведённых днях утверждённого плана похожее блюдо, без «нужно пересобрать»
// (recipe-cleanup); рутину поставили на паузу — её слоты уходят из плана сами, без «нужно пересобрать» (12.12.2026);
// помощнице правка плана недоступна, но план она видит.
func TestWeekPlanAhead(t *testing.T) {
	s := newWP(t, "wp-ahead", false)
	p := s.approve(s.build("2026-11-23", 0))
	week := func() map[string]any {
		return s.weekPlans(s.h, "2026-11-23")["approved"].(map[string]any)
	}
	codes := func(pl map[string]any) string {
		out := []string{}
		for _, r := range objs(pl["rebuild"]) {
			out = append(out, fmt.Sprint(r["code"]))
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	name := slotOf(p, "2026-11-24")["recipe_name"]
	var id uint
	s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name = ?", s.o.Org, name).Pluck("id", &id)
	s.expect("удалить рецепт", s.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipes/%d", id), token: s.o.Token, org: s.o.Org}), 200)
	pl := week()
	if pl["needs_rebuild"] == true || strings.Contains(codes(pl), "recipe_gone") {
		t.Fatalf("рецепт удалили: %v %v", pl["needs_rebuild"], pl["rebuild"])
	}
	if got := slotOf(pl, "2026-11-24")["recipe_name"]; got == nil || got == name {
		t.Errorf("план не заменил удалённый рецепт: %v", got)
	}
	// Пауза: слоты ужина уходят из плана сами, без «нужно пересобрать».
	s.must("PATCH", fmt.Sprintf("/routines/%.0f/active", s.routine), map[string]any{"active": false})
	if pl := week(); pl["needs_rebuild"] != false || len(objs(pl["slots"])) != 0 || len(objs(pl["cooks"])) != 0 {
		t.Errorf("пауза: %s, слоты %v, готовки %d", codes(pl), slots(pl), len(objs(pl["cooks"])))
	}
}
