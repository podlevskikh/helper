package server

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
)

// Кастрюля в покупках и вопрос «Кастрюля на 8 л теперь есть?» (docs/заготовки/разработка-24-12: P11-AC6, AC7, P12,
// PB-15, KIT-13, PB-29).

const pot8 = "Кастрюля на 8 л"

func potBody(item, id string) map[string]any {
	return map[string]any{"choice": "buy_pot", "item": item, "quantity": "1 шт.", "client_id": id}
}

func (s *twice) buyPot(a acct, cook uint, item, id string) map[string]any {
	s.t.Helper()
	return s.api(a, "PUT", fmt.Sprintf("/prep-cooks/%d/fit", cook), potBody(item, id))
}

// pots — пункты посуды в списке: «размер название количество», купленное — с «✓».
func (s *twice) pots() string {
	s.t.Helper()
	out := []string{}
	for _, it := range objs(s.ok(s.o, "GET", "", nil, 200)["items"]) {
		eq, _ := it["equipment"].(map[string]any)
		if eq == nil {
			continue
		}
		line := fmt.Sprint(eq["code"], eq["size"], " ", it["item"], " ", it["quantity"])
		if it["purchased"] == true {
			line += " ✓"
		}
		out = append(out, line)
	}
	return strings.Join(out, "; ")
}

func (s *twice) asks(a acct) string {
	s.t.Helper()
	v, ok := s.ok(a, "GET", "", nil, 200)["equipment_ask"]
	if _, list := v.([]any); !ok || !list {
		s.t.Errorf("equipment_ask — не список: %v", v)
	}
	out := []string{}
	for _, x := range objs(v) {
		out = append(out, fmt.Sprint(x["code"], x["size"]))
	}
	return strings.Join(out, " ")
}

func (s *twice) answer(a acct, id float64, add any, op string) map[string]any {
	s.t.Helper()
	w := s.call(a, "POST", fmt.Sprintf("/items/%.0f/equipment", id), map[string]any{"op_id": op, "add": add})
	m := s.json(w)
	if m == nil {
		m = map[string]any{}
	}
	m["_code"] = w.Code
	return m
}

func (s *twice) eq(name, got, want string) {
	s.t.Helper()
	if got != want {
		s.t.Errorf("%s: %q, ждали %q", name, got, want)
	}
}

// inShopping — отметка «уже в покупках» у варианта «Купить» (нет варианта — «—»).
func (s *twice) inShopping(prep uint) string {
	s.t.Helper()
	f, _ := cookByName(s, prep, "Соус")["fit"].(map[string]any)
	for _, o := range objs(f["options"]) {
		if o["code"] == "buy_pot" {
			return fmt.Sprint(o["size"], " ", o["in_shopping"] == true)
		}
	}
	return "—"
}

func (s *twice) potID() float64 {
	s.t.Helper()
	for _, it := range objs(s.ok(s.o, "GET", "", nil, 200)["items"]) {
		if it["equipment"] != nil {
			return it["id"].(float64)
		}
	}
	s.t.Fatal("посуды в списке нет")
	return 0
}

