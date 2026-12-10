package server

import (
	"fmt"
	"testing"
)

// WP-01: ½ в распорядке («Когда и сколько» и «другие дни»), в дне, у блюда и в покупках (½ × 120 г = 60 г);
// пределы ½..20; 0 — «как обычно».
func TestServingsHalves(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "halves")
	withNow(t, "2026-11-16T06:00:00Z") // понедельник
	porridge := e.dishType(hm.o, "Каша")
	e.recipe(hm.o, "Овсянка", porridge)
	body := func(dish map[string]any, groups any) map[string]any {
		dish["dish_type_id"] = porridge
		b := map[string]any{"kind": "food", "title": "Завтрак малыша", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
			"time_mode": "exact", "times": []string{"08:00"}, "assigned_to_user_id": hm.o.UserID,
			"dishes": []map[string]any{dish}}
		if groups != nil {
			b["day_groups"] = groups
		}
		return b
	}
	weekend := []map[string]any{{"weekdays": []int{6, 7}, "times": []string{"10:00"}, "servings_half": []int{3}}}
	id := e.routine(hm.o, body(map[string]any{"servings_half": 1}, weekend))

	got := e.json(e.do(req{method: "GET", path: fmt.Sprintf("/admin/api/routines/%v", id), token: hm.o.Token, org: hm.o.Org}))
	if d := got["dishes"].([]any)[0].(map[string]any); d["servings"] != 0.5 {
		t.Errorf("блюдо распорядка: %v", d)
	}
	if g := got["day_groups"].([]any)[0].(map[string]any); fmt.Sprint(g["servings"]) != "[1.5]" {
		t.Errorf("«другие дни»: %v", g)
	}
	check := func(date string, servings float64) map[string]any {
		t.Helper()
		task := findTask(e.dayTasks(hm.o, date), "Завтрак малыша")
		if task == nil {
			t.Fatalf("%s: нет завтрака", date)
		}
		if task["servings"] != servings || task["usual_servings"] != servings {
			t.Errorf("%s: порции %v, обычно %v; ждали %v", date, task["servings"], task["usual_servings"], servings)
		}
		if d, _ := task["dishes"].([]any); len(d) != 1 || d[0].(map[string]any)["servings"] != servings {
			t.Errorf("%s: блюда %v", date, task["dishes"])
		}
		return task
	}
	friday := check("2026-11-20", 0.5)
	check("2026-11-21", 1.5)

	// Порции дня: servings_half; 0 — как обычно.
	path := fmt.Sprintf("/admin/api/tasks/%v/servings", friday["id"])
	set := func(b map[string]any) (int, map[string]any) {
		w := e.do(req{method: "PUT", path: path, token: hm.o.Token, org: hm.o.Org, body: b})
		if w.Code != 200 {
			return w.Code, nil
		}
		return w.Code, e.json(w)
	}
	if code, r := set(map[string]any{"servings_half": 5}); code != 200 || r["servings"] != 2.5 {
		t.Errorf("2½ на день: %d %v", code, r)
	}
	if code, r := set(map[string]any{"servings_half": 0}); code != 200 || r["servings"] != 0.5 {
		t.Errorf("как обычно: %d %v", code, r)
	}
	for name, b := range map[string]map[string]any{
		"21 порция":   {"servings_half": 41},
		"меньше нуля": {"servings_half": -1},
		"пусто":       {},
	} {
		if code, _ := set(b); code != 400 {
			t.Errorf("%s: код %d, ждали 400", name, code)
		}
	}
	// Распорядок: от ½ до 20.
	put := func(b map[string]any) int {
		return e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%v", id), token: hm.o.Token, org: hm.o.Org, body: b}).Code
	}
	for name, b := range map[string]map[string]any{
		"0 у блюда":          body(map[string]any{"servings_half": 0}, nil),
		"больше 20 у блюда":  body(map[string]any{"servings": 20.5}, nil),
		"0 в «других днях»":  body(map[string]any{"servings_half": 1}, []map[string]any{{"weekdays": []int{6}, "times": []string{"10:00"}, "servings_half": []int{0}}}),
		"41 в «других днях»": body(map[string]any{"servings_half": 1}, []map[string]any{{"weekdays": []int{6}, "times": []string{"10:00"}, "servings_half": []int{41}}}),
	} {
		if code := put(b); code != 400 {
			t.Errorf("%s: код %d, ждали 400", name, code)
		}
	}
	if code := put(body(map[string]any{"servings_half": 40}, nil)); code != 200 {
		t.Errorf("20 порций: %d", code)
	}
}

// WP-01, WP-02: покупки — количество = половинки ÷ 2 × на порцию; штучное вверх после суммы по списку (SHOP-42).
func TestServingsHalvesShopping(t *testing.T) {
	s := newShop(t, "halves")
	chicken := s.recipe("Курица малышу", "Курица — 120 г")
	egg := s.recipe("Яйцо малышу", "Яйца — 1 шт")
	lunch := s.meal(1, "Обед", chicken, 1)
	s.admin("PUT", fmt.Sprintf("/tasks/%d/servings", lunch.ID), map[string]any{"servings_half": 1}, 200)
	for _, day := range []int{1, 2, 3} {
		b := s.meal(day, "Завтрак", egg, 1)
		s.admin("PUT", fmt.Sprintf("/tasks/%d/servings", b.ID), map[string]any{"servings_half": 1}, 200)
	}
	s.collect(s.h, 4)
	s.want("½ × 120 г и три раза по ½ яйца: 1,5 → 2 шт после суммы, не 3", "Курица 60 г; Яйца 2 шт")
}

