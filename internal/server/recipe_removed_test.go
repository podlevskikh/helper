package server

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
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
// и «Оставить как есть» ставят fix_done_at, правка помощника и оценка — нет; новый рецепт с is_active: false — сразу
// убран руками (как в загрузке списком), removed_*, fix_done_at и updated_by_* тела игнорирует.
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
	// Новый рецепт с «Сейчас готовим: нет» (is_active: false) — сразу убран руками, сейчас; removed_at, removed_reason,
	// fix_done_at и updated_by_* из тела не берём; оценка 2 в форме — сразу убран оценкой.
	w := s.do(req{method: "POST", path: "/admin/api/recipes", token: s.o.Token, org: s.o.Org, body: map[string]any{
		"name": "Новый", "servings": 1, "is_active": false, "removed_at": "2020-01-01T00:00:00Z", "removed_reason": "rating",
		"fix_done_at": "2020-01-01T00:00:00Z", "rated_at": "2020-01-01T00:00:00Z", "dish_type_id": s.dinner,
		"updated_by_id": 999999, "updated_by_name": "Чужой"}})
	s.expect("новый", w, 201)
	if m := s.json(w); m["is_active"] != false || m["removed_reason"] != "manual" || m["fix_done_at"] != nil || m["rated_at"] != nil ||
		m["updated_by_id"] != nil || m["updated_by_name"] != nil {
		t.Fatalf("новый рецепт с is_active false: %v", m)
	}
	if r := s.recipeRow(s.recipeID("Новый")); r.RemovedAt == nil || !r.RemovedAt.Equal(clock.Now()) {
		t.Fatalf("новый убранный: removed_at %v, ждали сейчас", r.RemovedAt)
	}
	// Без is_active и с is_active: true — в доме.
	for name, body := range map[string]map[string]any{
		"Без поля":   {"name": "Без поля", "servings": 1, "removed_reason": "manual"},
		"С галочкой": {"name": "С галочкой", "servings": 1, "is_active": true, "removed_at": "2020-01-01T00:00:00Z"},
	} {
		w := s.do(req{method: "POST", path: "/admin/api/recipes", token: s.o.Token, org: s.o.Org, body: body})
		s.expect(name, w, 201)
		if m := s.json(w); m["is_active"] != true || m["removed_at"] != nil || m["removed_reason"] != "" {
			t.Fatalf("новый %q: %v", name, m)
		}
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

// kidOn — задача «Ужин малыша» дня и её блюда.
func (s *wp) kidOn(date string) (uint, string) {
	s.t.Helper()
	if x := findTask(s.dayTasks(s.o, date), "Ужин малыша"); x != nil {
		id := uint(x["id"].(float64))
		return id, s.dishes(id)
	}
	s.t.Fatalf("%s: нет ужина малыша", date)
	return 0, ""
}

// REC: замена убранного — для кого, как у плана недели: еде малыша только «малышу можно» или детский, взрослой — не
// детский; подходящего нет — блюдо пустое, а не чужое.
func TestRecipeRemoveKidMeal(t *testing.T) {
	s := newWP(t, "rm-kid", false)
	s.twice.routine(s.o, map[string]any{"kind": "food", "title": "Ужин малыша", "repeat_kind": "weekdays",
		"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{"17:30"},
		"assigned_to_user_id": s.h.UserID, "for_kid": true, "dishes": []map[string]any{{"dish_type_id": s.dinner}}})
	kidTask, a := s.kidOn("2026-11-17")
	if a == "" {
		t.Fatal("ужин малыша без блюда")
	}
	setKid := func(names ...string) {
		s.db.Model(&models.Recipe{}).Where("organization_id = ?", s.o.Org).Update("kid_ok", false)
		s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name IN ?", s.o.Org, names).Update("kid_ok", true)
	}
	// «Малышу можно» — только он и ещё один: убрали — у малыша встаёт тот, а не взрослое блюдо.
	p := s.other(a)
	pName := s.recipeRow(p).Name
	setKid(a, pName)
	s.must("POST", fmt.Sprintf("/recipes/%d/remove", s.recipeID(a)), nil)
	s.wantDishes("малышу — «малышу можно»", kidTask, pName)
	// Других «малышу можно» нет — блюдо малыша пустое.
	setKid(pName)
	s.must("POST", fmt.Sprintf("/recipes/%d/remove", p), nil)
	s.wantDishes("малышу нечего", kidTask, "")
	// Взрослый ужин: детские рецепты (audience = child) ему не ставим.
	adultTask, d := s.dinnerOn("2026-11-17")
	if d == "" || d == a || d == pName {
		t.Fatalf("взрослый ужин: %q", d)
	}
	s.db.Model(&models.Recipe{}).Where("organization_id = ? AND is_active AND name <> ?", s.o.Org, d).Update("audience", "child")
	s.must("POST", fmt.Sprintf("/recipes/%d/remove", s.recipeID(d)), nil)
	s.wantDishes("взрослому — не детское", adultTask, "")
}

// REC: удалить рецепт в доме — как убрать: с завтрашнего дня похожее блюдо, а не пустое; удалённую строку день больше
// не держит; чужой дом — 404.
func TestRecipeDeleteReplaces(t *testing.T) {
	s := newWP(t, "rm-delete", false)
	_, today := s.dinnerOn("2026-11-16")
	tomorrowTask, was := s.dinnerOn("2026-11-17")
	x := s.recipeID(today)
	if was != today {
		s.swap(tomorrowTask, s.recipeID(was), x)
	}
	other := s.owner("rm-delete-other")
	if w := s.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipes/%d", x), token: other.Token, org: other.Org}); w.Code != 404 {
		t.Fatalf("чужой дом: %d", w.Code)
	}
	s.expect("удалить", s.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipes/%d", x), token: s.o.Token, org: s.o.Org}), 200)
	if got := s.dishes(tomorrowTask); got == "" || got == today {
		t.Fatalf("завтра после удаления: %q", got)
	}
	var n int64
	s.db.Model(&models.Recipe{}).Where("id = ?", x).Count(&n)
	if n != 0 {
		t.Fatal("рецепт не удалён")
	}
	s.db.Model(&models.RecipeChange{}).Where("organization_id = ? AND reason = ? AND action = 'replaced' AND old_recipe_id = ?",
		s.o.Org, "recipe_removed", x).Count(&n)
	if n == 0 {
		t.Error("в журнале нет замены удалённого")
	}
}

// REC: оценка 3–5 возвращает в плане недели только замены последнего убирания оценкой: убрали руками → «Вернуть» →
// оценка 2 → оценка 5 — слот, заменённый ручным убиранием, остаётся.
func TestRecipeRatingRevertsOnlyLastRemoval(t *testing.T) {
	s := newWP(t, "rm-revert", false)
	p := s.approve(s.build("2026-11-23", 0))
	week := func() map[string]any { return s.weekPlans(s.o, "2026-11-23")["approved"].(map[string]any) }
	name := slotOf(p, "2026-11-24")["recipe_name"]
	x := s.recipeID(name)
	s.must("POST", fmt.Sprintf("/recipes/%d/remove", x), nil)
	sub := slotOf(week(), "2026-11-24")["recipe_name"]
	if sub == nil || sub == name {
		t.Fatalf("ручное убирание не заменило слот: %v", sub)
	}
	s.must("POST", fmt.Sprintf("/recipes/%d/restore", x), nil)
	withNow(t, "2026-11-16T08:00:00Z") // следующее убирание — позже
	if r := s.rate(x, 2); r["is_active"] != false || r["removed_reason"] != "rating" {
		t.Fatalf("оценка 2: %v", r)
	}
	withNow(t, "2026-11-16T09:00:00Z")
	if r := s.rate(x, 5); r["is_active"] != true || r["restored"] != true {
		t.Fatalf("оценка 5: %v", r)
	}
	if got := slotOf(week(), "2026-11-24")["recipe_name"]; got != sub {
		t.Errorf("оценка 5 вернула слот прежнего ручного убирания: %v, ждали %v", got, sub)
	}
}

// REC: «Поправить» — правка только ккал или короткого названия тоже поправка (снимок до правки).
func TestRecipeFixKcalShortName(t *testing.T) {
	s := newWP(t, "rm-fix-kcal", false)
	_, was := s.dinnerOn("2026-11-17")
	x := s.recipeID(was)
	ingr := s.recipeRow(x).Ingredients
	path := fmt.Sprintf("/recipes/%d", x)
	if r := s.must("PUT", path, map[string]any{"name": was, "ingredients": ingr, "servings": 1, "kcal": 350}); r["fix_done_at"] == nil {
		t.Errorf("правка ккал — не поправлено: %v", r)
	}
	y := s.other(was)
	yr := s.recipeRow(y)
	if r := s.must("PUT", fmt.Sprintf("/recipes/%d", y), map[string]any{"name": yr.Name, "ingredients": yr.Ingredients, "servings": 1,
		"short_name": "Коротко"}); r["fix_done_at"] == nil {
		t.Errorf("правка короткого названия — не поправлено: %v", r)
	}
}

// REC: правка формы читает рецепт до транзакции — вечерняя оценка 1 между чтением и записью не теряется (рецепт
// остаётся убранным оценкой).
func TestRecipeUpdateKeepsConcurrentRating(t *testing.T) {
	s := newWP(t, "rm-race", false)
	_, was := s.dinnerOn("2026-11-17")
	x := s.recipeID(was)
	s.rate(x, 3)
	ingr := s.recipeRow(x).Ingredients
	armed := true
	// Первое чтение рецепта в правке (вне транзакции) — тут же «вечерняя оценка 1» из другого соединения.
	if err := s.db.Callback().Query().After("gorm:query").Register("test:concurrent_rating", func(d *gorm.DB) {
		if !armed || d.Statement.Table != "recipes" {
			return
		}
		armed = false
		s.db.Exec(`UPDATE recipes SET rating = 1, rated_at = now(), is_active = false, removed_at = now(),
			removed_reason = 'rating' WHERE id = ?`, x)
	}); err != nil {
		t.Fatal(err)
	}
	s.must("PUT", fmt.Sprintf("/recipes/%d", x), map[string]any{"name": was, "ingredients": ingr, "servings": 1, "description": "Новое"})
	armed = false
	r := s.recipeRow(x)
	if r.Rating != 1 || r.IsActive || r.RemovedReason != "rating" || r.RemovedAt == nil || r.Description != "Новое" {
		t.Fatalf("правка затёрла оценку: rating %v, is_active %v, reason %q, description %q", r.Rating, r.IsActive, r.RemovedReason, r.Description)
	}
}

// REC: удаление берёт замки в том же порядке, что «Убрать» и оценка: сначала строку рецепта, потом batches.Lock.
// Пока строку держит другая транзакция, удаление не должно занять замок партий дома.
func TestRecipeDeleteLockOrder(t *testing.T) {
	s := newWP(t, "rm-lock", false)
	_, was := s.dinnerOn("2026-11-17")
	x := s.recipeID(was)
	hold := s.db.Begin()
	defer hold.Rollback()
	if err := hold.Exec("SELECT id FROM recipes WHERE id = ? FOR UPDATE", x).Error; err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- s.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipes/%d", x), token: s.o.Token, org: s.o.Org})
	}()
	// Ждём, пока удаление встанет на замке.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var n int64
		s.db.Raw(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n)
		if n > 0 {
			break
		}
		select {
		case w := <-done:
			t.Fatalf("удаление прошло мимо замка строки: %d", w.Code)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("удаление не встало на замке")
		}
		time.Sleep(20 * time.Millisecond)
	}
	free := false
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		return tx.Raw("SELECT pg_try_advisory_xact_lock(?::int, 1)", int32(s.o.Org)).Scan(&free).Error
	}); err != nil {
		t.Fatal(err)
	}
	if !free {
		t.Error("удаление держит batches.Lock, ожидая строку рецепта: обратный порядок замков")
	}
	hold.Rollback()
	if w := <-done; w.Code != 200 {
		t.Fatalf("удаление: %d %s", w.Code, w.Body.String())
	}
}

