package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipestore"
)

// Убранные рецепты, правило оценок, «Поправить» (docs/work/recipe-cleanup/PRD.md во фронте; кейсы REC-*, MCP-*).

// recipeID — номер рецепта дома по названию.
func (s *wp) recipeID(name any) uint {
	s.t.Helper()
	var id uint
	s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name = ?", s.o.Org, name).Pluck("id", &id)
	if id == 0 {
		s.t.Fatalf("нет рецепта %v", name)
	}
	return id
}

func (s *wp) recipeRow(id uint) models.Recipe {
	s.t.Helper()
	var r models.Recipe
	s.db.First(&r, id)
	return r
}

// other — рецепт ужина, которого нет среди names.
func (s *wp) other(names ...string) uint {
	s.t.Helper()
	for _, n := range []string{"Суп", "Плов", "Рагу", "Паста", "Котлеты"} {
		skip := false
		for _, x := range names {
			skip = skip || x == n
		}
		if !skip {
			return s.recipeID(n)
		}
	}
	s.t.Fatal("нет другого рецепта")
	return 0
}

func (s *wp) rate(id uint, rating int) map[string]any {
	s.t.Helper()
	return s.must("PUT", fmt.Sprintf("/recipes/%d/rating", id), map[string]any{"rating": rating})
}

func hasReplaced(l any, date string) map[string]any {
	for _, r := range objs(l) {
		if r["date"] == date {
			return r
		}
	}
	return nil
}

