package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// Задача 07 автоплана: день заготовки (routines.kind = prep). Кейсы WP-10, WP-11, PREP-*.

// prepRoutine — день заготовки помощницы в эти дни недели в 12:30 на 90 минут.
func (s *twice) prepRoutine(days ...int) float64 {
	s.t.Helper()
	return s.routine(s.o, map[string]any{"kind": "prep", "title": "Заготовка", "repeat_kind": "weekdays", "weekdays": days,
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"12:30"}, "duration_min": 90,
		"assigned_to_user_id": s.h.UserID})
}

// prepTask — задача дня заготовки в этот день.
func (s *twice) prepTask(date string) map[string]any {
	s.t.Helper()
	for _, x := range s.dayTasks(s.o, date) {
		if x["task_type"] == "prep" {
			return x
		}
	}
	return nil
}

func (s *twice) prepID(date string) uint {
	s.t.Helper()
	tk := s.prepTask(date)
	if tk == nil {
		s.t.Fatalf("нет дня заготовки %s", date)
	}
	return uint(tk["id"].(float64))
}

// addCook — готовка в дне заготовки.
func (s *twice) addCook(a acct, prep uint, body map[string]any) map[string]any {
	s.t.Helper()
	return s.api(a, "POST", fmt.Sprintf("/tasks/%d/prep/cooks", prep), body)
}

// prepView — день заготовки глазами a.
func (s *twice) prepView(a acct, prep uint) map[string]any {
	s.t.Helper()
	m := s.api(a, "GET", fmt.Sprintf("/tasks/%d/prep", prep), nil)
	if m["_code"] != 200 {
		s.t.Fatalf("день заготовки: %v", m)
	}
	return m
}

// cookLine — готовка: «рецепт всего состояние: части», часть — «pack место порции[ до соли][ до ДАТЫ]» или «ЕДА ДАТА порции».
func cookLine(c map[string]any) string {
	parts := []string{}
	for _, p := range objs(c["parts"]) {
		var s string
		if p["kind"] == "pack" {
			s = fmt.Sprint("pack ", p["place"], " ", p["servings"])
		} else {
			s = fmt.Sprint(p["eat_meal"], " ", p["eat_date"], " ", p["servings"])
		}
		if p["before_salt"] == true {
			s += " до соли"
		}
		if p["state"] != "planned" {
			s += " " + fmt.Sprint(p["state"])
		}
		parts = append(parts, s)
	}
	return fmt.Sprint(c["recipe_name"], " ", c["total"], " ", c["state"], ": ", strings.Join(parts, "; "))
}

func (s *twice) cooksOf(a acct, prep uint) string {
	s.t.Helper()
	out := []string{}
	for _, c := range objs(s.prepView(a, prep)["cooks"]) {
		out = append(out, cookLine(c))
	}
	return strings.Join(out, " | ")
}

func (s *twice) cookID(prep uint, name string) uint {
	s.t.Helper()
	for _, c := range objs(s.prepView(s.o, prep)["cooks"]) {
		if c["recipe_name"] == name {
			return uint(c["id"].(float64))
		}
	}
	s.t.Fatalf("нет готовки %s", name)
	return 0
}

// kidRoutineMeal — детская еда (для малыша) в этот день: регулярная задача на один день недели.
func (s *twice) kidRoutineMeal(date, title, at string, weekday int, recipe uint) uint {
	s.t.Helper()
	typ := s.dishType(s.o, "Детское "+title)
	s.db.Model(&models.Recipe{}).Where("id = ?", recipe).Update("dish_type_id", uint(typ))
	s.routine(s.o, map[string]any{"kind": "food", "title": title, "repeat_kind": "weekdays", "weekdays": []int{weekday},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{at}, "assigned_to_user_id": s.h.UserID, "for_kid": true,
		"dishes": []map[string]any{{"dish_type_id": typ, "servings": 0.5}}})
	for _, x := range s.dayTasks(s.o, date) {
		if x["title"] == title {
			return uint(x["id"].(float64))
		}
	}
	s.t.Fatalf("нет детской еды %s", title)
	return 0
}

