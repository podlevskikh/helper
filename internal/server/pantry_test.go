package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// «Дома» (задача 13 автоплана; PRD 6.8, F-P1, F-P2, F-P4, F-P6, F-P7; кейсы WP-32, WP-34).
// Дом как у «на два раза»: сегодня понедельник 16 ноября 2026, 09:00 в Никосии.

func (s *twice) pantry(a acct) []map[string]any {
	s.t.Helper()
	m := s.api(a, "GET", "/pantry", nil)
	if m["_code"] != 200 {
		s.t.Fatalf("GET /pantry: %v", m)
	}
	return objs(m["items"])
}

// pantryLine — «продукт количество до ГГГГ-ММ-ДД источник» по порядку.
func (s *twice) pantryLines() string {
	s.t.Helper()
	out := []string{}
	for _, it := range s.pantry(s.o) {
		line := fmt.Sprint(it["product"], " ", orEmpty(it["quantity"]), " до ", orEmpty(it["use_by"]), " ", it["source"])
		if it["use_soon"] == true {
			line += " скоро"
		}
		out = append(out, strings.Join(strings.Fields(line), " "))
	}
	return strings.Join(out, "; ")
}

func (s *twice) pantryItem(product string) map[string]any {
	s.t.Helper()
	for _, it := range s.pantry(s.o) {
		if it["product"] == product {
			return it
		}
	}
	return nil
}

// WP-32: купленное → запись «дома» со сроком по отделу; базовое не записывается; повтор похода не задваивает.
func TestPantryFromShopping(t *testing.T) {
	s := newTwice(t, "pantry-trip")
	for _, it := range [][2]string{{"Шампиньоны", "370 г"}, {"Треска", "300 г"}, {"Куриное филе", "0,5 кг"}, {"Морковь", "1 кг"},
		{"Рис", "500 г"}, {"Укроп", "1 пучок"}, {"Молоко", "1 л"}, {"Творог", "200 г"}, {"Сыр", "300 г"}, {"Яйца", "10 шт"}} {
		id := s.add(s.h, it[0], it[1])
		s.expect("купили "+it[0], s.tick(s.h, id, true), 200)
	}
	if f := s.finish(s.h); f["pantry"] != 8.0 {
		t.Fatalf("закончить: %v", f)
	}
	// Задача 15: рыба 2 дня, мясо и птица 3, молочное — своим сроком (молоко 5, творог 4, сыр 14); яйца — без записи.
	want := "Треска 300 г до 2026-11-18 shopping; Куриное филе 500 г до 2026-11-19 shopping; Шампиньоны 370 г до 2026-11-20 shopping; " +
		"Укроп 1 пучок до 2026-11-20 shopping; Творог 200 г до 2026-11-20 shopping; Молоко 1 л до 2026-11-21 shopping; " +
		"Морковь 1 кг до 2026-11-23 shopping; Сыр 300 г до 2026-11-30 shopping"
	if got := s.pantryLines(); got != want {
		t.Fatalf("дома:\n%s\nждали\n%s", got, want)
	}
	if it := s.pantryItem("Шампиньоны"); it["bought_on"] != "2026-11-16" || it["amount"] != 370.0 || it["unit"] != "г" {
		t.Errorf("шампиньоны: %v", it)
	}
	// Видит и помощник; повторный «Закончить» без отметок записей не добавляет.
	if got := len(s.pantry(s.h)); got != 8 {
		t.Errorf("помощник видит %d записей", got)
	}
	s.finish(s.h)
	if got := len(s.pantry(s.o)); got != 8 {
		t.Errorf("после повтора %d записей", got)
	}
}