// REC: «где стоит» не показывает еду, которую кормит уже приготовленное (готовка раньше на два раза): убирание её
// не тронет.
func TestRecipeMenuUseSkipsCooked(t *testing.T) {
	s := newWP(t, "rm-use-cooked", false)
	todayTask, today := s.dinnerOn("2026-11-16")
	tomorrowTask, _ := s.dinnerOn("2026-11-17")
	x := s.recipeID(today)
	s.set(todayTask, x, tomorrowTask)
	s.wantDishes("завтра из готовки", tomorrowTask, today)
	for _, u := range objs(s.must("GET", fmt.Sprintf("/recipes/%d/menu-use", x), nil)["uses"]) {
		if u["date"] == "2026-11-17" {
			t.Errorf("menu-use показал еду из готовки: %v", u)
		}
	}
	s.must("POST", fmt.Sprintf("/recipes/%d/remove", x), nil)
	s.wantDishes("еда из готовки остаётся", tomorrowTask, today)
}

// leftInPlans — как на проде 12.12: у недели 23.11 утверждённый план и черновик; дни до 26.11 заведены, ужин 24.11
// поправили в дне (утверждённый план закрепил блюдо дня, черновик разошёлся с днём); рецепты ужина 28.11 обоих
// планов (дня ещё нет) убраны оценкой 1 переносом, а планы их держат: замена в плане не сошлась. Возвращает
// черновик, утверждённый план и убранные рецепты.
func (s *wp) leftInPlans() (draft, approved map[string]any, gone []uint) {
	s.t.Helper()
	approved = s.approve(s.build("2026-11-23", 0))
	draft = s.build("2026-11-23", approved["version"])
	withNow(s.t, "2026-11-20T07:00:00Z")
	task, was := s.dinnerOn("2026-11-24")
	s.swap(task, s.recipeID(was), s.other(was))
	for _, p := range []map[string]any{approved, draft} {
		gone = append(gone, s.recipeID(slotOf(p, "2026-11-28")["recipe_name"]))
	}
	s.db.Model(&models.Recipe{}).Where("id IN ?", gone).Updates(map[string]any{"is_active": false, "removed_reason": "rating",
		"rating": 1, "removed_at": clock.Now()})
	return draft, approved, gone
}

