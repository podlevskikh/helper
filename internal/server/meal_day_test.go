package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// MEALDAY-01, MEALDAY-02: порции на день и замена блюда с «Вернуть»; список покупок
// подстраивается сам, купленное не трогает; блюдо планировщика (старое поле recipe_id) тоже меняется.
func TestMealDayServingsAndSwap(t *testing.T) {
	e := newEnv(t, 1100)
	o := e.owner("mealday")
	h := e.member(o, "helper", "mealday")
	mk := func(name, ingr string) uint {
		w := e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org, body: map[string]any{
			"name": name, "ingredients": ingr, "family_member": "all", "is_active": true, "servings": 1}})
		e.expect("рецепт "+name, w, 201)
		return uint(e.json(w)["id"].(float64))
	}
	borsch := mk("Борщ день", "Свёкла — 70 г\nСоль")
	chicken := mk("Курица день", "Курица (бёдра) — 250 г")
	plov := mk("Плов день", "Рис — 80 г")

	// Обед завтра, как его ставит планировщик: блюдо только в recipe_id, meal_recipes пуст.
	day := clock.OrgToday(e.db, o.Org).AddDate(0, 0, 1)
	if day.Weekday() == time.Sunday {
		day = day.AddDate(0, 0, 1) // в воскресенье у помощника выходной — его день пуст (тест падал по субботам)
	}
	s, err := models.EnsureDailySchedule(e.db, o.Org, day, false)
	if err != nil {
		t.Fatal(err)
	}
	lunch := models.ScheduleTask{OrganizationID: o.Org, ScheduleID: s.ID, TaskType: "meal", Title: "Обед - all",
		Time: "13:00", RecipeID: &borsch}
	e.db.Create(&lunch)
	other := models.ScheduleTask{OrganizationID: o.Org, ScheduleID: s.ID, TaskType: "custom", Title: "Мусор"}
	e.db.Create(&other)
	taskPath := fmt.Sprintf("/admin/api/tasks/%d", lunch.ID)

	w := e.do(req{method: "POST", path: "/helper/api/shopping-lists/from-menu", token: h.Token, org: h.Org, body: map[string]any{"days": 3}})
	e.expect("список из меню", w, 201)
	listID := e.json(w)["id"].(float64)
	items := func() map[string]map[string]any {
		out := map[string]map[string]any{}
		w := e.do(req{method: "GET", path: fmt.Sprintf("/helper/api/shopping-lists/%.0f", listID), token: h.Token, org: h.Org})
		list, _ := e.json(w)["items"].([]any)
		for _, x := range list {
			it := x.(map[string]any)
			out[it["item"].(string)] = it
		}
		return out
	}
	if b := items()["Свёкла"]; b == nil || b["need_amount"] != 150.0 {
		t.Fatalf("блюдо из recipe_id не попало в покупки (70 г × 2 → 150 г): %v", b)
	}

	// Порции.
	servings := func(n any, token string, org uint) map[string]any {
		w := e.do(req{method: "PUT", path: taskPath + "/servings", token: token, org: org, body: map[string]any{"servings": n}})
		if w.Code != 200 {
			return map[string]any{"_code": float64(w.Code)}
		}
		return e.json(w)
	}
	if r := servings(3, h.Token, h.Org); r["_code"] != 403.0 {
		t.Errorf("помощник меняет порции: %v", r)
	}
	if r := servings(21, o.Token, o.Org); r["_code"] != 400.0 {
		t.Errorf("21 порция: %v", r)
	}
	e.expect("порции у не-еды", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%d/servings", other.ID), token: o.Token, org: o.Org,
		body: map[string]any{"servings": 3}}), 400)
	r := servings(3, o.Token, o.Org)
	if r["servings"] != 3.0 || r["usual_servings"] != 2.0 {
		t.Fatalf("порции 3: %v", r)
	}
	// Сама подстройка не докупает (05.12.2026, владелица): порций больше — список прежний; меньше — некупленное уходит.
	b := items()["Свёкла"]
	if b["need_amount"] != 150.0 || b["buy_amount"] != 150.0 {
		t.Errorf("свёкла на 3 порции — как при сборке, сама не растёт: %v", b)
	}
	if src := b["sources"].(string); strings.Count(src, `"recipe_id"`) != 1 || !strings.Contains(src, `"servings":2`) {
		t.Errorf("источники после роста порций: %s", src)
	}
	servings(1, o.Token, o.Org)
	if b := items()["Свёкла"]; b["need_amount"] != 70.0 {
		t.Errorf("свёкла на 1 порцию: %v", b)
	}
	servings(0, o.Token, o.Org) // как обычно = 2: обратно не растёт
	if b := items()["Свёкла"]; b["need_amount"] != 70.0 {
		t.Errorf("свёкла «как обычно» — сама не растёт: %v", b)
	}

	// Замена: из recipe_id → курица → плов, затем «Вернуть».
	swap := func(from, to uint) map[string]any {
		w := e.do(req{method: "POST", path: taskPath + "/swap", token: o.Token, org: o.Org,
			body: map[string]any{"from_recipe_id": from, "to_recipe_id": to}})
		e.expect(fmt.Sprintf("замена %d → %d", from, to), w, 200)
		return e.json(w)
	}
	e.expect("помощник меняет блюдо", e.do(req{method: "POST", path: taskPath + "/swap", token: h.Token, org: h.Org,
		body: map[string]any{"from_recipe_id": borsch, "to_recipe_id": chicken}}), 403)
	e.expect("блюда нет в обеде", e.do(req{method: "POST", path: taskPath + "/swap", token: o.Token, org: o.Org,
		body: map[string]any{"from_recipe_id": plov, "to_recipe_id": chicken}}), 400)
	dishes := func(task map[string]any) []uint {
		out := []uint{}
		list, _ := task["recipes"].([]any)
		for _, x := range list {
			out = append(out, uint(x.(map[string]any)["id"].(float64)))
		}
		return out
	}
	swapOf := func(task map[string]any) map[string]any {
		list, _ := task["swaps"].([]any)
		if len(list) != 1 {
			t.Fatalf("замены: %v", task["swaps"])
		}
		return list[0].(map[string]any)
	}
	tk := swap(borsch, chicken)
	if d := dishes(tk); len(d) != 1 || d[0] != chicken {
		t.Errorf("после замены блюда: %v", d)
	}
	if sw := swapOf(tk); sw["original_recipe_id"] != float64(borsch) || sw["original_name"] != "Борщ день" || sw["current_recipe_id"] != float64(chicken) {
		t.Errorf("замена: %v", sw)
	}
	it := items()
	if it["Курица (бёдра)"] != nil || it["Свёкла"] != nil {
		t.Errorf("покупки после замены: свёкла уходит сама, курица — только из «Взять из меню»: %v", it)
	}
	tk = swap(chicken, plov)
	if sw := swapOf(tk); sw["original_recipe_id"] != float64(borsch) || sw["current_recipe_id"] != float64(plov) {
		t.Errorf("повторная замена потеряла исходное блюдо: %v", sw)
	}
	e.expect("вернуть не заменённое", e.do(req{method: "POST", path: taskPath + "/swap/undo", token: o.Token, org: o.Org,
		body: map[string]any{"recipe_id": chicken}}), 404)
	w = e.do(req{method: "POST", path: taskPath + "/swap/undo", token: o.Token, org: o.Org, body: map[string]any{"recipe_id": plov}})
	e.expect("вернуть", w, 200)
	tk = e.json(w)
	if d := dishes(tk); len(d) != 1 || d[0] != borsch || tk["swaps"] != nil {
		t.Errorf("после «Вернуть»: блюда %v, замены %v", d, tk["swaps"])
	}
	it = items()
	if it["Свёкла"] != nil || it["Рис"] != nil {
		t.Errorf("покупки после «Вернуть»: сами не добавляются: %v", it)
	}
	// «Взять из меню» добирает вернувшийся борщ в уже собранный день.
	e.expect("взять из меню", e.do(req{method: "POST", path: "/helper/api/shopping/menu", token: o.Token, org: o.Org,
		body: map[string]any{"days": 7, "op_id": "back"}}), 200)
	if it = items(); it["Свёкла"] == nil || it["Свёкла"]["need_amount"] != 150.0 {
		t.Errorf("после «Взять из меню»: %v", it)
	}

	// День у помощника: обычные порции видны.
	w = e.do(req{method: "GET", path: "/helper/api/schedule/date/" + day.Format("2006-01-02"), token: h.Token, org: h.Org})
	e.expect("день помощника", w, 200)
	found := false
	for _, x := range e.json(w)["tasks"].([]any) {
		tsk := x.(map[string]any)
		if tsk["id"] == float64(lunch.ID) {
			found = tsk["usual_servings"] == 2.0
		}
	}
	if !found {
		t.Errorf("в дне помощника нет usual_servings у обеда")
	}

	// Купленное не пересчитываем: докупить нужно только разницу.
	beet := items()["Свёкла"]
	e.expect("купили", e.do(req{method: "PATCH", path: fmt.Sprintf("/helper/api/shopping-lists/%.0f/items/%.0f", listID, beet["id"]),
		token: h.Token, org: h.Org, body: map[string]any{"purchased": true}}), 200)
	e.expect("закрыть", e.do(req{method: "POST", path: fmt.Sprintf("/helper/api/shopping-lists/%.0f/close", listID), token: h.Token, org: h.Org}), 200)
	servings(5, o.Token, o.Org)
	if b := items()["Свёкла"]; b != nil {
		t.Errorf("после покупки порций больше — сам список не докупает: %v", b)
	}
	servings(1, o.Token, o.Org)
	if b := items()["Свёкла"]; b != nil {
		t.Errorf("порций меньше купленного: %v", b)
	}
}

