package server

import (
	"fmt"
	"testing"
)

// WP-04: еда «для малыша» (for_kid): порции по умолчанию ½, флаг в дне; «как кормим» (feed_mode) хранится;
// совместимые типы блюда (dish_types) — подбор рецепта среди них; старое приложение новых полей не затирает.
func TestKidMeals(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "kidmeals")
	withNow(t, "2026-11-16T06:00:00Z") // понедельник
	breakfast := e.dishType(hm.o, "Завтрак")
	snack := e.dishType(hm.o, "Перекус")
	soup := e.dishType(hm.o, "Суп")
	e.recipe(hm.o, "Борщ", soup)
	path := func(id any) string { return fmt.Sprintf("/admin/api/routines/%v", id) }
	get := func(id any) map[string]any {
		return e.json(e.do(req{method: "GET", path: path(id), token: hm.o.Token, org: hm.o.Org}))
	}
	meal := func(title, at string, dish map[string]any, extra map[string]any) map[string]any {
		b := map[string]any{"kind": "food", "title": title, "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
			"time_mode": "exact", "times": []string{at}, "assigned_to_user_id": hm.h.UserID, "dishes": []map[string]any{dish}}
		for k, v := range extra {
			b[k] = v
		}
		return b
	}
	dinner := e.routine(hm.o, meal("Ужин", "18:30", map[string]any{"dish_type_id": soup, "servings_half": 4}, nil))
	if r := get(dinner); r["for_kid"] != false || r["feed_mode"] != "cook" || r["feed_from_routine_id"] != nil {
		t.Errorf("обычная еда: for_kid %v, feed_mode %v, from %v", r["for_kid"], r["feed_mode"], r["feed_from_routine_id"])
	}

	// Детский завтрак: порции не названы — ½; совместимые типы — завтрак или перекус; рецептов пока нет.
	kidBody := meal("Завтрак малыша", "07:30", map[string]any{"dish_type_id": breakfast, "dish_types": []any{breakfast, snack}},
		map[string]any{"for_kid": true, "feed_mode": "nocook"})
	kid := e.routine(hm.o, kidBody)
	r := get(kid)
	d := r["dishes"].([]any)[0].(map[string]any)
	if r["for_kid"] != true || r["feed_mode"] != "nocook" || d["servings"] != 0.5 || fmt.Sprint(d["dish_types"]) != fmt.Sprint([]any{breakfast, snack}) {
		t.Fatalf("детская еда: for_kid %v, feed_mode %v, блюдо %v", r["for_kid"], r["feed_mode"], d)
	}
	// Рецепт перекуса появился — встаёт в детский завтрак (рецептов завтрака нет).
	puree := e.recipe(hm.o, "Пюре", snack)
	task := findTask(e.dayTasks(hm.o, "2026-11-18"), "Завтрак малыша")
	if task == nil || task["for_kid"] != true || task["servings"] != 0.5 {
		t.Fatalf("детская еда в дне: %v", task)
	}
	if ds := task["dishes"].([]any); ds[0].(map[string]any)["recipe_id"] != puree {
		t.Errorf("совместимый тип: блюдо %v, ждали рецепт %v", ds[0], puree)
	}
	if adult := findTask(e.dayTasks(hm.o, "2026-11-18"), "Ужин"); adult == nil || adult["for_kid"] == true {
		t.Errorf("взрослый ужин помечен детским: %v", adult)
	}
	// Подбор при заведении дня тоже берёт совместимый тип: новый день — сразу с пюре.
	lunch := e.routine(hm.o, meal("Обед малыша", "11:30", map[string]any{"dish_type_id": breakfast, "dish_types": []any{breakfast, snack}},
		map[string]any{"for_kid": true}))
	if task := findTask(e.dayTasks(hm.o, "2026-11-19"), "Обед малыша"); task == nil || task["dishes"].([]any)[0].(map[string]any)["recipe_id"] != puree {
		t.Errorf("подбор при заведении дня: %v", task)
	}

	// «Как кормим»: часть другой еды — нужна еда этого дома, не она сама.
	put := func(id any, b map[string]any) int {
		return e.do(req{method: "PUT", path: path(id), token: hm.o.Token, org: hm.o.Org, body: b}).Code
	}
	other := e.owner("kidmeals-other")
	otherSoup := e.dishType(other, "Суп")
	foreign := e.routine(other, map[string]any{"kind": "food", "title": "Чужой ужин", "repeat_kind": "weekdays", "weekdays": []int{1},
		"time_mode": "exact", "times": []string{"18:00"}, "assigned_to_user_id": other.UserID,
		"dishes": []map[string]any{{"dish_type_id": otherSoup, "servings_half": 2}}})
	clean := e.routine(hm.o, map[string]any{"kind": "clean", "title": "Кухня", "repeat_kind": "weekdays", "weekdays": []int{1},
		"time_mode": "any", "assigned_to_user_id": hm.h.UserID})
	from := func(mode string, src any) map[string]any {
		return meal("Ужин малыша", "17:30", map[string]any{"dish_type_id": soup}, map[string]any{"for_kid": true, "feed_mode": mode, "feed_from_routine_id": src})
	}
	kidDinner := e.routine(hm.o, from("from_meal", dinner))
	if r := get(kidDinner); r["feed_mode"] != "from_meal" || r["feed_from_routine_id"] != dinner {
		t.Errorf("часть ужина: %v %v", r["feed_mode"], r["feed_from_routine_id"])
	}
	for name, b := range map[string]map[string]any{
		"без еды-источника":       from("from_meal", nil),
		"сама из себя":            from("from_meal", kidDinner),
		"чужой дом":               from("from_meal", foreign),
		"не еда":                  from("from_meal", clean),
		"неизвестный способ":      from("microwave", nil),
		"чужой совместимый тип":   meal("Ужин малыша", "17:30", map[string]any{"dish_type_id": soup, "dish_types": []any{soup, otherSoup}}, nil),
		"детское у уборки":        {"kind": "clean", "title": "Кухня", "repeat_kind": "weekdays", "weekdays": []int{1}, "time_mode": "any", "assigned_to_user_id": hm.h.UserID, "for_kid": true},
		"шесть совместимых типов": meal("Ужин малыша", "17:30", map[string]any{"dish_type_id": soup, "dish_types": []any{soup, breakfast, snack, soup + 1000, soup + 1001, soup + 1002}}, nil),
	} {
		if code := put(kidDinner, b); code != 400 {
			t.Errorf("%s: код %d, ждали 400", name, code)
		}
	}
	// Другой способ — источник не нужен и сбрасывается.
	if code := put(kidDinner, from("stock", dinner)); code != 200 {
		t.Fatalf("из запаса: %d", code)
	}
	if r := get(kidDinner); r["feed_mode"] != "stock" || r["feed_from_routine_id"] != nil {
		t.Errorf("из запаса: %v %v", r["feed_mode"], r["feed_from_routine_id"])
	}
	e.expect("снова часть ужина", e.do(req{method: "PUT", path: path(kidDinner), token: hm.o.Token, org: hm.o.Org, body: from("from_meal", dinner)}), 200)

	// Старое приложение: полей нет — for_kid, feed_mode, источник и совместимые типы остаются; порции ½ тоже.
	old := meal("Завтрак малыша", "07:45", map[string]any{"dish_type_id": breakfast, "servings": 1}, nil)
	if code := put(kid, old); code != 200 {
		t.Fatalf("правка старым приложением: %d", code)
	}
	r = get(kid)
	d = r["dishes"].([]any)[0].(map[string]any)
	if r["for_kid"] != true || r["feed_mode"] != "nocook" || d["servings"] != 0.5 || fmt.Sprint(d["dish_types"]) != fmt.Sprint([]any{breakfast, snack}) {
		t.Errorf("старое приложение затёрло: for_kid %v, feed_mode %v, блюдо %v", r["for_kid"], r["feed_mode"], d)
	}
	oldDinner := meal("Ужин малыша", "17:30", map[string]any{"dish_type_id": soup, "servings": 1}, nil)
	if code := put(kidDinner, oldDinner); code != 200 {
		t.Fatalf("правка ужина малыша старым приложением: %d", code)
	}
	if r := get(kidDinner); r["feed_mode"] != "from_meal" || r["feed_from_routine_id"] != dinner {
		t.Errorf("старое приложение затёрло источник: %v %v", r["feed_mode"], r["feed_from_routine_id"])
	}
	// Тип блюда поменяли — прежние совместимые не к нему.
	old["dishes"] = []map[string]any{{"dish_type_id": snack, "servings": 1}}
	put(kid, old)
	if d := get(kid)["dishes"].([]any)[0].(map[string]any); fmt.Sprint(d["dish_types"]) != fmt.Sprint([]any{snack}) {
		t.Errorf("смена типа: %v", d["dish_types"])
	}
	// Снять «для малыша» можно; уборка не бывает детской.
	if code := put(lunch, meal("Обед малыша", "11:30", map[string]any{"dish_type_id": breakfast, "servings_half": 1}, map[string]any{"for_kid": false})); code != 200 {
		t.Fatalf("снять флаг: %d", code)
	}
	if r := get(lunch); r["for_kid"] != false {
		t.Errorf("флаг не снялся: %v", r["for_kid"])
	}

	// Тип, который стоит совместимым у блюда, не удаляется.
	e.expect("перекус совместимый у обеда", e.do(req{method: "PUT", path: path(lunch), token: hm.o.Token, org: hm.o.Org,
		body: meal("Обед малыша", "11:30", map[string]any{"dish_type_id": soup, "dish_types": []any{soup, breakfast}, "servings_half": 1}, nil)}), 200)
	e.do(req{method: "PUT", path: path(kid), token: hm.o.Token, org: hm.o.Org,
		body: meal("Завтрак малыша", "07:30", map[string]any{"dish_type_id": soup, "dish_types": []any{soup}}, nil)})
	if d := get(kid)["dishes"].([]any)[0].(map[string]any); d["servings"] != 0.5 {
		t.Errorf("детская еда, новое блюдо без порций: %v", d)
	}
	e.expect("удалить совместимый тип", e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/dish-types/%.0f", breakfast),
		token: hm.o.Token, org: hm.o.Org}), 409)

	// Источник удалили — детский ужин готовится сам.
	e.expect("удалить ужин", e.do(req{method: "DELETE", path: path(dinner), token: hm.o.Token, org: hm.o.Org}), 200)
	if r := get(kidDinner); r["feed_mode"] != "cook" || r["feed_from_routine_id"] != nil {
		t.Errorf("источник удалён: %v %v", r["feed_mode"], r["feed_from_routine_id"])
	}
}