// hasGone — в плане с 27.11 (дни ещё не заведены: в заведённых план следует дню) ещё стоит один из рецептов gone —
// в слоте или в готовке.
func hasGone(p map[string]any, gone []uint) bool {
	for _, k := range []string{"slots", "cooks"} {
		for _, x := range objs(p[k]) {
			date := x["date"]
			if key, ok := x["key"].(map[string]any); ok {
				date = key["date"]
			}
			for _, id := range gone {
				if x["recipe_id"] == float64(id) && fmt.Sprint(date) >= "2026-11-27" {
					return true
				}
			}
		}
	}
	return false
}

func (s *wp) planOf(state string) map[string]any {
	s.t.Helper()
	p, _ := s.weekPlans(s.o, "2026-11-23")[state].(map[string]any)
	return p
}

// wantReplaced — слот 28.11 плана: похожее блюдо с пометкой recipe_removed, убранных рецептов в плане нет.
func (s *wp) wantReplaced(name string, p map[string]any, gone []uint) {
	s.t.Helper()
	if hasGone(p, gone) {
		s.t.Errorf("%s: убранный рецепт остался в плане: %v", name, slots(p))
	}
	if sl := slotOf(p, "2026-11-28"); !strings.Contains(fmt.Sprint(sl["reasons"]), "recipe_removed") {
		s.t.Errorf("%s: у замены нет пометки recipe_removed: %v", name, sl)
	}
}