// MEALDAY-06, регрессия 30.11.2026: правка важности, времени или комментария приёма пищи (recipe_ids нет в теле)
// не трогает блюда и покупки под меню. [] — убрать все блюда.
func TestUpdateMealKeepsDishes(t *testing.T) {
	e := newEnv(t, 1150)
	o := e.owner("mealkeep")
	w := e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org, body: map[string]any{
		"name": "Овсянка правка", "ingredients": "Хлопья — 50 г", "family_member": "all", "is_active": true, "servings": 1}})
	e.expect("рецепт", w, 201)
	oat := uint(e.json(w)["id"].(float64))

	day := clock.OrgToday(e.db, o.Org).AddDate(0, 0, 1)
	s, err := models.EnsureDailySchedule(e.db, o.Org, day, false)
	if err != nil {
		t.Fatal(err)
	}
	meal := models.ScheduleTask{OrganizationID: o.Org, ScheduleID: s.ID, TaskType: "meal", Title: "Завтрак", Time: "08:00", RecipeID: &oat}
	e.db.Create(&meal)
	e.expect("блюдо", e.do(req{method: "POST", path: fmt.Sprintf("/admin/api/tasks/%d/recipes", meal.ID), token: o.Token, org: o.Org,
		body: map[string]any{"recipe_id": oat}}), 200)
	path := fmt.Sprintf("/admin/api/tasks/%d", meal.ID)
	put := func(extra map[string]any) map[string]any {
		body := map[string]any{"title": "Завтрак", "description": "", "time": "08:00", "end_time": "", "priority": "mid"}
		for k, v := range extra {
			body[k] = v
		}
		w := e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org, body: body})
		e.expect("правка", w, 200)
		return e.json(w)
	}
	count := func() (n int64) {
		e.db.Table("meal_recipes").Where("schedule_task_id = ?", meal.ID).Count(&n)
		return n
	}

	tk := put(nil)
	if list, _ := tk["recipes"].([]any); len(list) != 1 || count() != 1 {
		t.Fatalf("правка важности стёрла блюда: %v, в базе %d", tk["recipes"], count())
	}
	if tk["priority"] != "mid" || tk["recipe_id"] != float64(oat) || tk["usual_servings"] == nil {
		t.Errorf("ответ: важность %v, recipe_id %v, порции %v", tk["priority"], tk["recipe_id"], tk["usual_servings"])
	}
	tk = put(map[string]any{"recipe_ids": []uint{}})
	if list, _ := tk["recipes"].([]any); len(list) != 0 || count() != 0 || tk["recipe_id"] != nil {
		t.Errorf("пустой список должен убрать блюда: %v, %v", tk["recipes"], tk["recipe_id"])
	}
	tk = put(map[string]any{"recipe_ids": []uint{oat}})
	if list, _ := tk["recipes"].([]any); len(list) != 1 || tk["recipe_id"] != float64(oat) {
		t.Errorf("список ставит блюда: %v", tk["recipes"])
	}
}