// WP-04: тип «Перекус» — с reuse существующий (Snack, Перекус, на любом языке приложения) берётся без 409.
func TestSnackDishType(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "snack")
	ensure := func(name string, code int) float64 {
		t.Helper()
		w := e.do(req{method: "POST", path: "/admin/api/dish-types", token: hm.o.Token, org: hm.o.Org,
			body: map[string]any{"name": name, "reuse": true}})
		e.expect("перекус "+name, w, code)
		return e.json(w)["id"].(float64)
	}
	snack := e.dishType(hm.o, "Snack")
	if got := ensure("Перекус", 200); got != snack {
		t.Errorf("Перекус при Snack: %v, ждали %v", got, snack)
	}
	if got := ensure("snack ", 200); got != snack {
		t.Errorf("snack: %v", got)
	}
	// Без reuse — как было (RT-11): дубль имени → 409.
	e.expect("дубль без reuse", e.do(req{method: "POST", path: "/admin/api/dish-types", token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"name": "snack"}}), 409)

	// В доме без перекуса — создаётся.
	other := e.owner("snack-other")
	w := e.do(req{method: "POST", path: "/admin/api/dish-types", token: other.Token, org: other.Org,
		body: map[string]any{"name": "Перекус", "reuse": true}})
	e.expect("новый перекус", w, 201)
	if e.json(w)["name"] != "Перекус" {
		t.Errorf("имя: %v", e.json(w))
	}
	// Свой тип с reuse: такой же — тот же.
	own := e.dishType(hm.o, "Выпечка")
	if got := ensure("выпечка", 200); got != own {
		t.Errorf("Выпечка: %v", got)
	}
}