func TestBuyPot(t *testing.T) {
	s, prep, cook := sauceDay(t, "buypot", 6)
	s.takeMenu(7)
	food := s.shopLines()
	other := s.owner("buypot2")

	for name, body := range map[string]map[string]any{"без номера": potBody(pot8, ""), "номер с пробелом": potBody(pot8, "a b")} {
		s.wantCode(name, s.api(s.o, "PUT", fmt.Sprintf("/prep-cooks/%d/fit", cook), body), 400, "bad_op_id")
	}
	s.wantCode("без названия", s.buyPot(s.o, cook, "  ", uniq()), 400, "bad_item")
	s.wantCode("название от прежнего расчёта", s.buyPot(s.o, cook, "Кастрюля на 10 л", uniq()), 409, "fit_changed")
	for _, a := range []acct{s.h, s.m} {
		s.wantCode("без права", s.buyPot(a, cook, pot8, uniq()), 403, "")
	}
	s.wantCode("чужой дом", s.buyPot(other, cook, pot8, uniq()), 404, "")
	s.eq("после отказов", s.pots(), "")
	s.eq("вариант", s.inShopping(prep), "8 false")

	id := uniq()
	r := s.buyPot(s.o, cook, pot8, id)
	s.wantCode("купить", r, 200, "")
	if len(objs(r["cooks"])) != 1 {
		t.Errorf("ответ — не день: %v", r)
	}
	s.eq("пункт", s.pots(), "pot8 Кастрюля на 8 л 1 шт.")
	if it := s.item(pot8); it["category"] != "household" || it["from_menu"] != false || it["by_user_id"] != float64(s.o.UserID) {
		t.Errorf("пункт: %v", it)
	}
	s.wantFit("предупреждение осталось, выбора нет", prep, twelve+three)
	s.eq("уже в покупках", s.inShopping(prep), "8 true")
	f := s.must("GET", fmt.Sprintf("/recipes/%v/fit?servings=12&pack_servings=2", cookByName(s, prep, "Соус")["recipe_id"]), nil)
	if !strings.Contains(asJSON(f), `"in_shopping":true`) {
		t.Errorf("расчёт до сохранения: %v", f)
	}

	// Повтор, второе нажатие, другой админ — один пункт, «1 шт.».
	admin := s.member(s.o, "admin", "buypot")
	s.wantCode("повтор", s.buyPot(s.o, cook, pot8, id), 200, "")
	s.wantCode("ещё раз", s.buyPot(s.o, cook, pot8, uniq()), 200, "")
	s.wantCode("админ, другой язык", s.buyPot(admin, cook, "8 l pot", uniq()), 200, "")
	s.eq("один пункт", s.pots(), "pot8 Кастрюля на 8 л 1 шт.")
	if l := s.shopLines(); !strings.Contains(l, food) {
		t.Errorf("еда изменилась: было %s, стало %s", food, l)
	}
	taken := uniq()
	s.ok(s.o, "POST", "/items", map[string]any{"client_id": taken, "item": "Молоко", "quantity": "1 л"}, 201)
	s.wantCode("номер другого запроса", s.buyPot(s.o, cook, pot8, taken), 409, "op_reused")

	// Помощник убрал пункт: повтор прежнего запроса его не вернёт, новое нажатие заведёт.
	s.expect("убрать", s.call(s.h, "DELETE", fmt.Sprintf("/items/%.0f", s.potID()), nil), 204)
	s.eq("убрали", s.inShopping(prep), "8 false")
	s.wantCode("повтор после удаления", s.buyPot(s.o, cook, pot8, id), 200, "")
	s.eq("не вернулся", s.pots(), "")
	last := uniq()
	s.wantCode("снова купить", s.buyPot(s.o, cook, pot8, last), 200, "")
	s.eq("снова в списке", s.pots(), "pot8 Кастрюля на 8 л 1 шт.")

	// Другое количество — другой размер: своя строка.
	s.wantCode("14 порций", s.change(s.o, cook, map[string]any{"packs": 7}), 200, "")
	s.eq("нужна 10", s.inShopping(prep), "10 false")
	s.wantCode("8 уже мала", s.buyPot(s.o, cook, pot8, uniq()), 409, "fit_changed")
	s.wantCode("купить 10", s.buyPot(s.o, cook, "Кастрюля на 10 л", uniq()), 200, "")
	s.eq("две разные", s.pots(), "pot10 Кастрюля на 10 л 1 шт.; pot8 Кастрюля на 8 л 1 шт.")

	// Уже входит — варианта нет, но повтор выполненного запроса не ошибка.
	s.wantCode("8 порций", s.change(s.o, cook, map[string]any{"packs": 4}), 200, "")
	s.wantCode("не нужна", s.buyPot(s.o, cook, pot8, uniq()), 409, "fit_changed")
	s.wantCode("повтор, когда уже не нужна", s.buyPot(s.o, cook, pot8, last), 200, "")
	s.must("POST", fmt.Sprintf("/prep-cooks/%d/done", cook), map[string]any{})
	s.wantCode("приготовленное", s.buyPot(s.o, cook, pot8, uniq()), 409, "answered")
}