// WP-03: старое приложение на новом сервере. Видит 2.5; шлёт servings числом: 2.5 как есть, целое, равное
// округлённому текущему (3 при 2½), ½ не затирает; другое число — правка. «Другие дни» без поля — не стираются.
func TestServingsHalvesOldApp(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "halvesold")
	withNow(t, "2026-11-16T06:00:00Z")
	soup := e.dishType(hm.o, "Суп")
	e.recipe(hm.o, "Борщ", soup)
	newBody := map[string]any{"kind": "food", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
		"time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": hm.o.UserID,
		"dishes":     []map[string]any{{"dish_type_id": soup, "servings_half": 5}},
		"day_groups": []map[string]any{{"weekdays": []int{6, 7}, "times": []string{"14:00"}, "servings_half": []int{1}}}}
	id := e.routine(hm.o, newBody)
	get := func() map[string]any {
		return e.json(e.do(req{method: "GET", path: fmt.Sprintf("/admin/api/routines/%v", id), token: hm.o.Token, org: hm.o.Org}))
	}
	put := func(dishServings any) {
		t.Helper()
		b := map[string]any{"kind": "food", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
			"time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": hm.o.UserID,
			"dishes": []map[string]any{{"dish_type_id": soup, "servings": dishServings}}}
		e.expect("правка старым приложением", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%v", id),
			token: hm.o.Token, org: hm.o.Org, body: b}), 200)
	}
	dish := func() any { return get()["dishes"].([]any)[0].(map[string]any)["servings"] }

	put(2.5)
	if dish() != 2.5 {
		t.Errorf("2.5 как есть: %v", dish())
	}
	put(3)
	if dish() != 2.5 {
		t.Errorf("3 вместо 2½ затёрло ½: %v", dish())
	}
	if g := get()["day_groups"].([]any); len(g) != 1 || fmt.Sprint(g[0].(map[string]any)["servings"]) != "[0.5]" {
		t.Errorf("«другие дни» после правки без поля: %v", g)
	}
	// «Другие дни» старым приложением: 1 вместо ½ — ½ остаётся; 2 — правка.
	putGroups := func(sv any) {
		t.Helper()
		b := map[string]any{"kind": "food", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
			"time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": hm.o.UserID,
			"dishes":     []map[string]any{{"dish_type_id": soup, "servings": 2.5}},
			"day_groups": []map[string]any{{"weekdays": []int{6, 7}, "times": []string{"14:00"}, "servings": sv}}}
		e.expect("«другие дни» старым приложением", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%v", id),
			token: hm.o.Token, org: hm.o.Org, body: b}), 200)
	}
	groupServings := func() string { return fmt.Sprint(get()["day_groups"].([]any)[0].(map[string]any)["servings"]) }
	putGroups([]int{1})
	if g := groupServings(); g != "[0.5]" {
		t.Errorf("1 вместо ½ в «других днях» затёрло ½: %v", g)
	}
	putGroups([]int{2})
	if g := groupServings(); g != "[2]" {
		t.Errorf("2 в «других днях» — правка: %v", g)
	}
	put(3.5)
	if dish() != 3.5 {
		t.Errorf("шаг старого приложения +1: %v", dish())
	}
	put(2)
	if dish() != 2.0 {
		t.Errorf("2 — правка: %v", dish())
	}

	// Старое приложение убрало первое блюдо: [суп 2½, второе 3] → [второе 3]. Это не «округлённый суп», а 3.
	main := e.dishType(hm.o, "Второе")
	e.recipe(hm.o, "Котлеты", main)
	base := map[string]any{"kind": "food", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
		"time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": hm.o.UserID}
	putDishes := func(dishes []map[string]any) {
		t.Helper()
		b := map[string]any{"dishes": dishes}
		for k, v := range base {
			b[k] = v
		}
		e.expect("блюда", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%v", id), token: hm.o.Token, org: hm.o.Org, body: b}), 200)
	}
	putDishes([]map[string]any{{"dish_type_id": soup, "servings_half": 5}, {"dish_type_id": main, "servings_half": 6}})
	putDishes([]map[string]any{{"dish_type_id": main, "servings": 3}})
	if dish() != 3.0 {
		t.Errorf("убрали суп — второе 3, а не 2½ супа: %v", dish())
	}

	// Порции дня: старое приложение шлёт servings.
	task := findTask(e.dayTasks(hm.o, "2026-11-18"), "Обед")
	path := fmt.Sprintf("/admin/api/tasks/%v/servings", task["id"])
	day := func(b map[string]any) any {
		w := e.do(req{method: "PUT", path: path, token: hm.o.Token, org: hm.o.Org, body: b})
		e.expect("порции дня", w, 200)
		return e.json(w)["servings"]
	}
	if got := day(map[string]any{"servings_half": 3}); got != 1.5 {
		t.Errorf("1½: %v", got)
	}
	if got := day(map[string]any{"servings": 2}); got != 1.5 {
		t.Errorf("2 вместо 1½ затёрло ½: %v", got)
	}
	if got := day(map[string]any{"servings": 2.5}); got != 2.5 {
		t.Errorf("2.5 от старого: %v", got)
	}
	if got := day(map[string]any{"servings": 4}); got != 4.0 {
		t.Errorf("4 от старого: %v", got)
	}
}