// WP-04, MCP: for_kid, feed_mode, feed_from_routine_id и dish_types в list_routines, create_routine, update_routine;
// детская еда без порций — 0.5; for_kid в get_menu.
func TestMCPKidMeals(t *testing.T) {
	x := newMCPHome(t, "mcpKid", "tasks", "kitchen")
	all := []int{1, 2, 3, 4, 5, 6, 7}
	breakfast, snack := x.dishType(x.o, "Завтрак"), x.dishType(x.o, "Перекус")
	x.recipe(x.o, "Пюре", snack)
	dinner := x.ok("create_routine", map[string]any{"request_id": "d", "kind": "food", "title": "Ужин", "weekdays": all, "person_id": x.h.UserID,
		"time_mode": "exact", "times": []string{"23:00"}, "dishes": []map[string]any{{"dish_type_id": snack, "servings": 2}}})
	if dinner["for_kid"] != nil || dinner["feed_mode"] != "cook" {
		t.Errorf("обычная еда: %v", dinner)
	}
	kid := x.ok("create_routine", map[string]any{"request_id": "k", "kind": "food", "title": "Завтрак малыша", "weekdays": all, "person_id": x.h.UserID,
		"time_mode": "exact", "times": []string{"23:30"}, "for_kid": true, "feed_mode": "nocook",
		"dishes": []map[string]any{{"dish_type_id": breakfast, "dish_types": []any{breakfast, snack}}}})
	d := kid["dishes"].([]any)[0].(map[string]any)
	if kid["for_kid"] != true || kid["feed_mode"] != "nocook" || d["servings"] != 0.5 || str(d["dish_types"]) != fmt.Sprintf("[%v,%v]", breakfast, snack) {
		t.Fatalf("детская еда: %v", kid)
	}
	x.fail("bad_feed_from", "create_routine", map[string]any{"request_id": "k2", "kind": "food", "title": "Ужин малыша", "weekdays": all, "person_id": x.h.UserID,
		"for_kid": true, "feed_mode": "from_meal", "dishes": []map[string]any{{"dish_type_id": snack}}})

	// Правка: поменяли только способ — флаг, порции и совместимые типы остались.
	_, upd := x.confirm("update_routine", map[string]any{"id": kid["id"], "version": kid["version"], "feed_mode": "from_meal", "feed_from_routine_id": dinner["id"]})
	d = upd["dishes"].([]any)[0].(map[string]any)
	if upd["for_kid"] != true || upd["feed_mode"] != "from_meal" || upd["feed_from_routine_id"] != dinner["id"] || d["servings"] != 0.5 || len(d["dish_types"].([]any)) != 2 {
		t.Errorf("правка способа: %v", upd)
	}
	var found bool
	for _, r := range x.ok("list_routines", nil)["routines"].([]any) {
		if m := r.(map[string]any); m["id"] == kid["id"] {
			found = m["for_kid"] == true && m["feed_mode"] == "from_meal"
		}
	}
	if !found {
		t.Error("list_routines без полей детской еды")
	}
	for _, m := range x.ok("get_menu", map[string]any{"from": x.day(1), "days": 1})["meals"].([]any) {
		if m := m.(map[string]any); (m["meal"] == "Завтрак малыша") != (m["for_kid"] == true) {
			t.Errorf("get_menu: %v", m)
		}
	}
}