// PREP-01: вид рутины «День заготовки»: без блюд и порций, с длительностью; задача дня вида prep.
func TestPrepRoutine(t *testing.T) {
	s := newTwice(t, "prep-routine")
	typ := s.dishType(s.o, "Суп")
	body := map[string]any{"kind": "prep", "title": "Заготовка", "repeat_kind": "weekdays", "weekdays": []int{1},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"12:30"}, "duration_min": 90,
		"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": typ, "servings": 2}}}
	if r := s.api(s.o, "POST", "/routines", body); r["code"] != "bad_dishes" {
		t.Errorf("блюда у дня заготовки: %v", r)
	}
	delete(body, "dishes")
	body["duration_min"] = 5
	if r := s.api(s.o, "POST", "/routines", body); r["code"] != "bad_duration" {
		t.Errorf("5 минут: %v", r)
	}
	body["duration_min"] = 0 // по умолчанию — час
	body["times"] = []string{"12:30", "15:00"}
	if r := s.api(s.o, "POST", "/routines", body); r["code"] != "bad_times" {
		t.Errorf("два времени: %v", r)
	}
	body["times"] = []string{"12:30"}
	r := s.api(s.o, "POST", "/routines", body)
	if r["_code"] != 201 || r["kind"] != "prep" || r["duration_min"] != 60.0 || len(objs(r["dishes"])) != 0 {
		t.Errorf("день заготовки: %v", r)
	}
	tk := s.prepTask("2026-11-16")
	if tk == nil || tk["title"] != "Заготовка" || tk["duration"] != 60.0 || tk["time"] != "12:30" || tk["servings"] != 0.0 {
		t.Fatalf("задача дня: %v", tk)
	}
	if tk["prep"] == nil || objs(tk["prep"].(map[string]any)["cooks"]) == nil {
		t.Errorf("в задаче дня нет готовок: %v", tk["prep"])
	}
	if tk["task_category_id"] == nil {
		t.Error("у дня заготовки нет категории (иконки еды)")
	}
	// Помощница видит свой день заготовки.
	if findTask(s.dayTasks(s.h, "2026-11-16"), "Заготовка") == nil {
		t.Error("помощница не видит день заготовки")
	}
}