// Прод 12.12: убранный рецепт остался в черновике и утверждённом плане (не в днях), планы разошлись с днями —
// «Заменить» в другом слоте и утверждение не падают 500: план сам ставит похожее блюдо вместо убранного.
func TestRemovedRecipeLeftInPlans(t *testing.T) {
	s := newWP(t, "rm-plan-left", false)
	_, _, gone := s.leftInPlans()
	for _, state := range []string{"approved", "draft"} {
		cur := s.planOf(state)
		sl := slotOf(cur, "2026-11-27")
		to := s.other(fmt.Sprint(sl["recipe_name"]), s.recipeRow(gone[0]).Name, s.recipeRow(gone[1]).Name)
		e := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/edit", cur["id"]), map[string]any{"version": cur["version"],
			"action": "replace", "slot": sl["key"], "recipe_id": to})
		if e["_code"] != 200 {
			t.Fatalf("%s: «Заменить»: %v", state, e)
		}
		if got := slotOf(e, "2026-11-27")["recipe_id"]; got != float64(to) {
			t.Errorf("%s: заменили не на то: %v", state, got)
		}
		s.wantReplaced(state, e, gone)
	}
}

// То же для утверждения черновика (без правок) и «Оставить» на убранном рецепте (400 bad_recipe).
func TestRemovedRecipeLeftInDraftApprove(t *testing.T) {
	s := newWP(t, "rm-plan-approve", false)
	draft, _, gone := s.leftInPlans()
	sl := slotOf(draft, "2026-11-28")
	if r := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/edit", draft["id"]), map[string]any{"version": draft["version"],
		"action": "pin", "slot": sl["key"]}); r["code"] != "bad_recipe" {
		t.Errorf("«Оставить» убранный: %v", r)
	}
	a := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/approve", draft["id"]), map[string]any{"version": draft["version"]})
	if a["_code"] != 200 {
		t.Fatalf("утверждение: %v", a)
	}
	s.wantReplaced("утверждённый", a, gone)
}

// Перенос 2026-12-removed-recipes-sweep-plans: убранные, что остались только в планах, заменяются один раз.
func TestSweepRemovedPlans(t *testing.T) {
	s := newWP(t, "rm-sweep-plans", false)
	_, _, gone := s.leftInPlans()
	s.db.Exec("DELETE FROM schema_migrations WHERE id = ?", recipestore.SweepPlansID)
	recipestore.SweepRemovedPlans(s.db)
	for _, state := range []string{"approved", "draft"} {
		s.wantReplaced(state, s.planOf(state), gone)
	}
	var n int64
	s.db.Raw("SELECT count(*) FROM schema_migrations WHERE id = ?", recipestore.SweepPlansID).Scan(&n)
	if n != 1 {
		t.Fatal("нет отметки переноса")
	}
	// Второй раз — ничего: отметка стоит.
	d := s.planOf("draft")
	s.db.Model(&models.Recipe{}).Where("id = ?", s.recipeID(slotOf(d, "2026-11-27")["recipe_name"])).Update("is_active", false)
	recipestore.SweepRemovedPlans(s.db)
	if got := s.planOf("draft"); got["version"] != d["version"] {
		t.Errorf("перенос прошёл второй раз: версия %v → %v", d["version"], got["version"])
	}
}