// WP-04, RT-68: правка задачи еды не меняет уже стоящие рецепты совместимого типа (перекус в детском завтраке).
func TestKidMealsKeepRecipes(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "kidkeep")
	withNow(t, "2026-11-16T06:00:00Z")
	breakfast, snack := e.dishType(hm.o, "Завтрак"), e.dishType(hm.o, "Перекус")
	for _, n := range []string{"Пюре", "Йогурт", "Банан", "Груша", "Творог"} {
		e.recipe(hm.o, n, snack)
	}
	body := map[string]any{"kind": "food", "title": "Завтрак малыша", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
		"time_mode": "exact", "times": []string{"07:30"}, "assigned_to_user_id": hm.h.UserID, "for_kid": true,
		"dishes": []map[string]any{{"dish_type_id": breakfast, "dish_types": []any{breakfast, snack}}}}
	id := e.routine(hm.o, body)
	days := []string{"2026-11-16", "2026-11-17", "2026-11-18", "2026-11-19"}
	recipes := func() []any {
		var out []any
		for _, d := range days {
			task := findTask(e.dayTasks(hm.o, d), "Завтрак малыша")
			if task == nil {
				t.Fatalf("%s: нет завтрака", d)
			}
			out = append(out, task["dishes"].([]any)[0].(map[string]any)["recipe_id"])
		}
		return out
	}
	before := recipes()
	body["feed_mode"] = "nocook"
	e.expect("правка", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%v", id), token: hm.o.Token, org: hm.o.Org, body: body}), 200)
	if after := recipes(); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("рецепты поменялись после правки: %v → %v", before, after)
	}
}