// Вписанный руками пункт с тем же названием: сам по себе — обычная покупка; «Купить» делает его посудой, а не вторым.
func TestBuyPotTyped(t *testing.T) {
	s, prep, cook := sauceDay(t, "buypottyped", 6)
	id := s.add(s.h, pot8, "")
	s.eq("вписали руками", s.pots()+s.inShopping(prep), "8 false")
	s.expect("отметить", s.tick(s.o, id, true), 200)
	s.eq("карточки нет", s.asks(s.o), "")
	if r := s.answer(s.o, id, true, uniq()); r["_code"] != 404 {
		t.Errorf("ответ об обычной покупке: %v", r)
	}
	s.expect("снять", s.tick(s.o, id, false), 200)
	s.wantCode("купить", s.buyPot(s.o, cook, pot8, uniq()), 200, "")
	n := 0
	for _, it := range objs(s.ok(s.o, "GET", "", nil, 200)["items"]) {
		if it["item"] == pot8 {
			n++
		}
	}
	if n != 1 || s.potID() != id {
		t.Errorf("пунктов %d, посуда — %v, ждали %v", n, s.potID(), id)
	}
	// Вписать ещё раз при живом пункте: «уже в списке», как у любой покупки.
	s.expect("вписать снова", s.call(s.h, "POST", "/items", map[string]any{"client_id": uniq(), "item": pot8, "quantity": "1 шт."}), 409)
}

func TestKitchenPotBought(t *testing.T) {
	s, prep, cook := sauceDay(t, "potbought", 6)
	admin, other := s.member(s.o, "admin", "potbought"), s.owner("potbought2")
	s.wantCode("в двух нельзя, оставить", s.choose(s.o, cook, "keep"), 200, "")
	s.wantCode("купить", s.buyPot(s.o, cook, pot8, uniq()), 200, "")
	id := s.potID()
	s.eq("не куплена", s.asks(s.o), "")
	s.wantCode("ответ до покупки", s.answer(s.o, id, true, uniq()), 409, "not_bought")

	// Отметил помощник: ни он, ни менеджер карточку не видят и ответить не могут.
	s.expect("отметил помощник", s.tick(s.h, id, true), 200)
	s.eq("помощнику", s.asks(s.h), "")
	s.eq("менеджеру", s.asks(s.m), "")
	s.eq("владельцу", s.asks(s.o), "pot8")
	s.eq("админу", s.asks(admin), "pot8")
	for _, a := range []acct{s.h, s.m} {
		s.wantCode("без права", s.answer(a, id, true, uniq()), 403, "")
	}
	s.wantCode("чужой дом", s.answer(other, id, true, uniq()), 404, "")
	s.wantCode("чужой дом, мусор", s.answer(other, id, "да", ""), 404, "")
	s.wantCode("нет такого", s.answer(s.o, 999999, true, uniq()), 404, "")
	s.wantCode("без номера", s.answer(s.o, id, true, ""), 400, "bad_op_id")
	s.wantCode("без ответа", s.answer(s.o, id, nil, uniq()), 400, "bad_input")
	s.kitchenIs("после отказов", s.o, map[string]any{"pots": 1, "max_pot_l": 5})
	// Куплена и ждёт ответа — «Купить» второй не заведёт.
	s.eq("ждёт ответа", s.inShopping(prep), "8 true")
	s.wantCode("купить ещё", s.buyPot(s.o, cook, pot8, uniq()), 200, "")
	s.eq("одна", s.pots(), "pot8 Кастрюля на 8 л 1 шт. ✓")

	// Сняли, удалили, купили снова, переименовали: карточка с исходными литрами.
	s.expect("снять", s.tick(s.h, id, false), 200)
	s.eq("сняли отметку", s.asks(s.o), "")
	s.ok(s.o, "PATCH", fmt.Sprintf("/items/%.0f", id), map[string]any{"item": "Молоко", "quantity": "2 л"}, 200)
	if it := s.item("Молоко"); it["category"] != "household" {
		t.Errorf("отдел после переименования: %v", it)
	}
	s.expect("отметить", s.tick(s.h, id, true), 200)
	s.finish(s.h)
	s.eq("в списке пусто", s.pots(), "")
	s.eq("после похода", s.asks(admin), "pot8")
	if l := s.pantryLines(); strings.Contains(l, "Молоко") {
		t.Errorf("посуда попала в «Дома»: %s", l)
	}

	op := uniq()
	for range 2 {
		s.wantCode("добавить", s.answer(admin, id, true, op), 200, "")
	}
	s.wantCode("тот же номер, другой ответ", s.answer(admin, id, false, op), 409, "op_reused")
	s.wantCode("второй человек", s.answer(s.o, id, true, uniq()), 200, "")
	s.wantCode("второй человек, нет", s.answer(s.o, id, false, uniq()), 200, "")
	s.kitchenIs("одна кастрюля", s.o, map[string]any{"filled": true, "pots": 2, "max_pot_l": 8, "trays": 1, "oven": true})
	s.eq("карточки нет", s.asks(s.o), "")
	s.wantFit("предупреждение ушло", prep, "12 = 6×2, 70 мин, ok 13")
}

