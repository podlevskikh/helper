package server

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/shopping"
)

// Покупки: один живой список (docs/work/shopping/PRD.md во фронте).

type shop struct {
	*env
	o, h, m acct // админ, помощник, менеджер
}

const shopAPI = "/helper/api/shopping"

func newShop(t *testing.T, tag string) *shop {
	e := newEnv(t, 1000)
	o := e.owner("shop" + tag)
	return &shop{e, o, e.member(o, "helper", tag), e.member(o, "manager", tag)}
}

func (s *shop) call(a acct, method, path string, body any) *httptest.ResponseRecorder {
	s.t.Helper()
	return s.do(req{method: method, path: shopAPI + path, token: a.Token, org: a.Org, body: body})
}

func (s *shop) ok(a acct, method, path string, body any, code int) map[string]any {
	s.t.Helper()
	w := s.call(a, method, path, body)
	s.expect(method+" "+path, w, code)
	return s.json(w)
}

func (s *shop) add(a acct, item, qty string) float64 {
	s.t.Helper()
	m := s.ok(a, "POST", "/items", map[string]any{"client_id": uniq(), "item": item, "quantity": qty}, 201)
	id, _ := m["id"].(float64)
	return id
}

func (s *shop) tick(a acct, id float64, done bool, extra ...any) *httptest.ResponseRecorder {
	s.t.Helper()
	b := map[string]any{"op_id": uniq(), "done": done, "at": time.Now().UTC().Format(time.RFC3339Nano)}
	for i := 0; i+1 < len(extra); i += 2 {
		b[extra[i].(string)] = extra[i+1]
	}
	return s.call(a, "POST", fmt.Sprintf("/items/%.0f/tick", id), b)
}

func (s *shop) finish(a acct) map[string]any {
	s.t.Helper()
	return s.ok(a, "POST", "/finish", map[string]any{"op_id": uniq()}, 200)
}

func objs(v any) []map[string]any {
	out := []map[string]any{}
	l, _ := v.([]any)
	for _, x := range l {
		m, _ := x.(map[string]any)
		out = append(out, m)
	}
	return out
}

// list — «название количество» активных пунктов по порядку; купленное — с «✓».
func (s *shop) list(a acct) string {
	s.t.Helper()
	out := []string{}
	for _, it := range objs(s.ok(a, "GET", "", nil, 200)["items"]) {
		line := strings.TrimSpace(fmt.Sprint(it["item"], " ", it["quantity"]))
		if it["purchased"] == true {
			line += " ✓"
		}
		out = append(out, line)
	}
	return strings.Join(out, "; ")
}

func (s *shop) want(name, want string) {
	s.t.Helper()
	if got := s.list(s.o); got != want {
		s.t.Errorf("%s: %q, ждали %q", name, got, want)
	}
}

func (s *shop) item(name string) map[string]any {
	s.t.Helper()
	for _, it := range objs(s.ok(s.o, "GET", "", nil, 200)["items"]) {
		if it["item"] == name {
			return it
		}
	}
	return nil
}

func (s *shop) changes(a acct) string {
	s.t.Helper()
	out := []string{}
	for _, c := range objs(s.ok(a, "GET", "", nil, 200)["changes"]) {
		it := c["item"].(map[string]any)
		out = append(out, strings.TrimSpace(fmt.Sprint(c["kind"], " ", it["item"], " ", c["prev_quantity"], ">", it["quantity"])))
	}
	return strings.Join(out, "; ")
}

// SHOP-22: добавить, повтор client_id, повтор названия, правка, удаление, порядок, роли.
func TestShoppingItems(t *testing.T) {
	s := newShop(t, "items")
	v := s.ok(s.o, "GET", "", nil, 200)
	if len(objs(v["items"])) != 0 || v["trip"] != nil || v["me"] != float64(s.o.UserID) || v["changes"] == nil || v["pantry"] == nil {
		t.Fatalf("пустой список: %v", v)
	}
	// Роли: видят и правят все.
	id := uniq()
	body := map[string]any{"client_id": id, "item": "Молоко", "quantity": "1 л"}
	m := s.ok(s.h, "POST", "/items", body, 201)
	if m["quantity"] != "1 л" || objs(m["parts"])[0]["unit"] != "л" || m["by_user_id"] != float64(s.h.UserID) || m["by_name"] == "" {
		t.Errorf("пункт: %v", m)
	}
	if again := s.ok(s.h, "POST", "/items", body, 200); again["id"] != m["id"] {
		t.Errorf("повтор client_id: %v", again)
	}
	s.want("повтор client_id не создаёт второй", "Молоко 1 л")
	w := s.call(s.m, "POST", "/items", map[string]any{"client_id": uniq(), "item": " молоко (любое)", "quantity": "2 l"})
	s.expect("такой уже есть", w, 409)
	if it, _ := s.json(w)["item"].(map[string]any); it["id"] != m["id"] {
		t.Errorf("409 без пункта: %s", w.Body.String())
	}
	mergeID := uniq()
	for i := 0; i < 2; i++ {
		s.ok(s.m, "POST", "/items", map[string]any{"client_id": mergeID, "item": "молоко", "quantity": "2 l", "merge": true}, 200)
	}
	s.want("сложение один раз", "Молоко 3 л")
	s.add(s.o, "Зелёный лук", "")
	s.expect("ё = е", s.call(s.o, "POST", "/items", map[string]any{"client_id": uniq(), "item": "ЗЕЛЕНЫЙ ЛУК"}), 409)
	s.expect("пустое название", s.call(s.o, "POST", "/items", map[string]any{"client_id": uniq(), "item": "  "}), 400)
	s.expect("без client_id", s.call(s.o, "POST", "/items", map[string]any{"item": "Хлеб"}), 400)
	s.want("новое сверху", "Зелёный лук; Молоко 3 л")

	p := fmt.Sprintf("/items/%.0f", m["id"])
	if e := s.ok(s.h, "PATCH", p, map[string]any{"quantity": "0,5 л"}, 200); e["quantity"] != "0,5 л" || e["item"] != "Молоко" {
		t.Errorf("правка количества: %v", e)
	}
	if e := s.ok(s.h, "PATCH", p, map[string]any{"item": "Кефир"}, 200); e["quantity"] != "0,5 л" || e["item"] != "Кефир" {
		t.Errorf("правка названия: %v", e)
	}
	s.expect("пустая правка", s.call(s.h, "PATCH", p, map[string]any{"item": " "}), 400)
	s.ok(s.m, "DELETE", p, nil, 204)
	s.ok(s.m, "DELETE", p, nil, 204)
	s.expect("правка удалённого", s.call(s.h, "PATCH", p, map[string]any{"quantity": "1"}), 404)
	s.expect("нет такого", s.call(s.h, "DELETE", "/items/999999999", nil), 404)
	s.expect("не номер", s.call(s.h, "DELETE", "/items/abc", nil), 404)
	s.want("удалили", "Зелёный лук")
}