// REC: убрать руками — с завтрашнего дня в днях похожее блюдо, сегодня как было; вопрос «где стоит»; «Убранные» видит
// только ведущий дом; «Вернуть» снимает оценку и не меняет меню; права и чужой дом.
func TestRecipeRemoveManual(t *testing.T) {
	s := newWP(t, "rm-manual", false)
	_, today := s.dinnerOn("2026-11-16")
	tomorrowTask, tomorrowWas := s.dinnerOn("2026-11-17")
	if today == "" || tomorrowWas == "" {
		t.Fatalf("дни без ужина: %q %q", today, tomorrowWas)
	}
	x := s.recipeID(today)
	// Завтра — тоже он (замена на день): убранный уходит из завтра, сегодня остаётся.
	if tomorrowWas != today {
		s.swap(tomorrowTask, s.recipeID(tomorrowWas), x)
	}
	s.wantDishes("завтра до", tomorrowTask, today)
	s.rate(x, 4)

	uses := s.must("GET", fmt.Sprintf("/recipes/%d/menu-use", x), nil)
	if u := objs(uses["uses"]); len(u) == 0 || u[0]["date"] != "2026-11-17" || u[0]["meal"] != "Ужин" {
		t.Fatalf("menu-use: %v", uses)
	}
	for _, u := range objs(uses["uses"]) {
		if u["date"] == "2026-11-16" {
			t.Errorf("menu-use показал сегодня: %v", uses)
		}
	}
	// Помощник и модератор не убирают и не возвращают; чужой дом — 404.
	for _, a := range []acct{s.h, s.m} {
		for _, p := range []string{"remove", "restore", "fix-done"} {
			if r := s.api(a, "POST", fmt.Sprintf("/recipes/%d/%s", x, p), nil); r["_code"] != 403 {
				t.Errorf("%s %s: %v", a.Email, p, r["_code"])
			}
		}
		if r := s.api(a, "GET", fmt.Sprintf("/recipes/%d/menu-use", x), nil); r["_code"] != 403 {
			t.Errorf("menu-use не ведущим: %v", r["_code"])
		}
	}
	other := s.owner("rm-manual-other")
	for _, p := range []string{"remove", "restore", "fix-done"} {
		if w := s.do(req{method: "POST", path: fmt.Sprintf("/admin/api/recipes/%d/%s", x, p), token: other.Token, org: other.Org}); w.Code != 404 {
			t.Errorf("чужой дом %s: %d", p, w.Code)
		}
	}
	if w := s.do(req{method: "GET", path: fmt.Sprintf("/admin/api/recipes/%d/menu-use", x), token: other.Token, org: other.Org}); w.Code != 404 {
		t.Errorf("чужой дом menu-use: %d", w.Code)
	}

	res := s.must("POST", fmt.Sprintf("/recipes/%d/remove", x), nil)
	rec := res["recipe"].(map[string]any)
	if rec["is_active"] != false || rec["removed_reason"] != "manual" || rec["removed_at"] == nil || rec["rating"] != 4.0 {
		t.Fatalf("убран: %v", rec)
	}
	rep := hasReplaced(res["replaced"], "2026-11-17")
	if rep == nil || rep["meal"] != "Ужин" || rep["recipe_name"] == today || rep["recipe_id"] == nil {
		t.Fatalf("replaced: %v", res["replaced"])
	}
	s.wantDishes("сегодня не меняется", s.taskOn("2026-11-16"), today)
	if got := s.dishes(tomorrowTask); got == today || got != rep["recipe_name"] {
		t.Fatalf("завтра: %q, замена %v", got, rep)
	}
	if u := objs(s.must("GET", fmt.Sprintf("/recipes/%d/menu-use", x), nil)["uses"]); len(u) != 0 {
		t.Errorf("после убирания ещё в меню: %v", u)
	}
	// Повторно — тот же ответ, без замен.
	if r := s.must("POST", fmt.Sprintf("/recipes/%d/remove", x), nil); len(objs(r["replaced"])) != 0 {
		t.Errorf("повтор убрал ещё: %v", r["replaced"])
	}
	// Список: ведущий видит убранный (с removed_at), помощник — нет.
	listHas := func(a acct) bool {
		for _, r := range s.jsonList(s.do(req{method: "GET", path: "/admin/api/recipes", token: a.Token, org: a.Org})) {
			if r["id"] == float64(x) {
				return true
			}
		}
		return false
	}
	if !listHas(s.o) || listHas(s.h) {
		t.Errorf("список: ведущий %v, помощник %v", listHas(s.o), listHas(s.h))
	}
	// Поля убранного приходят и помощнику: в карточке рецепта и у рецептов в дне.
	w := s.do(req{method: "GET", path: fmt.Sprintf("/helper/api/recipes/%d", x), token: s.h.Token, org: s.h.Org})
	s.expect("рецепт помощнику", w, 200)
	if m := s.json(w); m["is_active"] != false || m["removed_at"] == nil || m["removed_reason"] != "manual" {
		t.Errorf("рецепт помощнику: %v", m)
	}
	seen := false
	for _, task := range s.dayTasks(s.h, "2026-11-16") {
		for _, r := range objs(task["recipes"]) {
			_, ok := r["removed_at"]
			_, ok2 := r["is_active"]
			seen = true
			if !ok || !ok2 {
				t.Errorf("рецепт в дне без полей убранного: %v", r)
			}
		}
	}
	if !seen {
		t.Error("в дне нет рецептов")
	}
	// Журнал: замена подписана recipe_removed.
	var n int64
	s.db.Model(&models.RecipeChange{}).Where("organization_id = ? AND reason = ? AND action = 'replaced' AND old_recipe_id = ?",
		s.o.Org, "recipe_removed", x).Count(&n)
	if n == 0 {
		t.Error("в журнале нет замены recipe_removed")
	}

	// Оценка убранного руками не возвращает его.
	if r := s.rate(x, 5); r["is_active"] != false || r["restored"] != nil || r["rating"] != 5.0 || r["rated_at"] == nil {
		t.Errorf("оценка 5 вернула убранный руками: %v", r)
	}
	// «Вернуть»: в доме, оценка снята, меню само не меняется.
	back := s.must("POST", fmt.Sprintf("/recipes/%d/restore", x), nil)
	if back["is_active"] != true || back["removed_at"] != nil || back["removed_reason"] != "" || back["rating"] != 0.0 || back["rated_at"] != nil {
		t.Fatalf("вернули: %v", back)
	}
	if got := s.dishes(tomorrowTask); got != rep["recipe_name"] {
		t.Errorf("«Вернуть» поменяло меню: %q", got)
	}
}

// taskOn — задача ужина дня.
func (s *wp) taskOn(date string) uint {
	s.t.Helper()
	id, _ := s.dinnerOn(date)
	return id
}