// WP-32: отметка готовки списывает продукты рецепта на её количество; остаток < 10 % закрывает запись; снятая
// отметка возвращает списанное.
func TestPantryCookWriteOff(t *testing.T) {
	s := newTwice(t, "pantry-cook")
	zrazy := s.recipe("Зразы с грибами", "Шампиньоны — 100 г\nФарш — 150 г\nЛук — 1 шт")
	id := s.add(s.h, "Шампиньоны", "400 г")
	s.expect("купили", s.tick(s.h, id, true), 200)
	s.finish(s.h)

	mon := s.meal(0, "Ужин", zrazy, 2)
	tue := s.meal(1, "Ужин", zrazy, 2)
	s.complete(mon.ID, true)
	if it := s.pantryItem("Шампиньоны"); it == nil || it["amount"] != 200.0 {
		t.Fatalf("после ужина пн: %v", it)
	}
	s.complete(mon.ID, true) // повторная отметка не списывает второй раз
	if it := s.pantryItem("Шампиньоны"); it["amount"] != 200.0 {
		t.Fatalf("повтор отметки: %v", it)
	}
	s.complete(tue.ID, true)
	if it := s.pantryItem("Шампиньоны"); it != nil {
		t.Fatalf("всё ушло — записи нет: %v", it)
	}
	s.complete(tue.ID, false)
	if it := s.pantryItem("Шампиньоны"); it == nil || it["amount"] != 200.0 {
		t.Fatalf("сняли отметку вт: %v", it)
	}
	s.complete(mon.ID, false)
	if it := s.pantryItem("Шампиньоны"); it["amount"] != 400.0 {
		t.Fatalf("сняли отметку пн: %v", it)
	}

	// Две отметки одновременно (двойное нажатие, повтор запроса) списывают один раз.
	lunch := s.meal(0, "Обед", zrazy, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%d/complete", lunch.ID), token: s.h.Token, org: s.h.Org})
		}()
	}
	wg.Wait()
	if it := s.pantryItem("Шампиньоны"); it == nil || it["amount"] != 200.0 {
		t.Fatalf("две отметки сразу: %v", it)
	}

	// «Яйца 10» без единицы — штуки, как в рецептах: «2 шт» на порцию списывают 4, а не закрывают запись.
	omelet := s.recipe("Омлет", "Яйца — 2 шт")
	if m := s.api(s.o, "POST", "/pantry", map[string]any{"product": "Яйца", "quantity": "10"}); m["_code"] != 201 || m["quantity"] != "10 шт" {
		t.Fatalf("яйца: %v", m)
	}
	s.complete(s.meal(0, "Завтрак", omelet, 2).ID, true)
	if it := s.pantryItem("Яйца"); it == nil || it["amount"] != 6.0 {
		t.Fatalf("яйца после омлета: %v", it)
	}
}

// F-P6, F-P7: руками — с количеством и сроком по продукту; «Использовать на этой неделе» без записи о покупке;
// правка, закрытие; рецепты, которые тратят «дома», — в ответе.
func TestPantryManual(t *testing.T) {
	s := newTwice(t, "pantry-manual")
	zrazy := s.recipe("Зразы с грибами", "Шампиньоны — 100 г\nФарш — 150 г")
	s.recipe("Вок", "Курица — 150 г")
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"product": ""}, "400 bad_product"},
		{map[string]any{"product": strings.Repeat("ш", 121)}, "400 bad_product"},
		{map[string]any{"product": "Шампиньоны", "use_by": "16.11.2026"}, "400 bad_date"},
		{map[string]any{"product": "Шампиньоны", "quantity": strings.Repeat("1", 41)}, "400 bad_quantity"},
		{map[string]any{"product": "Шампиньоны", "quantity": "много-много"}, "400 bad_quantity"},
	} {
		if got := stockCode(s.api(s.o, "POST", "/pantry", c.body)); got != c.want {
			t.Errorf("%v: %s, ждали %s", c.body, got, c.want)
		}
	}
	m := s.api(s.h, "POST", "/pantry", map[string]any{"product": "Шампиньоны", "quantity": "500 г"})
	if m["_code"] != 201 || m["use_by"] != "2026-11-20" || m["source"] != "manual" || m["quantity"] != "500 г" {
		t.Fatalf("руками: %v", m)
	}
	soon := s.api(s.o, "POST", "/pantry", map[string]any{"product": "Фарш", "use_soon": true, "use_by": ""})
	if soon["_code"] != 201 || soon["use_by"] != nil || soon["amount"] != nil || soon["use_soon"] != true {
		t.Fatalf("использовать на этой неделе: %v", soon)
	}
	if got := objs(s.must("GET", "/pantry", nil)["recipes"]); len(got) != 1 || got[0]["recipe_id"] != float64(zrazy) ||
		fmt.Sprint(got[0]["products"]) != "[Шампиньоны Фарш]" || got[0]["use_by"] != "2026-11-20" {
		t.Fatalf("рецепты с продуктами дома: %v", got)
	}
	id := uint(m["id"].(float64))
	if r := s.api(s.o, "PUT", fmt.Sprintf("/pantry/%d", id), map[string]any{"quantity": "300 г", "use_by": "2026-11-18", "use_soon": true}); r["_code"] != 200 ||
		r["quantity"] != "300 г" || r["use_by"] != "2026-11-18" || r["use_soon"] != true {
		t.Fatalf("правка: %v", r)
	}
	if r := s.api(s.h, "PUT", fmt.Sprintf("/pantry/%d", id), map[string]any{"closed": true}); r["_code"] != 200 {
		t.Fatalf("закрыть: %v", r)
	}
	if got := s.pantryLines(); got != "Фарш до manual скоро" {
		t.Fatalf("после закрытия: %s", got)
	}
	// Чужой дом записи не видит и не правит.
	other := s.env.owner("pantry-other")
	if r := s.api(other, "PUT", fmt.Sprintf("/pantry/%d", id), map[string]any{"closed": false}); r["_code"] != 404 {
		t.Fatalf("чужой дом: %v", r)
	}
}