// WP-04: «часть другой еды» без цепочек; источник перестал быть обычной едой — зависимая снова «готовить».
func TestKidMealsFeedSource(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "kidsrc")
	withNow(t, "2026-11-16T06:00:00Z")
	soup := e.dishType(hm.o, "Суп")
	meal := func(title string, extra map[string]any) map[string]any {
		b := map[string]any{"kind": "food", "title": title, "repeat_kind": "weekdays", "weekdays": []int{1},
			"time_mode": "exact", "times": []string{"18:00"}, "assigned_to_user_id": hm.h.UserID,
			"dishes": []map[string]any{{"dish_type_id": soup, "servings_half": 2}}}
		for k, v := range extra {
			b[k] = v
		}
		return b
	}
	path := func(id any) string { return fmt.Sprintf("/admin/api/routines/%v", id) }
	get := func(id any) map[string]any {
		return e.json(e.do(req{method: "GET", path: path(id), token: hm.o.Token, org: hm.o.Org}))
	}
	dinner := e.routine(hm.o, meal("Ужин", nil))
	lunch := e.routine(hm.o, meal("Обед", nil))
	kid := e.routine(hm.o, meal("Ужин малыша", map[string]any{"for_kid": true, "feed_mode": "from_meal", "feed_from_routine_id": dinner}))
	// Цепочка: источник сам — часть другой еды.
	e.expect("цепочка", e.do(req{method: "POST", path: "/admin/api/routines", token: hm.o.Token, org: hm.o.Org,
		body: meal("Перекус", map[string]any{"feed_mode": "from_meal", "feed_from_routine_id": kid})}), 400)
	// Источник стал частью другой еды — зависимая готовится сама.
	e.expect("ужин — часть обеда", e.do(req{method: "PUT", path: path(dinner), token: hm.o.Token, org: hm.o.Org,
		body: meal("Ужин", map[string]any{"feed_mode": "from_meal", "feed_from_routine_id": lunch})}), 200)
	if r := get(kid); r["feed_mode"] != "cook" || r["feed_from_routine_id"] != nil {
		t.Errorf("источник стал частью: %v %v", r["feed_mode"], r["feed_from_routine_id"])
	}
	// Источник перестал быть едой — то же.
	e.expect("снова из ужина", e.do(req{method: "PUT", path: path(kid), token: hm.o.Token, org: hm.o.Org,
		body: meal("Ужин малыша", map[string]any{"feed_mode": "from_meal", "feed_from_routine_id": lunch})}), 200)
	e.expect("обед стал уборкой", e.do(req{method: "PUT", path: path(lunch), token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"kind": "other", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{1}, "time_mode": "any", "assigned_to_user_id": hm.h.UserID}}), 200)
	if r := get(kid); r["feed_mode"] != "cook" || r["feed_from_routine_id"] != nil {
		t.Errorf("источник не еда: %v %v", r["feed_mode"], r["feed_from_routine_id"])
	}
}