// REC: оценка 1–2 убирает рецепт сам (с заменой с завтра); новая 3–5 возвращает его и нетронутые замены; тронутые —
// нет; 0 тоже возвращает.
func TestRecipeRatingRule(t *testing.T) {
	s := newWP(t, "rm-rating", false)
	tomorrowTask, was := s.dinnerOn("2026-11-17")
	dayAfter, wasAfter := s.dinnerOn("2026-11-18")
	x := s.recipeID(was)
	if wasAfter != was {
		s.swap(dayAfter, s.recipeID(wasAfter), x)
	}

	r := s.rate(x, 2)
	if r["is_active"] != false || r["removed_reason"] != "rating" || r["rating"] != 2.0 || r["rated_at"] == nil || r["id"] == nil {
		t.Fatalf("оценка 2: %v", r)
	}
	if hasReplaced(r["replaced"], "2026-11-17") == nil || hasReplaced(r["replaced"], "2026-11-18") == nil {
		t.Fatalf("оценка 2 без замен: %v", r["replaced"])
	}
	if s.dishes(tomorrowTask) == was || s.dishes(dayAfter) == was {
		t.Fatal("оценка 2 не убрала из меню")
	}
	// Послезавтра замену поменяли руками — оценка 4 её не трогает, а завтра возвращает.
	sub := s.recipeID(s.dishes(dayAfter))
	keep := s.other(was, s.dishes(dayAfter), s.dishes(tomorrowTask))
	s.swap(dayAfter, sub, keep)
	r = s.rate(x, 4)
	if r["is_active"] != true || r["restored"] != true || r["removed_at"] != nil || r["removed_reason"] != "" || r["rating"] != 4.0 {
		t.Fatalf("оценка 4: %v", r)
	}
	if got := s.dishes(tomorrowTask); got != was {
		t.Errorf("завтра не вернулось: %q, ждали %q", got, was)
	}
	if got := s.recipeID(s.dishes(dayAfter)); got != keep {
		t.Errorf("тронутое послезавтра вернулось: %v", s.dishes(dayAfter))
	}
	if hasReplaced(r["reverted"], "2026-11-17") == nil {
		t.Errorf("reverted: %v", r["reverted"])
	}
	// Снова 1 — убран; снять оценку (0) — вернулся.
	if r := s.rate(x, 1); r["is_active"] != false {
		t.Fatalf("оценка 1: %v", r)
	}
	if r := s.rate(x, 0); r["is_active"] != true || r["rated_at"] != nil || r["restored"] != true {
		t.Fatalf("оценка 0: %v", r)
	}
	if got := s.dishes(tomorrowTask); got != was {
		t.Errorf("после 0 завтра: %q", got)
	}
	// Сегодняшний ужин оценка 1 не трогает.
	todayTask, today := s.dinnerOn("2026-11-16")
	s.rate(s.recipeID(today), 1)
	s.wantDishes("сегодня после оценки 1", todayTask, today)
}

