package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/clock"
)

// «Взять из меню» в новом доме (EDITS.md № 12 во фронте): рецепт сразу в заведённые дни, причина пустоты, пустое
// добавление не помечает дни.

// dayMeals — «Завтрак: Овсянка | Обед: -» по дню ответа меню.
func dayMeals(day map[string]any) string {
	out := ""
	for i, m := range objs(day["meals"]) {
		if i > 0 {
			out += " | "
		}
		dishes := fmt.Sprint(m["dishes"])
		if dishes == "[]" {
			dishes = "-"
		}
		out += fmt.Sprint(m["meal"], ": ", dishes)
	}
	return out
}

// mealRecipes — рецепты приёма пищи регулярной задачи в день n: «Овсянка» или «-».
func (s *shop) mealRecipes(day int, title string) string {
	s.t.Helper()
	var names []string
	s.db.Raw(`SELECT r.name FROM schedule_tasks st
		JOIN daily_schedules ds ON ds.id = st.schedule_id
		JOIN meal_recipes mr ON mr.schedule_task_id = st.id
		JOIN recipes r ON r.id = mr.recipe_id
		WHERE st.organization_id = ? AND ds.date = ? AND st.title = ? ORDER BY r.name`,
		s.o.Org, clock.OrgToday(s.db, s.o.Org).AddDate(0, 0, day), title).Scan(&names)
	if len(names) == 0 {
		return "-"
	}
	return fmt.Sprint(names)
}

// SHOP-33…35.
func TestShoppingMenuEmptyHome(t *testing.T) {
	withNow(t, "2026-12-03T06:00:00Z") // утро: сегодняшний завтрак ещё впереди
	s := newShop(t, "menuempty")

	// SHOP-34: еды в «Ритме дома» нет — no_meals.
	p := s.ok(s.h, "GET", "/menu?days=3", nil, 200)
	if p["empty"] != "no_meals" || fmt.Sprint(p["no_products"]) != "[]" || dayMeals(objs(p["days"])[0]) != "" {
		t.Fatalf("без еды: %v", p)
	}

	// День из онбординга: завтрак и обед с сегодняшнего дня, рецептов нет.
	today, _ := planDates(s.env, s.o)
	every := []int{1, 2, 3, 4, 5, 6, 7}
	code, res := s.postPlan(s.o, map[string]any{"draft_id": "d-" + uniq(), "people": []any{}, "tasks": []map[string]any{
		{"key": "breakfast", "title": "Завтрак", "kind": "food", "time_mode": "exact", "times": []string{"08:30"}, "weekdays": every, "start_date": today},
		{"key": "lunch", "title": "Обед", "kind": "food", "time_mode": "exact", "times": []string{"13:00"}, "weekdays": every, "start_date": today},
	}})
	if code != 201 {
		t.Fatalf("план: %d %v", code, res)
	}
	types := map[string]uint{}
	for _, d := range objs(res["dish_types"]) {
		types[fmt.Sprint(d["name"])] = uintOf(d["id"])
	}

	// SHOP-34: приёмы пищи есть, рецептов нет — no_recipes, дни с приёмами пищи без блюд, добавлять нечего.
	p = s.ok(s.h, "GET", "/menu?days=3", nil, 200)
	days := objs(p["days"])
	if p["empty"] != "no_recipes" || fmt.Sprint(p["new_days"]) != "[]" || len(days) != 3 ||
		dayMeals(days[1]) != "Завтрак: - | Обед: -" || fmt.Sprint(days[1]["dishes"]) != "[]" {
		t.Fatalf("без рецептов: %v", p)
	}

	// SHOP-33: рецепт без продуктов, заведённый после дня, встаёт в уже заведённые дни (сегодня и дальше).
	oat := s.recipeOfType("Овсянка", "", types["Завтрак"])
	for day := 0; day < 7; day++ {
		if got := s.mealRecipes(day, "Завтрак"); got != "[Овсянка]" {
			t.Errorf("день %d: завтрак %s, ждали Овсянку", day, got)
		}
		if got := s.mealRecipes(day, "Обед"); got != "-" {
			t.Errorf("день %d: обед %s — другой тип блюда не трогаем", day, got)
		}
	}

	// SHOP-34: блюда есть, продуктов нет — no_products с блюдом; SHOP-35: «Добавить» не помечает дни.
	p = s.ok(s.h, "GET", "/menu?days=3", nil, 200)
	np := objs(p["no_products"])
	if p["empty"] != "no_products" || len(np) != 1 || np[0]["name"] != "Овсянка" || uintOf(np[0]["id"]) != oat ||
		fmt.Sprint(p["new_days"]) != "[]" || dayMeals(objs(p["days"])[1]) != "Завтрак: [Овсянка] | Обед: -" {
		t.Fatalf("без продуктов: %v", p)
	}
	if got := s.collect(s.h, 3); got != "[]" {
		t.Errorf("пустое добавление пометило дни: %s", got)
	}
	for _, d := range objs(s.ok(s.h, "GET", "/menu?days=3", nil, 200)["days"]) {
		if d["added"] != nil {
			t.Errorf("день %v помечен добавленным, хотя в список ничего не попало", d["date"])
		}
	}
	s.want("список пуст", "")

	// Второй рецепт завтрака не вытесняет уже стоящую Овсянку; суп с продуктами встаёт в обеды.
	s.recipeOfType("Сырники", "Творог — 200 г", types["Завтрак"])
	if got := s.mealRecipes(1, "Завтрак"); got != "[Овсянка]" {
		t.Errorf("завтрак с рецептом поменялся: %s", got)
	}
	s.recipeOfType("Суп", "Курица — 300 г\nМорковь — 1 шт", types["Обед"])
	if got := s.mealRecipes(2, "Обед"); got != "[Суп]" {
		t.Errorf("обед: %s", got)
	}

	// SHOP-35: часть с продуктами — дни добавляются, Овсянка названа в «Без продуктов».
	p = s.ok(s.h, "GET", "/menu?days=2", nil, 200)
	np = objs(p["no_products"])
	if p["empty"] != "" || fmt.Sprint(p["new_days"]) != fmt.Sprintf("[%s %s]", s.date(0), s.date(1)) ||
		len(np) != 1 || np[0]["name"] != "Овсянка" {
		t.Fatalf("часть с продуктами: %v", p)
	}
	if got := s.collect(s.h, 2); got != fmt.Sprintf("[%s %s]", s.date(0), s.date(1)) {
		t.Errorf("добавлено: %s", got)
	}
	if got := s.list(s.o); !strings.Contains(got, "Курица") || !strings.Contains(got, "Морковь") {
		t.Errorf("в списке: %q", got)
	}
	p = s.ok(s.h, "GET", "/menu?days=2", nil, 200)
	if p["empty"] != "" || fmt.Sprint(p["new_days"]) != "[]" || fmt.Sprint(p["no_products"]) != "[]" {
		t.Errorf("всё добавлено — причины нет: %v", p)
	}
}

// recipeOfType — рецепт с типом блюда через API (как экран рецепта).
func (s *shop) recipeOfType(name, ingr string, dishType uint) uint {
	s.t.Helper()
	w := s.do(req{method: "POST", path: "/admin/api/recipes", token: s.o.Token, org: s.o.Org, body: map[string]any{
		"name": name, "ingredients": ingr, "family_member": "all", "is_active": true, "servings": 1, "dish_type_id": dishType}})
	s.expect("рецепт "+name, w, 201)
	return s.noStorage(uint(s.json(w)["id"].(float64)))
}