// SHOP-23: чужой дом не видит и не меняет ничего.
func TestShoppingOtherHome(t *testing.T) {
	s := newShop(t, "idor")
	other := s.env.owner("shopother")
	id := s.add(s.o, "Молоко", "1 л")
	s.expect("отметить", s.tick(s.o, id, true), 200)
	trip := s.finish(s.o)["trip_id"].(float64)
	live := s.add(s.o, "Хлеб", "")
	s.expect("чужая правка", s.call(other, "PATCH", fmt.Sprintf("/items/%.0f", live), map[string]any{"quantity": "9"}), 404)
	s.expect("чужое удаление", s.call(other, "DELETE", fmt.Sprintf("/items/%.0f", live), nil), 404)
	s.expect("чужая отметка", s.tick(other, live, true, "force", true), 404)
	s.expect("отметка купленного в чужом доме", s.tick(other, id, true), 404)
	s.expect("чужой поход", s.call(other, "GET", fmt.Sprintf("/history/%.0f", trip), nil), 404)
	s.expect("история от чужого похода", s.call(other, "GET", fmt.Sprintf("/history?before=%.0f", trip), nil), 404)
	if l := s.list(other); l != "" {
		t.Errorf("чужой список виден: %q", l)
	}
	w := s.do(req{method: "GET", path: shopAPI, token: other.Token, org: s.o.Org})
	s.expect("чужой X-Org-Id", w, 403)
	s.expect("без входа", s.do(req{method: "GET", path: shopAPI, org: s.o.Org}), 401)
	// op_id у каждого свой: чужой повтор не отдаёт чужой ответ.
	op := uniq()
	s.ok(s.o, "POST", "/items", map[string]any{"client_id": op, "item": "Сыр"}, 201)
	s.ok(other, "POST", "/items", map[string]any{"client_id": op, "item": "Своё"}, 201)
	s.want("список не тронут", "Сыр; Хлеб")
}