// WP-10: готовки дня заготовки — пакеты в запас и части в конкретные еды; покупки считаются по готовкам ровно один раз;
// отметка → пакеты в запас с датами. PREP-02…05.
func TestPrepDay(t *testing.T) {
	s := newTwice(t, "prep-day")
	soup := s.recipe("Суп с чечевицей", "Чечевица — 100 г")
	ragout := s.recipe("Рагу", "Говядина — 200 г")
	_ = s.recipe("Солянка", "Колбаса — 100 г") // солёное: с 16.12.2026 малышу можно любое блюдо
	chicken := s.recipe("Курица", "Курица — 150 г")
	puree := s.recipe("Пюре", "Картофель — 100 г")
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{soup, ragout}).Updates(map[string]any{"kid_ok": true, "freezer_months": 2, "active_min": 25})
	s.prepRoutine(1, 4)
	prep := s.prepID("2026-11-16")
	lunch := s.mealAt(0, "Обед", "13:00", chicken, 2) // раньше конца сессии (14:00)
	tue := s.mealAt(1, "Ужин", "18:30", chicken, 2)   // взрослый ужин вторника
	kid := s.kidRoutineMeal("2026-11-16", "Ужин малыша", "17:30", 1, puree)

	// Ошибки: еда раньше конца сессии, не день заготовки, тот же рецепт дважды. Солёное малышу — не ошибка с 16.12.2026:
	// малышу подходит любое блюдо, часть откладывают до соли (решение владелицы).
	for name, c := range map[string]struct {
		body map[string]any
		code string
	}{
		"обед раньше конца":   {map[string]any{"recipe_id": soup, "eat_task_ids": []uint{lunch.ID}}, "bad_day"},
		"ничего не разложили": {map[string]any{"recipe_id": soup}, "bad_parts"},
		"холодильник надолго": {map[string]any{"recipe_id": soup, "packs": 1, "pack_servings": 2, "place": "shelf"}, "bad_place"},
		// Ревью безопасности: огромное число пакетов не переполняет сумму с едами.
		"пакетов без меры": {map[string]any{"recipe_id": soup, "packs": int64(9223372036854775807), "pack_servings": 1, "eat_task_ids": []uint{tue.ID}}, "bad_parts"},
	} {
		if r := s.addCook(s.o, prep, c.body); r["code"] != c.code {
			t.Errorf("%s: %v", name, r)
		}
	}
	if r := s.addCook(s.o, tue.ID, map[string]any{"recipe_id": soup, "packs": 1, "pack_servings": 0.5}); r["_code"] != 404 {
		t.Errorf("еда вместо дня заготовки: %v", r)
	}
	// Помощница готовки не составляет (меню — manage_schedule).
	if r := s.addCook(s.h, prep, map[string]any{"recipe_id": soup, "packs": 4, "pack_servings": 0.5}); r["_code"] != 403 {
		t.Errorf("помощница составляет: %v", r)
	}

	// Суп: 4 пакета по ½ в морозилку, до соли. Рагу: ужин вторника (2) и малышу сегодня ½ до соли.
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": soup, "packs": 4, "pack_servings": 0.5, "place": "freezer", "before_salt": true}); r["_code"] != 200 {
		t.Fatalf("суп: %v", r)
	}
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": ragout, "eat_task_ids": []uint{tue.ID, kid}}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": soup, "packs": 1, "pack_servings": 0.5}); r["code"] != "duplicate" {
		t.Errorf("суп дважды: %v", r)
	}
	want := "Суп с чечевицей 2 planned: pack freezer 0.5 до соли; pack freezer 0.5 до соли; pack freezer 0.5 до соли; pack freezer 0.5 до соли" +
		" | Рагу 2.5 planned: Ужин малыша 2026-11-16 0.5 до соли; Ужин 2026-11-17 2"
	if got := s.cooksOf(s.o, prep); got != want {
		t.Errorf("готовки:\n got %s\nwant %s", got, want)
	}
	v := s.prepView(s.h, prep)
	if v["duration_min"] != 90.0 || v["minutes"] != 50.0 || v["over"] != false {
		t.Errorf("минуты: %v", v)
	}
	// Еды с частями видят готовое: ужин вторника и детский ужин — рагу из дня заготовки.
	s.wantDishes("ужин вт", tue.ID, "Рагу")
	s.wantDishes("малышу", kid, "Рагу")
	if b := objs(s.task(tue.ID)["batches"]); len(b) != 1 || b[0]["role"] != "eat" || b[0]["place"] != "fridge" || b[0]["cook_meal"] != "Заготовка" || b[0]["total"] != 2.5 {
		t.Errorf("часть во вторнике: %v", b)
	}
	// Задача дня заготовки — не еда: в меню (MCP get_menu) и «начать готовить» её нет, порций по умолчанию нет.
	if tk := s.prepTask("2026-11-16"); tk["servings"] != 0.0 || tk["dishes"] != nil || tk["batches"] != nil {
		t.Errorf("день заготовки как еда: %v", tk)
	}

	// Покупки: суп 2 порции и рагу 2½ — один раз, в день заготовки; курица вторника и пюре малыша не нужны.
	s.collect(s.o, 3)
	if got := sortedList(s.list(s.o)); got != sortedList("Чечевица 200 г; Говядина 500 г; Курица 300 г") {
		t.Errorf("покупки: %s", got)
	}
	menu := s.ok(s.o, "GET", "/menu?days=2", nil, 200)
	seen := ""
	for _, d := range objs(menu["days"]) {
		for _, m := range objs(d["meals"]) {
			seen += fmt.Sprint(d["date"], " ", m["meal"], " ", m["dishes"], "; ")
		}
	}
	if !strings.Contains(seen, "2026-11-16 Заготовка [Суп с чечевицей Рагу]") {
		t.Errorf("покупки по дню заготовки: %s", seen)
	}

	// Отметка готовки (помощница): пакеты в запас с датами, части — приготовлены.
	soupID := s.cookID(prep, "Суп с чечевицей")
	// Другая помощница этого дома чужой день заготовки не видит и не отмечает.
	other := s.member(s.o, "helper", "prep-day-2")
	if r := s.api(other, "GET", fmt.Sprintf("/tasks/%d/prep", prep), nil); r["_code"] != 404 {
		t.Errorf("чужой день заготовки виден: %v", r["_code"])
	}
	if r := s.api(other, "POST", fmt.Sprintf("/prep-cooks/%d/done", soupID), map[string]any{}); r["_code"] != 404 {
		t.Errorf("чужую готовку отметили: %v", r["_code"])
	}
	if r := s.api(s.h, "POST", fmt.Sprintf("/prep-cooks/%d/done", soupID), map[string]any{}); r["_code"] != 200 {
		t.Fatalf("отметка: %v", r)
	}
	packs := 0
	for _, p := range objs(s.must("GET", "/stock", nil)["packs"]) {
		if p["label"] == "Суп с чечевицей" {
			packs++
			if p["best_before"] != "2027-01-16" || p["made"] != "2026-11-16" || p["place"] != "freezer" || p["before_salt"] != true || p["servings"] != 0.5 {
				t.Errorf("пакет: %v", p)
			}
		}
	}
	if packs != 4 {
		t.Errorf("пакетов в запасе: %d", packs)
	}
	// Снять отметку можно, пока пакеты лежат.
	if r := s.api(s.h, "DELETE", fmt.Sprintf("/prep-cooks/%d/done", soupID), nil); r["_code"] != 200 {
		t.Fatalf("снять отметку: %v", r)
	}
	if got := len(objs(s.must("GET", "/stock", nil)["packs"])); got != 0 {
		t.Errorf("после снятия в запасе: %d", got)
	}
	s.api(s.h, "POST", fmt.Sprintf("/prep-cooks/%d/done", soupID), map[string]any{})
	var pack models.Batch
	s.db.Where("cook_id = ? AND state = ?", soupID, models.BatchInStock).First(&pack)
	s.must("POST", fmt.Sprintf("/stock/%d/close", pack.ID), map[string]any{"state": "eaten"})
	if r := s.api(s.h, "DELETE", fmt.Sprintf("/prep-cooks/%d/done", soupID), nil); r["code"] != "pack_used" {
		t.Errorf("снять отметку после «Съели»: %v", r)
	}
	// Покупки после отметки не меняются: приготовленное уже куплено.
	if got := sortedList(s.list(s.o)); got != sortedList("Чечевица 200 г; Говядина 500 г; Курица 300 г") {
		t.Errorf("покупки после отметки: %s", got)
	}

	// Отметили день заготовки сделанным — остальные готовки приготовлены целиком.
	s.complete(prep, true)
	if got := s.cooksOf(s.o, prep); !strings.HasPrefix(strings.Split(got, " | ")[1], "Рагу 2.5 cooked: Ужин малыша 2026-11-16 0.5 до соли cooked; Ужин 2026-11-17 2 cooked") {
		t.Errorf("после отметки дня: %s", got)
	}
}