// «Не нужно», 14 дней и повторная покупка.
func TestKitchenPotNotNeeded(t *testing.T) {
	s, prep, cook := sauceDay(t, "potno", 6)
	s.buyPot(s.o, cook, pot8, uniq())
	id := s.potID()
	s.expect("отметить", s.tick(s.o, id, true), 200)
	s.wantCode("не нужно", s.answer(s.o, id, false, uniq()), 200, "")
	s.eq("карточки нет", s.asks(s.o), "")
	s.kitchenIs("прежняя", s.o, map[string]any{"pots": 1, "max_pot_l": 5})
	s.wantFit("предупреждение", prep, twelve+three)
	s.expect("снять", s.tick(s.o, id, false), 200)
	s.expect("снова", s.tick(s.o, id, true), 200)
	s.eq("второй раз не спрашиваем", s.asks(s.o), "")

	// Отметку сняли, и человек сам нажал «Купить» снова — тогда спросим.
	s.expect("снять", s.tick(s.o, id, false), 200)
	s.wantCode("купить снова", s.buyPot(s.o, cook, pot8, uniq()), 200, "")
	s.eq("тот же пункт", s.pots(), "pot8 Кастрюля на 8 л 1 шт.")
	s.expect("отметить", s.tick(s.o, id, true), 200)
	s.eq("спросили", s.asks(s.o), "pot8")
	s.finish(s.o)
	for days, want := range map[int]string{13: "pot8", 15: ""} {
		s.db.Model(&models.ShoppingListItem{}).Where("id = ?", id).UpdateColumn("purchased_at", clock.Now().AddDate(0, 0, -days))
		s.eq(fmt.Sprint(days, " дней"), s.asks(s.o), want)
	}
	s.eq("поход закрыт — можно купить", s.inShopping(prep), "8 false")
}

// Было 10 л; кастрюль 0; лист не сохраняли.
func TestKitchenPotNumbers(t *testing.T) {
	s, prep, cook := sauceDay(t, "potnum", 6)
	bought := func(size int) {
		t.Helper()
		s.wantCode("купить", s.buyPot(s.o, cook, fmt.Sprintf("Кастрюля на %d л", size), uniq()), 200, "")
		id := s.potID()
		s.expect("отметить", s.tick(s.o, id, true), 200)
		s.wantCode("добавить", s.answer(s.o, id, true, uniq()), 200, "")
		s.finish(s.o)
	}
	s.buyPot(s.o, cook, pot8, uniq())
	id := s.potID()
	s.expect("отметить", s.tick(s.o, id, true), 200)
	s.putKitchen(map[string]any{"max_pot_l": 10}) // пока ждали ответа, поправили лист
	s.wantCode("добавить", s.answer(s.o, id, true, uniq()), 200, "")
	s.finish(s.o)
	s.kitchenIs("было 10", s.o, map[string]any{"pots": 2, "max_pot_l": 10})

	s.putKitchen(map[string]any{"pots": 0})
	s.eq("кастрюль нет", s.inShopping(prep), "8 false")
	bought(8)
	s.kitchenIs("было 0", s.o, map[string]any{"pots": 1, "max_pot_l": 8})

	s.db.Where("organization_id = ?", s.o.Org).Delete(&models.KitchenEquipment{})
	bought(8)
	s.kitchenIs("лист не сохраняли", s.o, map[string]any{"filled": false, "pots": 2, "max_pot_l": 8, "trays": nil, "oven": nil})
	f := cookByName(s, prep, "Соус")["fit"].(map[string]any)
	if f["code"] != "ok" || f["assumed"] != true || f["size"] != 8.0 || f["count"] != 2.0 {
		t.Errorf("расчёт на купленную: %v", f)
	}
}