// SHOP-24: отметки — первая главная, повтор op_id, чужую снимают с force; поход, «Закончить», история.
func TestShoppingTrip(t *testing.T) {
	s := newShop(t, "trip")
	milk, bread, cheese := s.add(s.h, "Молоко", "1 л"), s.add(s.h, "Хлеб", ""), s.add(s.h, "Сыр", "200 г")
	op := uniq()
	at := time.Now().Add(-10 * time.Minute).UTC()
	for i := 0; i < 2; i++ {
		s.expect("отметка", s.tick(s.o, milk, true, "op_id", op, "at", at.Format(time.RFC3339)), 200)
	}
	s.expect("сняла сама", s.tick(s.o, milk, false), 200)
	s.expect("запоздалый повтор первой отметки", s.tick(s.o, milk, true, "op_id", op), 200)
	s.want("повтор op_id не отмечает снова", "Сыр 200 г; Хлеб; Молоко 1 л")
	s.expect("отметка", s.tick(s.o, milk, true), 200)
	v := s.ok(s.o, "GET", "", nil, 200)
	tr, _ := v["trip"].(map[string]any)
	if start, err := time.Parse(time.RFC3339, fmt.Sprint(tr["started_at"])); err != nil || !start.Equal(at.Truncate(time.Second)) {
		t.Errorf("поход с первой отметки по времени телефона: %v", v["trip"])
	}
	if s.ok(s.m, "GET", "", nil, 200)["trip"] != nil {
		t.Error("у менеджера похода нет")
	}
	w := s.tick(s.m, milk, true)
	s.expect("второй отмечает", w, 409)
	if s.json(w)["by_name"] == "" || s.json(w)["by_name"] == nil {
		t.Errorf("409 без имени: %s", w.Body.String())
	}
	s.expect("снять чужую", s.tick(s.m, milk, false), 409)
	s.expect("force не перебивает чужую отметку", s.tick(s.m, milk, true, "force", true), 409)
	s.expect("удалить из чужой корзины", s.call(s.m, "DELETE", fmt.Sprintf("/items/%.0f", milk), nil), 409)
	s.expect("снять чужую с вопросом", s.tick(s.m, milk, false, "force", true), 200)
	s.expect("снова", s.tick(s.o, milk, true), 200)
	// Двое в магазине: каждый закрывает только своё.
	s.expect("менеджер берёт сыр", s.tick(s.m, cheese, true), 200)
	// Пока молоко в корзине, его можно вписать ещё раз.
	s.add(s.h, "молоко", "2 л")
	opF := uniq()
	f := s.ok(s.o, "POST", "/finish", map[string]any{"op_id": opF}, 200)
	if f["bought"] != 1.0 || f["total"] != 3.0 || f["trip_id"] == nil { // молоко + осталось: хлеб, молоко; сыр — в чужой корзине
		t.Errorf("закончить: %v", f)
	}
	if again := s.ok(s.o, "POST", "/finish", map[string]any{"op_id": opF}, 200); again["trip_id"] != f["trip_id"] {
		t.Errorf("повтор «Закончить»: %v", again)
	}
	if again := s.finish(s.o); again["trip_id"] != nil || again["bought"] != 0.0 {
		t.Errorf("без отметок записи нет: %v", again)
	}
	s.want("осталось", "молоко 2 л; Хлеб; Сыр 200 г ✓")
	s.expect("отметка купленного и ушедшего (моё)", s.tick(s.o, milk, true), 200)
	s.expect("отметка купленного и ушедшего (чужое)", s.tick(s.m, milk, true), 409)
	if f := s.finish(s.m); f["bought"] != 1.0 || f["total"] != 3.0 {
		t.Errorf("второй поход: %v", f)
	}
	w = s.call(s.h, "GET", "/history", nil)
	rows := s.jsonList(w)
	if len(rows) != 2 || rows[1]["id"] != f["trip_id"] || rows[1]["bought"] != 1.0 || fmt.Sprint(rows[1]["names"]) != "[Молоко]" {
		t.Fatalf("история: %s", w.Body.String())
	}
	if page := s.jsonList(s.call(s.h, "GET", fmt.Sprintf("/history?before=%.0f", rows[0]["id"]), nil)); len(page) != 1 || page[0]["id"] != rows[1]["id"] {
		t.Errorf("вторая страница: %v", page)
	}
	d := s.ok(s.h, "GET", fmt.Sprintf("/history/%.0f", f["trip_id"]), nil, 200)
	if len(objs(d["menu"])) != 0 || len(objs(d["other"])) != 1 || len(objs(d["left"])) != 2 || d["menu_from"] != "" || d["total"] != 3.0 {
		t.Errorf("поход в истории: %v", d)
	}
	s.expect("живой список — не поход", s.call(s.h, "GET", "/history/1", nil), 404)
	// Осталось в живом списке, в истории — копии: отметка копии ничего не делает.
	left := objs(d["left"])[0]["id"].(float64)
	s.expect("отметка копии", s.tick(s.h, left, true), 404)
	_ = bread
	// Пуш — один, помощнику, без имени списка.
	var n []models.Notification
	s.db.Where("organization_id = ? AND kind <> 'member_joined'", s.o.Org).Find(&n)
	for _, x := range n {
		if x.UserID != s.h.UserID || x.Kind != "list_closed" {
			t.Errorf("лишний пуш: %s пользователю %d", x.Kind, x.UserID)
		}
	}
	if len(n) != 2 {
		t.Errorf("пушей помощнику %d, ждали 2 (по походу)", len(n))
	}
}

// SHOP-25: гонки — две отметки, двойной «+» с одним client_id, двое добавили одно и то же, первый запрос дома.
func TestShoppingRaces(t *testing.T) {
	s := newShop(t, "race")
	both := func(a, b func() int) (int, int) {
		var wg sync.WaitGroup
		var x, y int
		wg.Add(2)
		go func() { defer wg.Done(); x = a() }()
		go func() { defer wg.Done(); y = b() }()
		wg.Wait()
		return x, y
	}
	both(func() int { return s.call(s.o, "GET", "", nil).Code }, func() int { return s.call(s.h, "GET", "", nil).Code })
	var n int64
	s.db.Model(&models.ShoppingList{}).Where("organization_id = ? AND status = 'open'", s.o.Org).Count(&n)
	if n != 1 {
		t.Fatalf("живых списков %d", n)
	}
	for i := 0; i < 8; i++ {
		id := s.add(s.o, fmt.Sprintf("Пункт %d", i), "")
		x, y := both(func() int { return s.tick(s.o, id, true).Code }, func() int { return s.tick(s.m, id, true).Code })
		if x+y != 609 {
			t.Errorf("две отметки: %d и %d", x, y)
		}
		body := map[string]any{"client_id": uniq(), "item": fmt.Sprintf("Двойной %d", i), "quantity": "1"}
		x, y = both(func() int { return s.call(s.h, "POST", "/items", body).Code }, func() int { return s.call(s.h, "POST", "/items", body).Code })
		if x+y != 401 {
			t.Errorf("двойной «+»: %d и %d", x, y)
		}
		same := func(a acct) func() int {
			return func() int {
				return s.call(a, "POST", "/items", map[string]any{"client_id": uniq(), "item": fmt.Sprintf("Вместе %d", i)}).Code
			}
		}
		if x, y = both(same(s.o), same(s.h)); x+y != 610 {
			t.Errorf("двое добавили одно: %d и %d", x, y)
		}
	}
	op := map[string]any{"op_id": uniq()}
	both(func() int { return s.call(s.o, "POST", "/finish", op).Code }, func() int { return s.call(s.o, "POST", "/finish", op).Code })
	s.db.Model(&models.ShoppingList{}).Where("organization_id = ? AND status = 'closed' AND closed_by_user_id = ?", s.o.Org, s.o.UserID).Count(&n)
	if n > 1 {
		t.Errorf("двойное «Закончить»: записей %d", n)
	}
}