// REC, WP-29: убранный и удалённый рецепт в утверждённом плане — похожее блюдо, без «нужно пересобрать»; новая оценка
// 3–5 возвращает рецепт в нетронутые слоты.
func TestRecipeRemovePlan(t *testing.T) {
	s := newWP(t, "rm-plan", false)
	p := s.approve(s.build("2026-11-23", 0))
	week := func() map[string]any { return s.weekPlans(s.o, "2026-11-23")["approved"].(map[string]any) }
	name := slotOf(p, "2026-11-24")["recipe_name"]
	x := s.recipeID(name)
	uses := s.must("GET", fmt.Sprintf("/recipes/%d/menu-use", x), nil)
	if hasReplaced(uses["uses"], "2026-11-24") == nil {
		t.Fatalf("menu-use без плана: %v", uses)
	}
	r := s.rate(x, 1)
	if hasReplaced(r["replaced"], "2026-11-24") == nil {
		t.Fatalf("замены в плане нет: %v", r)
	}
	pl := week()
	if pl["needs_rebuild"] == true {
		t.Fatalf("убрали — «нужно пересобрать»: %v", pl["rebuild"])
	}
	sl := slotOf(pl, "2026-11-24")
	if got := sl["recipe_name"]; got == nil || got == name {
		t.Fatalf("слот не заменили: %v", sl)
	}
	marked := false
	for _, why := range objs(sl["reasons"]) {
		marked = marked || (why["code"] == "recipe_removed" && why["params"].(map[string]any)["from_recipe_name"] == name)
	}
	if !marked {
		t.Errorf("у слота нет пометки recipe_removed: %v", sl["reasons"])
	}
	for _, x := range objs(pl["slots"]) {
		if x["recipe_name"] == name {
			t.Errorf("убранный рецепт ещё в плане: %v", x["key"])
		}
	}
	// Новая оценка 5 — рецепт снова в слоте.
	s.rate(x, 5)
	if got := slotOf(week(), "2026-11-24")["recipe_name"]; got != name {
		t.Errorf("оценка 5 не вернула слот: %v", got)
	}
	// Удалили насовсем — тоже похожее блюдо, без «нужно пересобрать».
	s.expect("удалить", s.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipes/%d", x), token: s.o.Token, org: s.o.Org}), 200)
	pl = week()
	if pl["needs_rebuild"] == true || strings.Contains(fmt.Sprint(pl["rebuild"]), "recipe_gone") {
		t.Errorf("удалили — «нужно пересобрать»: %v", pl["rebuild"])
	}
	if got := slotOf(pl, "2026-11-24")["recipe_name"]; got == nil || got == name {
		t.Errorf("после удаления слот: %v", got)
	}
}

// REC: в текущей неделе с утверждённым планом — заведённые дни с завтра и план следуют замене, сегодня как было, без
// «нужно пересобрать».
func TestRecipeRemoveApprovedWeek(t *testing.T) {
	s := newWP(t, "rm-week", false)
	s.approve(s.build("2026-11-16", 0))
	todayTask, today := s.dinnerOn("2026-11-16")
	tomorrowTask, was := s.dinnerOn("2026-11-17")
	for _, x := range []string{today, was} {
		s.must("POST", fmt.Sprintf("/recipes/%d/remove", s.recipeID(x)), nil)
	}
	s.wantDishes("сегодня", todayTask, today)
	got := s.dishes(tomorrowTask)
	if got == was || got == today || got == "" {
		t.Fatalf("завтра: %q", got)
	}
	pl := s.weekPlans(s.o, "2026-11-16")["approved"].(map[string]any)
	if pl["needs_rebuild"] == true {
		t.Errorf("«нужно пересобрать»: %v", pl["rebuild"])
	}
	if sl := slotOf(pl, "2026-11-17"); sl["recipe_name"] != got {
		t.Errorf("план не следует дню: %v, в дне %q", sl["recipe_name"], got)
	}
	if sl := slotOf(pl, "2026-11-16"); sl["recipe_name"] != today {
		t.Errorf("сегодня в плане: %v", sl["recipe_name"])
	}
}

// REC: старое приложение — is_active в правке убирает (с заменой) и возвращает; «Поправить» — правка текста ведущим
// и «Оставить как есть» ставят fix_done_at, правка помощника и оценка — нет; новый рецепт игнорирует removed_* тела.
func TestRecipeLegacyToggleAndFix(t *testing.T) {
	s := newWP(t, "rm-legacy", false)
	tomorrowTask, was := s.dinnerOn("2026-11-17")
	x := s.recipeID(was)
	path := fmt.Sprintf("/recipes/%d", x)
	ingr := s.recipeRow(x).Ingredients // форма шлёт рецепт целиком: без состава — это правка текста
	s.must("PUT", path, map[string]any{"name": was, "ingredients": ingr, "servings": 1, "is_active": false})
	if r := s.recipeRow(x); r.IsActive || r.RemovedReason != "manual" || r.RemovedAt == nil || r.FixDoneAt != nil {
		t.Fatalf("is_active false: %+v", r)
	}
	if s.dishes(tomorrowTask) == was {
		t.Fatal("is_active false не заменил завтра")
	}
	s.must("PUT", path, map[string]any{"name": was, "ingredients": ingr, "servings": 1, "is_active": true})
	if r := s.recipeRow(x); !r.IsActive || r.RemovedAt != nil {
		t.Fatalf("is_active true: %+v", r)
	}
	// Без is_active и rating — состояние и оценка не меняются.
	s.rate(x, 3)
	s.must("PUT", path, map[string]any{"name": was, "ingredients": ingr, "servings": 1})
	if r := s.recipeRow(x); !r.IsActive || r.Rating != 3 || r.FixDoneAt != nil {
		t.Fatalf("правка без полей: %+v", r)
	}
	// Помощник правит текст — не «поправлено»; ведущий — поправлено.
	s.expect("помощник", s.do(req{method: "PUT", path: "/admin/api" + path, token: s.h.Token, org: s.h.Org,
		body: map[string]any{"name": was, "ingredients": ingr, "servings": 1, "description": "Солить меньше"}}), 200)
	if r := s.recipeRow(x); r.FixDoneAt != nil {
		t.Fatalf("правка помощника — fix_done_at: %+v", r.FixDoneAt)
	}
	fixed := s.must("PUT", path, map[string]any{"name": was, "ingredients": ingr, "servings": 1, "description": "Солить меньше.\nМеньше воды."})
	if fixed["fix_done_at"] == nil || fixed["rating"] != 3.0 {
		t.Fatalf("правка ведущим: %v", fixed)
	}
	// «Оставить как есть».
	y := s.other(was)
	s.rate(y, 4)
	if r := s.must("POST", fmt.Sprintf("/recipes/%d/fix-done", y), nil); r["fix_done_at"] == nil || r["rating"] != 4.0 || r["rated_at"] == nil {
		t.Fatalf("fix-done: %v", r)
	}
	// Новый рецепт: removed_* и is_active из тела не берём; оценка 2 в форме — сразу убран оценкой.
	w := s.do(req{method: "POST", path: "/admin/api/recipes", token: s.o.Token, org: s.o.Org, body: map[string]any{
		"name": "Новый", "servings": 1, "is_active": false, "removed_at": "2020-01-01T00:00:00Z", "removed_reason": "rating",
		"fix_done_at": "2020-01-01T00:00:00Z", "dish_type_id": s.dinner, "updated_by_id": 999999, "updated_by_name": "Чужой"}})
	s.expect("новый", w, 201)
	if m := s.json(w); m["is_active"] != true || m["removed_at"] != nil || m["fix_done_at"] != nil ||
		m["updated_by_id"] != nil || m["updated_by_name"] != nil {
		t.Fatalf("новый рецепт: %v", m)
	}
	w = s.do(req{method: "POST", path: "/admin/api/recipes", token: s.o.Token, org: s.o.Org, body: map[string]any{
		"name": "Невкусный", "servings": 1, "rating": 2}})
	s.expect("новый с 2", w, 201)
	if m := s.json(w); m["is_active"] != false || m["removed_reason"] != "rating" || m["rated_at"] == nil {
		t.Fatalf("новый с оценкой 2: %v", m)
	}
}

// MCP: update_recipe is_active false — убрать с заменой, true — вернуть; find_recipes без убранных по умолчанию,
// cooking_now: false — только убранные; get_recipe — removed_at, rated_at.
func TestRecipeRemoveMCP(t *testing.T) {
	s := newWP(t, "rm-mcp", false)
	tomorrowTask, was := s.dinnerOn("2026-11-17")
	x := s.recipeID(was)
	access, _ := s.connect(s.o, s.o.Org)
	if _, isErr := s.tool(access, "update_recipe", map[string]any{"id": x, "is_active": false}); isErr {
		t.Fatal("update_recipe is_active false")
	}
	if r := s.recipeRow(x); r.IsActive || r.RemovedReason != "manual" {
		t.Fatalf("MCP не убрал: %+v", r)
	}
	if s.dishes(tomorrowTask) == was {
		t.Error("MCP убрал без замены в меню")
	}
	if txt, _ := s.tool(access, "find_recipes", map[string]any{}); strings.Contains(txt, was) {
		t.Errorf("find_recipes по умолчанию с убранным: %s", txt)
	}
	if txt, _ := s.tool(access, "find_recipes", map[string]any{"cooking_now": false}); !strings.Contains(txt, was) {
		t.Errorf("cooking_now false без убранного: %s", txt)
	}
	if txt, _ := s.tool(access, "get_recipe", map[string]any{"id": x}); !strings.Contains(txt, `"removed_at"`) ||
		!strings.Contains(txt, `"rated_at"`) || !strings.Contains(txt, `"removed_reason": "manual"`) {
		t.Errorf("get_recipe: %s", txt)
	}
	if _, isErr := s.tool(access, "update_recipes", map[string]any{"recipes": []map[string]any{{"id": x, "is_active": true}}}); isErr {
		t.Fatal("update_recipes is_active true")
	}
	if r := s.recipeRow(x); !r.IsActive || r.RemovedAt != nil {
		t.Fatalf("MCP не вернул: %+v", r)
	}
}

// Перенос: замена убранных в меню после миграции — один раз, тем же путём.
func TestSweepRemoved(t *testing.T) {
	s := newWP(t, "rm-sweep", false)
	tomorrowTask, was := s.dinnerOn("2026-11-17")
	todayTask, today := s.dinnerOn("2026-11-16")
	x, y := s.recipeID(was), s.recipeID(today)
	// Как после миграции: флаги уже стоят, меню ещё не заменено.
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{x, y}).Updates(map[string]any{"is_active": false, "removed_reason": "manual"})
	s.db.Exec("DELETE FROM schema_migrations WHERE id = ?", recipestore.SweepID)
	recipestore.SweepRemoved(s.db)
	if s.dishes(tomorrowTask) == was {
		t.Fatal("перенос не заменил завтра")
	}
	s.wantDishes("сегодня", todayTask, today)
	var n int64
	s.db.Raw("SELECT count(*) FROM schema_migrations WHERE id = ?", recipestore.SweepID).Scan(&n)
	if n != 1 {
		t.Fatal("нет отметки переноса")
	}
	// Второй раз — ничего: отметка стоит.
	s.swap(tomorrowTask, s.recipeID(s.dishes(tomorrowTask)), x)
	recipestore.SweepRemoved(s.db)
	if s.dishes(tomorrowTask) != was {
		t.Error("перенос прошёл второй раз")
	}
}