// WP-34: «Заменить» блюдо с уже купленными продуктами — что куплено, до какого числа и еды до срока, куда его
// можно переставить (вместо блюда того же типа).
func TestPantrySwapWarning(t *testing.T) {
	s := newTwice(t, "pantry-swap")
	zrazy := s.recipe("Зразы с грибами", "Шампиньоны — 100 г\nФарш — 150 г")
	wok := s.recipe("Вок", "Курица — 150 г")
	plov := s.recipe("Плов", "Рис — 80 г")
	soup := s.recipe("Суп", "Морковь — 50 г")
	s.api(s.o, "POST", "/pantry", map[string]any{"product": "Шампиньоны", "quantity": "370 г", "use_by": "2026-11-18"})

	mon := s.meal(0, "Ужин", zrazy, 2)
	tue := s.meal(1, "Ужин", wok, 2)
	wed := s.meal(2, "Ужин", plov, 2)
	thu := s.meal(3, "Ужин", soup, 2) // после срока
	s.meal(1, "Обед", zrazy, 2)       // уже стоят зразы — туда не предлагаем

	m := s.must("GET", fmt.Sprintf("/tasks/%d/pantry?recipe_id=%d", mon.ID, zrazy), nil)
	items := objs(m["items"])
	if len(items) != 1 || items[0]["product"] != "Шампиньоны" || items[0]["quantity"] != "370 г" || items[0]["use_by"] != "2026-11-18" {
		t.Fatalf("купленное: %v", m)
	}
	days := []string{}
	for _, d := range objs(m["days"]) {
		days = append(days, fmt.Sprint(d["date"], " ", d["meal"], " вместо ", d["replace_recipe"]))
		if d["task_id"] == float64(thu.ID) {
			t.Errorf("четверг после срока: %v", d)
		}
	}
	if got := strings.Join(days, "; "); got != "2026-11-17 Ужин вместо Вок; 2026-11-18 Ужин вместо Плов" {
		t.Fatalf("дни: %s", got)
	}
	_ = tue
	_ = wed
	// У блюда без купленного — пусто; помощник подсказку не получает (замена — manage_schedule).
	if m := s.must("GET", fmt.Sprintf("/tasks/%d/pantry?recipe_id=%d", tue.ID, wok), nil); len(objs(m["items"])) != 0 || len(objs(m["days"])) != 0 {
		t.Fatalf("вок: %v", m)
	}
	if r := s.api(s.h, "GET", fmt.Sprintf("/tasks/%d/pantry?recipe_id=%d", mon.ID, zrazy), nil); r["_code"] != 403 {
		t.Fatalf("помощник: %v", r)
	}
	if r := s.api(s.o, "GET", fmt.Sprintf("/tasks/%d/pantry", mon.ID), nil); r["_code"] != 400 {
		t.Fatalf("без recipe_id: %v", r)
	}
}