// SHOP-26: «Изменения» в походе.
func TestShoppingChanges(t *testing.T) {
	s := newShop(t, "chg")
	a, b, c, d := s.add(s.o, "Хлеб", ""), s.add(s.o, "Молоко", "1 л"), s.add(s.o, "Сыр", ""), s.add(s.o, "Рис", "")
	s.expect("старт", s.tick(s.o, a, true), 200)
	if ch := s.changes(s.o); ch != "" {
		t.Errorf("в начале похода изменений нет: %q", ch)
	}
	s.ok(s.m, "PATCH", fmt.Sprintf("/items/%.0f", b), map[string]any{"quantity": "1,5 л"}, 200)
	s.ok(s.m, "PATCH", fmt.Sprintf("/items/%.0f", b), map[string]any{"quantity": "2 л"}, 200)
	s.ok(s.m, "DELETE", fmt.Sprintf("/items/%.0f", c), nil, 204)
	x := s.add(s.h, "Яйца", "10 шт")
	s.add(s.o, "Своё", "") // моё — не изменение
	s.ok(s.o, "DELETE", fmt.Sprintf("/items/%.0f", d), nil, 204)
	if ch := s.changes(s.o); ch != "added Яйца >10 шт; removed Сыр >; quantity Молоко 1 л>2 л" {
		t.Errorf("изменения: %q", ch)
	}
	if ch := s.changes(s.m); ch != "" {
		t.Errorf("вне похода: %q", ch)
	}
	s.ok(s.m, "PATCH", fmt.Sprintf("/items/%.0f", b), map[string]any{"quantity": "1 л"}, 200)
	s.expect("отметила", s.tick(s.o, x, true), 200)
	if ch := s.changes(s.o); ch != "removed Сыр >" {
		t.Errorf("отмеченное и возвращённое уходят: %q", ch)
	}
	// Отметка убранного (без связи купили): пункт возвращается в корзину.
	s.expect("купила убранное", s.tick(s.o, c, true), 200)
	if ch := s.changes(s.o); ch != "" {
		t.Errorf("купленное убранное: %q", ch)
	}
	if f := s.finish(s.o); f["bought"] != 3.0 {
		t.Errorf("закончить: %v", f)
	}
	if ch := s.changes(s.o); ch != "" {
		t.Errorf("после «Закончить»: %q", ch)
	}
}

// SHOP-27: поход без новых отметок два часа заканчивается сам — при чтении и в фоне; новые отметки держат.
func TestShoppingAutoFinish(t *testing.T) {
	s := newShop(t, "auto")
	a, b := s.add(s.o, "Хлеб", ""), s.add(s.o, "Сыр", "")
	s.expect("отметка", s.tick(s.o, a, true), 200)
	back := func(d time.Duration) {
		s.db.Exec("UPDATE shopping_trips SET last_seen_at = last_seen_at - ?::interval, last_mark_at = last_mark_at - ?::interval WHERE organization_id = ?",
			fmt.Sprintf("%d minutes", int(d.Minutes())), fmt.Sprintf("%d minutes", int(d.Minutes())), s.o.Org)
	}
	back(100 * time.Minute)
	s.want("ещё идёт", "Сыр; Хлеб ✓")
	s.expect("новая отметка продлевает", s.tick(s.o, b, true), 200)
	back(100 * time.Minute)
	s.want("продлён", "Сыр ✓; Хлеб ✓")
	back(30 * time.Minute)
	s.want("закончился сам", "")
	rows := s.jsonList(s.call(s.o, "GET", "/history", nil))
	if len(rows) != 1 || rows[0]["bought"] != 2.0 {
		t.Fatalf("история: %v", rows)
	}
	if at, _ := time.Parse(time.RFC3339, fmt.Sprint(rows[0]["finished_at"])); time.Since(at) < 2*time.Hour {
		t.Errorf("время похода — последняя отметка: %v", rows[0]["finished_at"])
	}
	// В фоне; и отметки человека, которого в доме больше нет.
	c := s.add(s.o, "Рис", "")
	s.expect("отметка", s.tick(s.m, c, true), 200)
	s.db.Exec("DELETE FROM shopping_trips WHERE organization_id = ?", s.o.Org)
	s.db.Exec("UPDATE shopping_list_items SET purchased_by_user_id = NULL, purchased_at = now() - interval '3 hours' WHERE id = ?", uint(c))
	if done, err := shopping.Expire(s.db, s.o.Org); err != nil || len(done) != 1 {
		t.Errorf("фоновый проход: %v %v", done, err)
	}
	s.want("осиротевшие отметки в истории", "")
}

// dish ставит блюдо в приём пищи и возвращает задачу.
func (s *shop) meal(day int, title string, recipe uint, servings int) models.ScheduleTask {
	s.t.Helper()
	sc, err := models.EnsureDailySchedule(s.db, s.o.Org, clock.OrgToday(s.db, s.o.Org).AddDate(0, 0, day), false)
	if err != nil {
		s.t.Fatal(err)
	}
	tk := models.ScheduleTask{OrganizationID: s.o.Org, ScheduleID: sc.ID, TaskType: "meal", Title: title + " - all", Time: "13:00", Servings: models.Halves(servings * 2)}
	s.db.Create(&tk)
	s.db.Exec("INSERT INTO meal_recipes (schedule_task_id, recipe_id) VALUES (?, ?)", tk.ID, recipe)
	return tk
}