// H3 (ответ специалиста 10.12.2026): из дня заготовки малышу — и на завтра из холодильника, и дальше из морозилки,
// пока включены детские пакеты (kid_stock_enabled); выключены — только холодильник до завтра.
func TestPrepKidNextDays(t *testing.T) {
	s := newTwice(t, "prep-kid-days")
	soup := s.recipe("Суп с чечевицей", "Чечевица — 100 г")
	ragout := s.recipe("Рагу", "Говядина — 200 г")
	puree := s.recipe("Пюре", "Картофель — 100 г")
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{soup, ragout}).
		Updates(map[string]any{"kid_ok": true, "freezer_ok": true, "freezer_months": 2, "active_min": 25})
	s.prepRoutine(1)
	prep := s.prepID("2026-11-16")
	tue := s.kidRoutineMeal("2026-11-17", "Ужин малыша вт", "17:30", 2, puree)
	thu := s.kidRoutineMeal("2026-11-19", "Ужин малыша чт", "17:30", 4, puree)
	kidStock := func(on bool) {
		s.db.Model(&models.Organization{}).Where("id = ?", s.o.Org).Update("kid_stock_enabled", on)
	}

	kidStock(false)
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": soup, "eat_task_ids": []uint{thu}}); r["code"] != "bad_day" {
		t.Errorf("малышу из морозилки без детских пакетов: %v", r)
	}
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": soup, "eat_task_ids": []uint{tue}}); r["_code"] != 200 {
		t.Fatalf("малышу на завтра: %v", r)
	}
	kidStock(true)
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": ragout, "eat_task_ids": []uint{thu}}); r["_code"] != 200 {
		t.Fatalf("малышу из морозилки: %v", r)
	}
	want := "Суп с чечевицей 0.5 planned: Ужин малыша вт 2026-11-17 0.5 до соли | Рагу 0.5 planned: Ужин малыша чт 2026-11-19 0.5 до соли"
	if got := s.cooksOf(s.o, prep); got != want {
		t.Errorf("готовки:\n got %s\nwant %s", got, want)
	}
	for id, place := range map[uint]string{tue: "fridge", thu: "freezer"} {
		if b := objs(s.task(id)["batches"]); len(b) != 1 || b[0]["place"] != place || b[0]["before_salt"] != true {
			t.Errorf("часть малышу %d: %v, ждали %s", id, b, place)
		}
	}
}