// MCP (раздел 9 PRD, WP-31 для «Дома»): get_pantry, add_pantry_item, update_pantry_item с правом «Покупки» или
// «Кухня»; find_recipes с фильтром uses; в список покупок ничего не пишется; чужой дом — not_found.
func TestMCPPantry(t *testing.T) {
	s := newTwice(t, "pantry-mcp")
	t.Setenv("MCP_RIGHTS", "tasks,kitchen,shopping,team")
	e := s.env
	zrazy := s.recipe("Зразы с грибами", "Шампиньоны — 100 г\nФарш — 150 г")
	s.recipe("Грибной суп", "Шампиньоны — 80 г\nУкроп — 5 г")
	s.recipe("Вок", "Курица — 150 г")
	_, shop, _ := e.consent(s.o, s.o.Org, "", []string{"shopping"})

	m, c := e.toolJSON(shop, "add_pantry_item", map[string]any{"product": "Шампиньоны", "quantity": "370 г"})
	if c != "" || m["use_by"] != "2026-11-20" || m["quantity"] != "370 г" || m["source"] != "manual" {
		t.Fatalf("add_pantry_item: %v %s", m, c)
	}
	id := m["id"].(float64)
	if _, c := e.toolJSON(shop, "add_pantry_item", map[string]any{"product": " "}); c != "bad_input" {
		t.Fatalf("пустой продукт: %s", c)
	}
	if m, c := e.toolJSON(shop, "update_pantry_item", map[string]any{"id": id, "quantity": "200 г", "use_soon": true}); c != "" || m["quantity"] != "200 г" || m["use_soon"] != true {
		t.Fatalf("update_pantry_item: %v %s", m, c)
	}
	m, c = e.toolJSON(shop, "get_pantry", nil)
	if c != "" || len(objs(m["items"])) != 1 || len(objs(m["recipes"])) != 2 || m["today"] != "2026-11-16" {
		t.Fatalf("get_pantry: %v %s", m, c)
	}
	if s.list(s.o) != "" {
		t.Fatalf("список покупок изменился: %s", s.list(s.o))
	}
	// Чужой дом: запись не найти.
	other := e.owner("pantry-mcp-other")
	_, foreign, _ := e.consent(other, other.Org, "", []string{"shopping"})
	if _, c := e.toolJSON(foreign, "update_pantry_item", map[string]any{"id": id, "closed": true}); c != "not_found" {
		t.Fatalf("чужой дом: %s", c)
	}
	// find_recipes uses — с правом «Кухня»: рецепты хотя бы с одним из продуктов и какие именно.
	_, kitchen, _ := e.consent(s.o, s.o.Org, "", []string{"kitchen"})
	txt, isErr := e.tool(kitchen, "find_recipes", map[string]any{"uses": "шампиньоны, укроп"})
	var found []map[string]any
	if isErr || json.Unmarshal([]byte(txt), &found) != nil || len(found) != 2 {
		t.Fatalf("find_recipes uses: %s", txt)
	}
	got := []string{}
	for _, r := range found {
		got = append(got, fmt.Sprint(r["name"], " ", r["uses"]))
	}
	if strings.Join(got, "; ") != "Грибной суп [шампиньоны укроп]; Зразы с грибами [шампиньоны]" {
		t.Fatalf("find_recipes uses: %v", got)
	}
	if txt, _ := e.tool(kitchen, "find_recipes", map[string]any{"uses": "шампиньоны", "offset": 1}); !strings.Contains(txt, fmt.Sprint(`"id": `, zrazy)) || strings.Contains(txt, "Грибной") {
		t.Fatalf("find_recipes uses offset: %s", txt)
	}
	if m, c := e.toolJSON(kitchen, "update_pantry_item", map[string]any{"id": id, "closed": true}); c != "" || m == nil {
		t.Fatalf("закрыть с правом «Кухня»: %s", c)
	}
}