func (s *shop) recipe(name, ingr string) uint {
	s.t.Helper()
	w := s.do(req{method: "POST", path: "/admin/api/recipes", token: s.o.Token, org: s.o.Org, body: map[string]any{
		"name": name, "ingredients": ingr, "family_member": "all", "is_active": true, "servings": 1}})
	s.expect("рецепт "+name, w, 201)
	return s.noStorage(uint(s.json(w)["id"].(float64)))
}

// noStorage — рецепт без сроков хранения, как до справочника (ST-01): тесты запаса и автоплана задают их сами.
// «manual» — чтобы правка рецепта в тесте не дополнила их снова.
func (s *shop) noStorage(id uint) uint {
	s.t.Helper()
	s.db.Model(&models.Recipe{}).Where("id = ?", id).Updates(map[string]any{"fridge_days": nil, "freezer_ok": false,
		"freezer_months": nil, "freezer_months_vacuum": nil, "storage_source": "manual"})
	return id
}

func (s *shop) admin(method, path string, body any, code int) {
	s.t.Helper()
	s.expect(method+" "+path, s.do(req{method: method, path: "/admin/api" + path, token: s.o.Token, org: s.o.Org, body: body}), code)
}

func (s *shop) collect(a acct, days int) string {
	s.t.Helper()
	return fmt.Sprint(s.ok(a, "POST", "/menu", map[string]any{"days": days, "op_id": uniq()}, 200)["added_days"])
}

func (s *shop) date(n int) string {
	return clock.OrgToday(s.db, s.o.Org).AddDate(0, 0, n).Format("2006-01-02")
}

// SHOP-28: взять из меню — что попадёт, повторный сбор, дни уже добавлены, уже куплено сегодня, новые дни.
func TestShoppingMenu(t *testing.T) {
	s := newShop(t, "menu")
	borsch := s.recipe("Борщ", "Говядина — 100 г\nСвёкла — 70 г\nМолоко — 100 мл\nСоль\nВода — 1 л")
	kasha := s.recipe("Каша", "Гречка — 150 г\nМолоко — 200 мл\nSalt")
	s.meal(1, "Обед", borsch, 2)
	s.meal(2, "Завтрак", kasha, 2)
	s.add(s.m, "Гречка", "400 г")
	milk := s.add(s.m, "Молоко", "1 л")
	s.expect("молоко куплено сегодня", s.tick(s.m, milk, true), 200)
	s.finish(s.m)

	p := s.ok(s.h, "GET", "/menu?days=3", nil, 200)
	days := objs(p["days"])
	if len(days) != 3 || days[0]["added"] != nil || fmt.Sprint(days[1]["dishes"]) != "[Борщ]" ||
		fmt.Sprint(p["new_days"]) != fmt.Sprintf("[%s %s]", s.date(1), s.date(2)) {
		t.Fatalf("дни: %v", p)
	}
	names := func(v any) string {
		out := []string{}
		for _, x := range objs(v) {
			out = append(out, fmt.Sprint(x["item"], " ", x["quantity"]))
		}
		return strings.Join(out, "; ")
	}
	if got := names(p["add"]); got != "Свёкла 150 г; Говядина 200 г" {
		t.Errorf("добавим: %q", got)
	}
	// Гречка вписана руками (400 г) и покрывает меню (300 г): большее, а не сумма (решение 21.12.2026).
	cov := objs(p["covered"])
	if len(objs(p["more"])) != 0 || len(cov) != 1 || fmt.Sprint(cov[0]["item"], cov[0]["manual"], cov[0]["menu"]) != "Гречка400 г300 г" {
		t.Errorf("нужно больше %v, покрыто вручную %v", p["more"], p["covered"])
	}
	if fmt.Sprint(p["bought"]) != "[Молоко]" || fmt.Sprint(p["pantry"]) != "[Соль Salt]" {
		t.Errorf("куплено %v, есть дома %v", p["bought"], p["pantry"])
	}
	s.want("просмотр ничего не меняет", "Гречка 400 г")

	op := uniq()
	for i := 0; i < 2; i++ { // повтор op_id
		r := s.ok(s.h, "POST", "/menu", map[string]any{"days": 2, "op_id": op}, 200)
		if fmt.Sprint(r["added_days"]) != fmt.Sprintf("[%s]", s.date(1)) {
			t.Errorf("добавлено: %v", r)
		}
	}
	s.want("первый день", "Свёкла 150 г; Говядина 200 г; Гречка 400 г")
	if it := s.item("Свёкла"); it["from_menu"] != true || objs(it["dishes"])[0]["recipe"] != "Борщ" || it["by_user_id"] != float64(s.h.UserID) {
		t.Errorf("пункт из меню: %v", it)
	}
	p = s.ok(s.o, "GET", "/menu?days=3", nil, 200)
	d1 := objs(p["days"])[1]
	if a, _ := d1["added"].(map[string]any); a == nil || a["by_name"] == "" {
		t.Errorf("день добавлен кем: %v", d1)
	}
	if got := s.collect(s.o, 2); got != "[]" {
		t.Errorf("уменьшили дни — ничего не меняется: %s", got)
	}
	if got := s.collect(s.o, 3); got != fmt.Sprintf("[%s]", s.date(2)) {
		t.Errorf("новый день: %s", got)
	}
	s.want("повторный сбор не удваивает", "Свёкла 150 г; Говядина 200 г; Гречка 400 г")
	v := s.ok(s.o, "GET", "", nil, 200)
	if fmt.Sprint(v["pantry"]) != "[Соль Salt]" {
		t.Errorf("проверьте: %v", v["pantry"])
	}
	// «+ Соль»: в список и в память; повтор не добавляет второй раз.
	for i := 0; i < 2; i++ {
		if it := s.ok(s.o, "POST", "/pantry", map[string]any{"item": "соль"}, 200); it["item"] != "Соль" || it["from_menu"] != true {
			t.Errorf("+ соль: %v", it)
		}
	}
	if v := s.ok(s.o, "GET", "", nil, 200); fmt.Sprint(v["pantry"]) != "[Salt]" || strings.Count(s.list(s.o), "Соль") != 1 {
		t.Errorf("после «+»: %v, %s", v["pantry"], s.list(s.o))
	}
	// Поход с меню в истории.
	s.expect("куплено", s.tick(s.o, s.item("Свёкла")["id"].(float64), true), 200)
	f := s.finish(s.o)
	d := s.ok(s.o, "GET", fmt.Sprintf("/history/%.0f", f["trip_id"]), nil, 200)
	if len(objs(d["menu"])) != 1 || d["menu_from"] != s.date(1) || d["menu_to"] != s.date(1) || len(objs(d["left"])) != 3 {
		t.Errorf("поход с меню: %v", d)
	}
	if v := s.ok(s.o, "GET", "", nil, 200); fmt.Sprint(v["pantry"]) != "[]" {
		t.Errorf("«проверьте» после похода: %v", v["pantry"])
	}
	s.expect("0 дней", s.call(s.h, "POST", "/menu", map[string]any{"days": 0, "op_id": uniq()}), 400)
	s.expect("8 дней", s.call(s.h, "GET", "/menu?days=8", nil), 400)
}