// WP-11: «Вышло меньше» — еды теряют источник с конца, детские — последними; что осталось сверх еды, — в пакеты
// по порядку (пакеты без еды уменьшаются первыми).
func TestPrepLess(t *testing.T) {
	s := newTwice(t, "prep-less")
	stew := s.recipe("Рагу", "Говядина — 200 г")
	meat := s.recipe("Тефтели", "Фарш — 150 г")
	porridge := s.recipe("Каша", "Крупа — 50 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	puree := s.recipe("Пюре", "Картофель — 100 г")
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{stew, meat, porridge}).Update("kid_ok", true)
	s.prepRoutine(1)
	prep := s.prepID("2026-11-16")
	kid := s.kidRoutineMeal("2026-11-16", "Ужин малыша", "17:30", 1, puree)
	kidSnack := s.kidRoutineMeal("2026-11-16", "Полдник малыша", "17:00", 1, puree)
	snack := s.mealAt(0, "Перекус", "16:00", chicken, 2) // взрослая еда раньше детской
	tue := s.mealAt(1, "Ужин", "18:30", chicken, 2)
	wed := s.mealAt(2, "Ужин", "18:30", chicken, 2)
	thu := s.mealAt(3, "Обед", "13:00", chicken, 2)
	add := func(body map[string]any) {
		t.Helper()
		if r := s.addCook(s.o, prep, body); r["_code"] != 200 {
			t.Fatalf("готовка %v: %v", body["recipe_id"], r)
		}
	}
	// Рагу: 2 пакета по ½, среда, малыш, вторник: 1 + 1 + 4 + 1 + 4 = 11 половинок (5½ порций).
	add(map[string]any{"recipe_id": stew, "packs": 2, "pack_servings": 0.5, "eat_task_ids": []uint{wed.ID, kid, tue.ID}})
	// Тефтели: пакет на 1 порцию и обед четверга — 3 порции.
	add(map[string]any{"recipe_id": meat, "packs": 1, "pack_servings": 1, "eat_task_ids": []uint{thu.ID}})
	// Каша: взрослый перекус в 16:00 и детский полдник в 17:00 — 2½ порции.
	add(map[string]any{"recipe_id": porridge, "eat_task_ids": []uint{snack.ID, kidSnack}})
	stewID, meatID, porID := s.cookID(prep, "Рагу"), s.cookID(prep, "Тефтели"), s.cookID(prep, "Каша")
	less := func(id uint, yield float64) map[string]any {
		return s.api(s.h, "POST", fmt.Sprintf("/prep-cooks/%d/done", id), map[string]any{"yield": yield})
	}
	if r := less(stewID, 0); r["code"] != "bad_yield" {
		t.Errorf("ничего не вышло: %v", r)
	}
	if r := less(stewID, 6); r["_code"] != 200 { // больше, чем задумали, — просто приготовили
		t.Errorf("вышло больше: %v", r)
	}
	if got := cookByName(s, prep, "Рагу")["state"]; got != "cooked" {
		t.Errorf("вышло больше: %v", got)
	}
	s.api(s.h, "DELETE", fmt.Sprintf("/prep-cooks/%d/done", stewID), nil)
	// Вышло 4½ из 5½: пакеты без еды — первыми, еды целы.
	if r := less(stewID, 4.5); r["_code"] != 200 {
		t.Fatalf("вышло меньше: %v", r)
	}
	want := "Рагу 5.5 partial: pack freezer 0.5 cancelled; pack freezer 0.5 cancelled; Ужин малыша 2026-11-16 0.5 до соли cooked; " +
		"Ужин 2026-11-17 2 cooked; Ужин 2026-11-18 2 cooked"
	if got := cookLine(cookByName(s, prep, "Рагу")); got != want {
		t.Errorf("рагу:\n got %s\nwant %s", got, want)
	}
	var c models.Cook
	s.db.First(&c, stewID)
	if c.State != models.CookPartial || c.Yield == nil || *c.Yield != 9 {
		t.Errorf("готовка в базе: %+v", c)
	}
	// Еды целы — отметку можно снять (§14.17), и всё как было.
	if r := s.api(s.h, "DELETE", fmt.Sprintf("/prep-cooks/%d/done", stewID), nil); r["_code"] != 200 {
		t.Errorf("снять «вышло меньше»: %v", r)
	}
	want = "Рагу 5.5 planned: pack freezer 0.5; pack freezer 0.5; Ужин малыша 2026-11-16 0.5 до соли; Ужин 2026-11-17 2; Ужин 2026-11-18 2"
	if got := cookLine(cookByName(s, prep, "Рагу")); got != want {
		t.Errorf("рагу после снятия:\n got %s\nwant %s", got, want)
	}
	// Тефтели: вышла ½ из 3 — четверг теряет источник, остаток — в пакет.
	if r := less(meatID, 0.5); r["_code"] != 200 {
		t.Fatalf("тефтели: %v", r)
	}
	if got := cookLine(cookByName(s, prep, "Тефтели")); got != "Тефтели 3 partial: pack freezer 0.5 in_stock; Обед 2026-11-19 2 cancelled" {
		t.Errorf("тефтели: %s", got)
	}
	s.wantDishes("четверг снова свой", thu.ID, "Курица")
	if r := s.api(s.h, "DELETE", fmt.Sprintf("/prep-cooks/%d/done", meatID), nil); r["code"] != "partial" {
		t.Errorf("снять, когда обед потерял часть: %v", r)
	}
	// Каша: вышла ½ — взрослый перекус теряет источник, хотя он раньше; детский полдник — последним.
	if r := less(porID, 0.5); r["_code"] != 200 {
		t.Fatalf("каша: %v", r)
	}
	if got := cookLine(cookByName(s, prep, "Каша")); got != "Каша 2.5 partial: Перекус 2026-11-16 2 cancelled; Полдник малыша 2026-11-16 0.5 до соли cooked" {
		t.Errorf("каша: %s", got)
	}
	s.wantDishes("перекус снова свой", snack.ID, "Курица")
	s.wantDishes("полдник малыша из заготовки", kidSnack, "Каша")

	// ANL-27: prep_cook_added — числа пакетов и еды, prep_cook_done — full | less; ошибка (bad_yield) событий не пишет;
	// в метках ни названий, ни номеров.
	props := func(name string, keys ...string) []string {
		var evs []models.AppEvent
		s.db.Where("name = ? AND organization_id = ?", name, s.o.Org).Order("id").Find(&evs)
		out := []string{}
		for _, ev := range evs {
			low := strings.ToLower(ev.Props)
			for _, bad := range []string{"рагу", "каша", "тефтели", "recipe", "task"} {
				if strings.Contains(low, bad) {
					t.Errorf("%s: в метках лишнее: %s", name, ev.Props)
				}
			}
			var m map[string]any
			_ = json.Unmarshal([]byte(ev.Props), &m)
			vals := []string{}
			for _, k := range keys {
				vals = append(vals, fmt.Sprint(m[k]))
			}
			out = append(out, strings.Join(vals, "/"))
		}
		return out
	}
	if got := strings.Join(props("prep_cook_added", "packs", "meals"), " "); got != "2/3 1/1 0/2" {
		t.Errorf("prep_cook_added: %s", got)
	}
	if got := strings.Join(props("prep_cook_done", "how"), " "); got != "full less less less" {
		t.Errorf("prep_cook_done: %s", got)
	}
}