// PB-29: двое жмут разом — один пункт, одна кастрюля, без взаимной блокировки.
func TestBuyPotConcurrent(t *testing.T) {
	s, _, cook := sauceDay(t, "potrace", 6)
	admin := s.member(s.o, "admin", "potrace")
	all := func(name string, n int, f func(i int, a acct) (int, string)) {
		t.Helper()
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if code, body := f(i, []acct{s.o, admin}[i%2]); code != 200 {
					t.Errorf("%s: %d %s", name, code, body)
				}
			}()
		}
		wg.Wait()
	}
	do := func(a acct, method, path string, body any) (int, string) {
		w := s.do(req{method: method, path: path, token: a.Token, org: a.Org, body: body})
		return w.Code, w.Body.String()
	}
	fit := fmt.Sprintf("/admin/api/prep-cooks/%d/fit", cook)
	same := uniq()
	all("купить", 12, func(i int, a acct) (int, string) {
		id := same
		if i%3 == 0 {
			id = fmt.Sprint(same, "-", i)
		}
		return do(a, "PUT", fit, potBody(pot8, id))
	})
	s.eq("один пункт", s.pots(), "pot8 Кастрюля на 8 л 1 шт.")
	id := s.potID()
	s.expect("отметить", s.tick(s.o, id, true), 200)
	all("ответ и всё остальное", 20, func(i int, a acct) (int, string) {
		switch i % 5 {
		case 0:
			return do(a, "PUT", fmt.Sprintf("/admin/api/prep-cooks/%d", cook), map[string]any{"packs": 6, "place": []string{"fridge", "freezer"}[i/5%2]})
		case 1:
			return do(a, "PUT", "/admin/api"+kitchenPath, map[string]any{"equipment": map[string]any{"burners": i % 8}})
		case 2:
			return do(a, "GET", shopAPI, nil)
		}
		return do(a, "POST", fmt.Sprintf("%s/items/%.0f/equipment", shopAPI, id), map[string]any{"op_id": fmt.Sprint(same, "-a", i), "add": true})
	})
	s.kitchenIs("одна кастрюля", s.o, map[string]any{"pots": 2, "max_pot_l": 8})
}

// Кастрюль не было, купили: рецепты, которым она нужна, снова в подборе, и пустые места дозаполняются — как после листа.
func TestKitchenPotOpensRecipes(t *testing.T) {
	s := newTwice(t, "potopens")
	lunch := s.dishType(s.o, "Обед")
	soup := s.env.recipe(s.o, "Суп", lunch)
	s.db.Model(&models.Recipe{}).Where("id = ?", soup).Update("needs", kitchen.Needs{{kitchen.Pot}})
	s.putKitchen(map[string]any{"pots": 0, "max_pot_l": 5})
	s.routine(s.o, map[string]any{"kind": "food", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": s.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": lunch, "servings": 2}}})
	if findTask(s.dayTasks(s.o, "2026-11-17"), "Обед") == nil {
		t.Fatal("нет обеда")
	}
	empty := func() (n int64) {
		s.db.Raw(`SELECT count(*) FROM task_dishes td JOIN schedule_tasks st ON st.id = td.task_id
			JOIN daily_schedules ds ON ds.id = st.schedule_id
			WHERE st.organization_id = ? AND td.recipe_id IS NULL AND ds.date >= '2026-11-17'`, s.o.Org).Scan(&n)
		return n
	}
	if empty() == 0 {
		t.Fatal("суп стоит, хотя кастрюли нет")
	}
	for i, add := range []bool{false, true} {
		id := s.add(s.o, fmt.Sprint("Кастрюля ", i), "")
		s.db.Model(&models.ShoppingListItem{}).Where("id = ?", id).Update("equipment", "pot:8")
		s.expect("отметить", s.tick(s.o, id, true), 200)
		s.wantCode("ответ", s.answer(s.o, id, add, uniq()), 200, "")
		if n := empty(); (n == 0) != add {
			t.Errorf("ответ %v: пустых мест %d", add, n)
		}
	}
}