// SHOP-29: подстройка — порции, замена, «Вернуть», перенос, выходной (задача исчезла), правка рецепта; купленное,
// вписанное и правленое руками не трогаем. SHOP-48: сама только убирает, добавляет — «Взять из меню».
func TestShoppingSync(t *testing.T) {
	s := newShop(t, "sync")
	borsch := s.recipe("Борщ", "Свёкла — 70 г\nЛук — 100 г\nКапуста — 100 г")
	plov := s.recipe("Плов", "Рис — 80 г\nЛук — 50 г")
	omlet := s.recipe("Омлет", "Яйца — 2 шт\nЛук — 50 г")
	lunch := s.meal(1, "Обед", borsch, 2)
	s.meal(2, "Завтрак", omlet, 2)
	s.add(s.m, "Капуста", "1 шт")
	s.collect(s.h, 3)
	s.want("сбор", "Лук 300 г; Свёкла 150 г; Яйца 4 шт; Капуста 1 шт + 200 г")

	tp := fmt.Sprintf("/tasks/%d", lunch.ID)
	// Сам список ничего не дописывает (05.12.2026, владелица): порций больше — ждёт «Взять из меню».
	s.admin("PUT", tp+"/servings", map[string]any{"servings": 4}, 200)
	s.want("порций больше — список прежний", "Лук 300 г; Свёкла 150 г; Яйца 4 шт; Капуста 1 шт + 200 г")
	if got := s.collect(s.h, 3); got != fmt.Sprintf("[%s]", s.date(1)) {
		t.Errorf("рост порций — день снова к сбору: %s", got)
	}
	s.want("порций больше — по кнопке", "Лук 500 г; Свёкла 300 г; Яйца 4 шт; Капуста 1 шт + 400 г")
	s.admin("PUT", tp+"/servings", map[string]any{"servings": 2}, 200)
	s.want("как было", "Лук 300 г; Свёкла 150 г; Яйца 4 шт; Капуста 1 шт + 200 г")

	// Рецепт в библиотеке поправили — собранное не меняется.
	s.db.Exec("UPDATE recipes SET ingredients = 'Свёкла — 500 г' WHERE id = ?", borsch)
	s.want("правка рецепта", "Лук 300 г; Свёкла 150 г; Яйца 4 шт; Капуста 1 шт + 200 г")

	beet := s.item("Свёкла")["id"]
	s.admin("POST", tp+"/swap", map[string]any{"from_recipe_id": borsch, "to_recipe_id": plov}, 200)
	s.want("замена: своё ушло, общее уменьшилось, вписанное осталось, нового нет", "Лук 100 г; Яйца 4 шт; Капуста 1 шт")
	s.collect(s.h, 3)
	s.want("замена по кнопке", "Рис 200 г; Лук 200 г; Яйца 4 шт; Капуста 1 шт")
	s.admin("POST", tp+"/swap/undo", map[string]any{"recipe_id": plov}, 200)
	s.want("вернули — само не дописалось", "Лук 100 г; Яйца 4 шт; Капуста 1 шт")
	s.collect(s.h, 3)
	s.want("вернули по кнопке", "Свёкла 150 г; Лук 300 г; Яйца 4 шт; Капуста 1 шт + 200 г")
	if s.item("Свёкла")["id"] != beet {
		t.Error("вернулся другой пункт, а не тот же")
	}

	// Купленное не трогаем и не докупаем после «Вернуть»; правленое руками — не трогаем; удалённое руками — не возвращаем.
	s.expect("свёкла куплена", s.tick(s.o, beet.(float64), true), 200)
	s.ok(s.o, "PATCH", fmt.Sprintf("/items/%.0f", s.item("Лук")["id"]), map[string]any{"quantity": "1 кг"}, 200)
	s.ok(s.o, "DELETE", fmt.Sprintf("/items/%.0f", s.item("Яйца")["id"]), nil, 204)
	s.admin("POST", tp+"/swap", map[string]any{"from_recipe_id": borsch, "to_recipe_id": plov}, 200)
	s.collect(s.h, 3)
	s.want("замена 2", "Рис 200 г; Лук 1 кг; Капуста 1 шт; Свёкла 150 г ✓")
	s.finish(s.o)
	s.admin("POST", tp+"/swap/undo", map[string]any{"recipe_id": plov}, 200)
	s.collect(s.h, 3)
	s.want("вернули 2", "Лук 1 кг; Капуста 1 шт + 200 г")
	s.admin("PUT", tp+"/servings", map[string]any{"servings": 5}, 200)
	s.want("порций больше — само не докупает", "Лук 1 кг; Капуста 1 шт + 200 г")
	s.collect(s.h, 3)
	s.want("докупить только разницу", "Свёкла 250 г; Лук 1 кг; Капуста 1 шт + 500 г") // 70 × 5 − 140 = 210 → 250
	s.admin("PUT", tp+"/servings", map[string]any{"servings": 2}, 200)

	// Перенесли обед на другой собранный день — ничего не меняется; задача исчезла (выходной) — продукты уходят.
	sc, _ := models.EnsureDailySchedule(s.db, s.o.Org, clock.OrgToday(s.db, s.o.Org).AddDate(0, 0, 2), false)
	s.db.Exec("UPDATE schedule_tasks SET schedule_id = ? WHERE id = ?", sc.ID, lunch.ID)
	s.want("перенос", "Лук 1 кг; Капуста 1 шт + 200 г")
	s.db.Exec("DELETE FROM meal_recipes WHERE schedule_task_id = ?", lunch.ID)
	s.db.Exec("DELETE FROM schedule_tasks WHERE id = ?", lunch.ID)
	s.want("выходной", "Лук 1 кг; Капуста 1 шт")
	var n int64
	s.db.Model(&models.ShoppingEvent{}).Where("organization_id = ?", s.o.Org).Count(&n)
	s.list(s.o)
	var again int64
	s.db.Model(&models.ShoppingEvent{}).Where("organization_id = ?", s.o.Org).Count(&again)
	if n != again {
		t.Errorf("подстройка не сходится: событий %d → %d", n, again)
	}
	// Новое блюдо в уже добавленный день само не дописывается — ждёт «Взять из меню».
	s.meal(1, "Ужин", plov, 1)
	s.want("новое блюдо — список прежний", "Лук 1 кг; Капуста 1 шт")
	if got := s.collect(s.h, 3); got != fmt.Sprintf("[%s]", s.date(1)) {
		t.Errorf("новое блюдо в собранном дне — день к сбору: %s", got)
	}
	s.want("новое блюдо по кнопке", "Рис 80 г; Лук 1 кг; Капуста 1 шт")
}