func cookByName(s *twice, prep uint, name string) map[string]any {
	s.t.Helper()
	for _, c := range objs(s.prepView(s.o, prep)["cooks"]) {
		if c["recipe_name"] == name {
			return c
		}
	}
	s.t.Fatalf("нет готовки %s", name)
	return nil
}

// PREP-06: выходной помощницы в день заготовки — владелице «Перенести на завтра» (готовки переезжают, части раньше
// новой сессии отменяются) или оставить; «Не делать» отменяет готовки.
func TestPrepDayOff(t *testing.T) {
	s := newTwice(t, "prep-dayoff")
	withNow(t, "2026-11-19T07:00:00Z") // четверг
	stew := s.recipe("Рагу", "Говядина — 200 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	rid := s.prepRoutine(7) // воскресенье — выходной помощницы
	sun := s.prepID("2026-11-22")
	sunDinner := s.mealAt(3, "Ужин", "18:30", chicken, 2)
	tue := s.mealAt(5, "Ужин", "18:30", chicken, 2)
	if r := s.addCook(s.o, sun, map[string]any{"recipe_id": stew, "packs": 2, "pack_servings": 0.5, "eat_task_ids": []uint{sunDinner.ID, tue.ID}}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	// В списке выходного день заготовки можно перенести на завтра.
	var item map[string]any
	for _, it := range objs(s.must("GET", "/routines/day-off?date=2026-11-22", nil)["items"]) {
		if it["routine_id"] == rid {
			item = it
		}
	}
	if item == nil || item["kind"] != "prep" || item["can_move"] != true || item["move_date"] != "2026-11-23" {
		t.Fatalf("выходной: %v", item)
	}
	s.must("PUT", fmt.Sprintf("/routines/%.0f/day-decision", rid), map[string]any{"date": "2026-11-22", "action": "move"})
	if s.prepTask("2026-11-22") != nil {
		t.Error("в воскресенье остался день заготовки")
	}
	mon := s.prepID("2026-11-23")
	if got := s.cooksOf(s.o, mon); got != "Рагу 3 planned: pack freezer 0.5; pack freezer 0.5; Ужин 2026-11-24 2" {
		t.Errorf("после переноса: %s", got)
	}
	s.wantDishes("ужин воскресенья снова свой", sunDinner.ID, "Курица")
	s.wantDishes("вторник из заготовки", tue.ID, "Рагу")
	// Передумали — день заготовки в воскресенье, готовка с ним.
	s.must("PUT", fmt.Sprintf("/routines/%.0f/day-decision", rid), map[string]any{"date": "2026-11-22", "action": "me"})
	sun = s.prepID("2026-11-22")
	if got := s.cooksOf(s.o, sun); got != "Рагу 3 planned: pack freezer 0.5; pack freezer 0.5; Ужин 2026-11-24 2" {
		t.Errorf("вернули: %s", got)
	}
	if s.prepTask("2026-11-23") != nil {
		t.Error("в понедельнике остался день заготовки")
	}
	// «Не делать» — готовки отменены, вторник снова свой.
	s.must("PUT", fmt.Sprintf("/routines/%.0f/day-decision", rid), map[string]any{"date": "2026-11-22", "action": "skip"})
	s.wantDishes("вторник после «не делать»", tue.ID, "Курица")
	var n int64
	s.db.Model(&models.Cook{}).Where("task_id = ? AND state <> ?", sun, models.CookCancelled).Count(&n)
	if n != 0 {
		t.Errorf("готовок осталось: %d", n)
	}
}

// PREP-07: «Активно, мин» правит и помощница; остальные поля «Впрок и малыш» — только ведущий дом (решение 5).
func TestPrepActiveMinByHelper(t *testing.T) {
	s := newTwice(t, "prep-active")
	id := s.recipe("Суп", "Вода — 1 л")
	var rec models.Recipe
	s.db.First(&rec, id)
	body := map[string]any{"name": rec.Name, "ingredients": rec.Ingredients, "instructions": rec.Instructions, "servings": 1,
		"active_min": 35, "make_ahead": true, "kid_ok": true}
	if r := s.api(s.h, "PUT", fmt.Sprintf("/recipes/%d", id), body); r["_code"] != 200 {
		t.Fatalf("помощница правит: %v", r)
	}
	s.db.First(&rec, id)
	if rec.ActiveMin == nil || *rec.ActiveMin != 35 || rec.MakeAhead || rec.KidOK {
		t.Errorf("после правки помощницей: active=%v make_ahead=%v kid_ok=%v", rec.ActiveMin, rec.MakeAhead, rec.KidOK)
	}
	// Старое приложение поля не шлёт — минуты не затираются.
	delete(body, "active_min")
	s.api(s.h, "PUT", fmt.Sprintf("/recipes/%d", id), body)
	s.db.First(&rec, id)
	if rec.ActiveMin == nil || *rec.ActiveMin != 35 {
		t.Errorf("старое приложение стёрло минуты: %v", rec.ActiveMin)
	}
	body["active_min"] = 9999
	if r := s.api(s.h, "PUT", fmt.Sprintf("/recipes/%d", id), body); r["_code"] != 400 {
		t.Errorf("слишком много минут: %v", r)
	}
}

// PREP-08: «Не делать» в рабочий день: владелице предлагают «Перенести на завтра» (ближайший рабочий день помощницы)
// или оставить. Перенесли — готовки с днём; передумали — снова у помощницы. «Не делать» всё-таки — готовки отменены.
func TestPrepMoveOnWorkday(t *testing.T) {
	s := newTwice(t, "prep-move")
	stew := s.recipe("Рагу", "Говядина — 200 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	rid := s.prepRoutine(1) // понедельник — помощница работает
	mon := s.prepID("2026-11-16")
	wed := s.mealAt(2, "Ужин", "18:30", chicken, 2)
	if r := s.addCook(s.o, mon, map[string]any{"recipe_id": stew, "packs": 1, "pack_servings": 1, "eat_task_ids": []uint{wed.ID}}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	if v := s.prepView(s.o, mon); v["move_date"] != "2026-11-17" {
		t.Errorf("куда перенести: %v", v["move_date"])
	}
	if v := s.prepView(s.h, mon); v["move_date"] != nil {
		t.Errorf("помощнице переносить нечего: %v", v["move_date"])
	}
	decide := func(action string) map[string]any {
		return s.api(s.o, "PUT", fmt.Sprintf("/routines/%.0f/day-decision", rid), map[string]any{"date": "2026-11-16", "action": action})
	}
	if r := decide("user"); r["code"] != "assignee_works" {
		t.Errorf("рабочий день — только перенос: %v", r)
	}
	if r := decide("move"); r["_code"] != 200 || r["target_date"] == nil {
		t.Fatalf("перенести: %v", r)
	}
	if s.prepTask("2026-11-16") != nil {
		t.Error("в понедельнике остался день заготовки")
	}
	tue := s.prepTask("2026-11-17")
	if tue == nil || tue["assigned_to_user_id"] != float64(s.h.UserID) {
		t.Fatalf("вторник: %v", tue)
	}
	tueID := uint(tue["id"].(float64))
	if got := s.cooksOf(s.o, tueID); got != "Рагу 3 planned: pack freezer 1; Ужин 2026-11-18 2" {
		t.Errorf("после переноса: %s", got)
	}
	// Передумали — снова в понедельник и снова у помощницы, не у владелицы.
	if r := decide("me"); r["_code"] != 200 {
		t.Fatalf("вернуть: %v", r)
	}
	back := s.prepTask("2026-11-16")
	if back == nil || back["assigned_to_user_id"] != float64(s.h.UserID) {
		t.Fatalf("понедельник после «вернуть»: %v", back)
	}
	mon = uint(back["id"].(float64))
	if got := s.cooksOf(s.o, mon); got != "Рагу 3 planned: pack freezer 1; Ужин 2026-11-18 2" {
		t.Errorf("вернули: %s", got)
	}
	// «Не делать» всё-таки — готовки отменены, среда снова своя.
	if r := s.api(s.o, "DELETE", fmt.Sprintf("/custom-tasks/%d", mon), nil); r["_code"] != 200 {
		t.Fatalf("не делать: %v", r)
	}
	s.wantDishes("среда после «не делать»", wed.ID, "Курица")
	var n int64
	s.db.Model(&models.Cook{}).Where("task_id IN ? AND state <> ?", []uint{mon, tueID}, models.CookCancelled).Count(&n)
	if n != 0 {
		t.Errorf("готовок осталось: %d", n)
	}
}

// PREP-09, MCP: create_routine kind prep с duration_min, правка длительности, list_routines; get_menu — без заготовки.
func TestMCPPrepRoutine(t *testing.T) {
	x := newMCPHome(t, "mcpPrep", "tasks", "kitchen")
	all := []int{1, 2, 3, 4, 5, 6, 7}
	x.fail("bad_duration", "create_routine", map[string]any{"request_id": "p0", "kind": "prep", "title": "Заготовка", "weekdays": all,
		"person_id": x.h.UserID, "time_mode": "exact", "times": []string{"12:00"}, "duration_min": 500})
	p := x.ok("create_routine", map[string]any{"request_id": "p1", "kind": "prep", "title": "Заготовка", "weekdays": all,
		"person_id": x.h.UserID, "time_mode": "exact", "times": []string{"12:00"}, "duration_min": 120})
	if p["kind"] != "prep" || p["duration_min"] != 120.0 || p["dishes"] != nil {
		t.Fatalf("день заготовки: %v", p)
	}
	// Правка названия — длительность та же.
	_, upd := x.confirm("update_routine", map[string]any{"id": p["id"], "version": p["version"], "title": "Заготовка впрок"})
	if upd["duration_min"] != 120.0 {
		t.Errorf("правка стёрла длительность: %v", upd)
	}
	_, upd = x.confirm("update_routine", map[string]any{"id": p["id"], "version": upd["version"], "duration_min": 45})
	if upd["duration_min"] != 45.0 {
		t.Errorf("правка длительности: %v", upd)
	}
	for _, m := range x.ok("get_menu", map[string]any{"from": x.day(1), "days": 1})["meals"].([]any) {
		t.Errorf("заготовка в меню: %v", m)
	}
}