// SHOP-30: память дома — два сбора подряд удалили → «дома есть»; «+» → «покупаем»; купили — счёт заново.
func TestShoppingMemory(t *testing.T) {
	s := newShop(t, "mem")
	r := s.recipe("Салат", "Масло для салата — 10 г\nОгурец — 1 шт\nСоль")
	day := 0
	next := func() {
		day++
		s.meal(day, "Обед", r, 2)
		s.collect(s.o, day+1)
	}
	del := func(name string) {
		s.t.Helper()
		it := s.item(name)
		if it == nil {
			t.Fatalf("нет пункта %s: %s", name, s.list(s.o))
		}
		s.ok(s.o, "DELETE", fmt.Sprintf("/items/%.0f", it["id"]), nil, 204)
	}
	next()
	del("Масло для салата")
	next()
	del("Масло для салата")
	next()
	if s.item("Масло для салата") != nil {
		t.Error("удалили в двух сборах подряд — больше не предлагаем")
	}
	if v := s.ok(s.o, "GET", "", nil, 200); !strings.Contains(fmt.Sprint(v["pantry"]), "Масло для салата") {
		t.Errorf("проверьте: %v", v["pantry"])
	}
	s.ok(s.o, "POST", "/pantry", map[string]any{"item": "Масло для салата"}, 200)
	s.ok(s.o, "POST", "/pantry", map[string]any{"item": "Соль"}, 200)
	del("Масло для салата")
	del("Соль")
	next()
	if s.item("Масло для салата") == nil || s.item("Соль") == nil {
		t.Errorf("после «+» — покупаем: %s", s.list(s.o))
	}
	// Удалили, купили, удалили — не подряд.
	del("Огурец")
	next()
	s.expect("куплено", s.tick(s.o, s.item("Огурец")["id"].(float64), true), 200)
	s.finish(s.o)
	next()
	if it := s.item("Огурец"); it != nil {
		del("Огурец")
	}
	var m models.ShoppingMemory
	s.db.Where("organization_id = ? AND key = ?", s.o.Org, "огурец").First(&m)
	if m.Mode == models.ShoppingHave {
		t.Errorf("не подряд: %+v", m)
	}
}

// SHOP-31: сборки 3–5 и открытые вкладки работают на живом списке.
func TestShoppingOldClients(t *testing.T) {
	s := newShop(t, "old")
	old := func(a acct, method, path string, body any, code int) map[string]any {
		t.Helper()
		w := s.do(req{method: method, path: "/helper/api/shopping-lists" + path, token: a.Token, org: a.Org, body: body})
		s.expect(method+" "+path, w, code)
		return s.json(w)
	}
	l := old(s.h, "POST", "", map[string]any{"items": []map[string]string{{"item": "Молоко", "quantity": "1 л"}, {"item": "Хлеб"}}}, 201)
	if l["status"] != "open" || len(objs(l["items"])) != 2 {
		t.Fatalf("создание: %v", l)
	}
	id := fmt.Sprintf("/%.0f", l["id"])
	if again := old(s.o, "POST", "", nil, 201); again["id"] != l["id"] {
		t.Errorf("второй список — тот же живой: %v", again["id"])
	}
	old(s.h, "POST", id+"/send", nil, 200)
	old(s.o, "POST", id+"/viewed", nil, 200)
	it := old(s.h, "POST", id+"/items", map[string]any{"item": "молоко", "quantity": "1 л"}, 201)
	if it["quantity"] != "2 л" {
		t.Errorf("повтор складывается: %v", it)
	}
	w := s.do(req{method: "GET", path: "/helper/api/shopping-lists", token: s.o.Token, org: s.o.Org})
	if lists := s.jsonList(w); len(lists) != 1 || lists[0]["total"] != 2.0 || lists[0]["status"] != "open" {
		t.Errorf("открытые: %s", w.Body.String())
	}
	// Список, уже переехавший без viewed_at: старым приложениям он всё равно не «новый».
	s.db.Exec("UPDATE shopping_lists SET viewed_at = NULL WHERE id = ?", uint(l["id"].(float64)))
	w = s.do(req{method: "GET", path: "/helper/api/shopping-lists", token: s.o.Token, org: s.o.Org})
	if lists := s.jsonList(w); len(lists) != 1 || lists[0]["viewed_at"] == nil || old(s.o, "GET", id, nil, 200)["viewed_at"] == nil {
		t.Errorf("метка «новый список» не гаснет: %s", w.Body.String())
	}
	iid := fmt.Sprintf("%s/items/%.0f", id, it["id"])
	if p := old(s.o, "PATCH", iid, map[string]any{"purchased": true}, 200); p["purchased"] != true {
		t.Errorf("отметка: %v", p)
	}
	old(s.h, "PATCH", iid, map[string]any{"purchased": true}, 200) // уже отмечено — не ошибка
	old(s.h, "DELETE", iid, nil, 409)                              // в корзине у другого
	old(s.o, "DELETE", id, nil, 409)
	old(s.h, "DELETE", id, nil, 409)
	if tr := s.ok(s.o, "GET", "", nil, 200)["trip"]; tr == nil {
		t.Error("старая отметка начинает поход")
	}
	r := old(s.h, "POST", id+"/close", nil, 200)
	if r["next_id"] != l["id"] || r["closed_id"] == l["id"] {
		t.Errorf("закрытие: %v", r)
	}
	rows := s.jsonList(s.call(s.o, "GET", "/history", nil))
	if len(rows) != 1 || rows[0]["bought"] != 1.0 || rows[0]["total"] != 2.0 || rows[0]["id"] != r["closed_id"] {
		t.Errorf("история: %v", rows)
	}
	closed := fmt.Sprintf("/%.0f", r["closed_id"])
	if c := old(s.o, "GET", closed, nil, 200); c["status"] != "closed" || c["total"] != 2.0 || c["purchased"] != 1.0 {
		t.Errorf("закрытый: %v", c)
	}
	old(s.o, "POST", closed+"/items", map[string]any{"item": "x"}, 409)
	old(s.o, "POST", closed+"/close", nil, 409)
	w = s.do(req{method: "GET", path: "/helper/api/shopping-lists?status=closed", token: s.o.Token, org: s.o.Org})
	if len(s.jsonList(w)) != 1 {
		t.Errorf("закрытые: %s", w.Body.String())
	}
	if r := old(s.o, "POST", id+"/close", nil, 200); r["closed_id"] != l["id"] || r["next_id"] != l["id"] {
		t.Errorf("закрыть без отметок: %v", r)
	}
	// Слитый список открывается как живой.
	m := models.ShoppingList{OrganizationID: s.o.Org, ListDate: "2026-11-30", Status: models.ShoppingListMerged}
	s.db.Create(&m)
	if x := old(s.o, "GET", fmt.Sprintf("/%d", m.ID), nil, 200); x["id"] != l["id"] {
		t.Errorf("слитый: %v", x["id"])
	}
	old(s.h, "DELETE", closed, nil, 403)
	old(s.o, "DELETE", closed, nil, 200)
}

// SHOP-32: убранный из команды, пока ждал, не пишет в список; удаление аккаунта и отметка не оставляют номера.
func TestShoppingAfterLeaving(t *testing.T) {
	s := newShop(t, "left")
	id := s.add(s.h, "Молоко", "")
	s.expect("отметка", s.tick(s.h, id, true), 200)
	s.db.Exec("DELETE FROM memberships WHERE user_id = ? AND organization_id = ?", s.h.UserID, s.o.Org)
	s.expect("не в команде", s.call(s.h, "GET", "", nil), 403)
	uid := s.h.UserID
	if err := shopping.Do(s.db, s.o.Org, &uid, func(*shopping.Session) error { return nil }); err != shopping.ErrNotHere {
		t.Errorf("под блокировкой членство проверяется ещё раз: %v", err)
	}
	s.want("его отметка видна", "Молоко ✓")
}
