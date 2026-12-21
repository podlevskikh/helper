package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// toolJSON — вызвать инструмент и разобрать ответ; code — код отказа ("" — получилось).
func (e *env) toolJSON(token, name string, args map[string]any) (m map[string]any, errCode string) {
	e.t.Helper()
	txt, isErr := e.tool(token, name, args)
	if isErr {
		if c := code(txt); c != "" {
			return nil, c
		}
		return nil, txt
	}
	if err := json.Unmarshal([]byte(txt), &m); err != nil {
		e.t.Fatalf("%s: %s", name, txt)
	}
	return m, ""
}

// addMenu — add_menu_to_shopping как ИИ после «да» человека: первый вызов спрашивает, второй с confirm_token добавляет.
// Нечего добавить или повтор того же запроса — ответ первого вызова.
func (e *env) addMenu(token string, args map[string]any) map[string]any {
	e.t.Helper()
	first, c := e.toolJSON(token, "add_menu_to_shopping", args)
	if c != "" {
		e.t.Fatalf("add_menu_to_shopping %v: %s", args, c)
	}
	if first["status"] != "needs_confirmation" {
		return first
	}
	b := map[string]any{"confirm_token": first["confirm_token"]}
	for k, v := range args {
		b[k] = v
	}
	m, c := e.toolJSON(token, "add_menu_to_shopping", b)
	if c != "" || m["status"] != nil {
		e.t.Fatalf("add_menu_to_shopping с подтверждением: %s %v", c, m)
	}
	return m
}

type shopRow struct {
	id      float64
	version string
	raw     map[string]any
}

func (e *env) shopRows(token string) map[string]shopRow {
	e.t.Helper()
	m, c := e.toolJSON(token, "get_shopping_list", nil)
	if c != "" {
		e.t.Fatalf("get_shopping_list: %s", c)
	}
	out := map[string]shopRow{}
	for _, x := range m["items"].([]any) {
		r := x.(map[string]any)
		out[r["item"].(string)] = shopRow{r["id"].(float64), r["version"].(string), r}
	}
	return out
}

// MCP-38: покупки через ИИ-приложение — добавить, изменить, убрать; повтор, дубль, корзина, устаревшее, чужой дом, два шага.
func TestMCPShopping(t *testing.T) {
	s := newShop(t, "mcp")
	t.Setenv("MCP_RIGHTS", allRights)
	e := s.env
	_, tok, _ := e.consent(s.o, s.o.Org, "", []string{"shopping"})

	// Добавили; повтор того же запроса ничего не делает; такой уже есть — exists; merge складывает.
	args := map[string]any{"request_id": "r1", "items": []map[string]any{{"item": "Молоко", "quantity": "1 л"}, {"item": "Хлеб"}, {"item": "  "}}}
	m, _ := e.toolJSON(tok, "add_shopping_items", args)
	st := func(m map[string]any) string {
		var out []string
		for _, x := range m["items"].([]any) {
			out = append(out, x.(map[string]any)["status"].(string))
		}
		return strings.Join(out, ",")
	}
	if st(m) != "added,added,bad_input" {
		t.Fatalf("добавили: %v", m)
	}
	if m, _ := e.toolJSON(tok, "add_shopping_items", args); st(m) != "repeated,repeated,bad_input" || len(e.shopRows(tok)) != 2 {
		t.Fatalf("повтор: %v", m)
	}
	m, _ = e.toolJSON(tok, "add_shopping_items", map[string]any{"request_id": "r2", "items": []map[string]any{{"item": "молоко", "quantity": "500 мл"}}})
	if st(m) != "exists" {
		t.Fatalf("дубль: %v", m)
	}
	merge := map[string]any{"request_id": "r3", "items": []map[string]any{{"item": "молоко", "quantity": "1 л", "merge": true}}}
	e.toolJSON(tok, "add_shopping_items", merge)
	e.toolJSON(tok, "add_shopping_items", merge) // повтор не складывает второй раз
	rows := e.shopRows(tok)
	if q := rows["Молоко"].raw["quantity"]; q != "2 л" && q != "2 l" {
		t.Fatalf("сложили: %v", rows["Молоко"].raw)
	}
	for _, bad := range []map[string]any{{"request_id": "", "items": []map[string]any{{"item": "x"}}}, {"request_id": "r", "items": []map[string]any{}}} {
		if _, c := e.toolJSON(tok, "add_shopping_items", bad); c != "bad_input" {
			t.Fatalf("негодный запрос: %s", c)
		}
	}
	many := []map[string]any{}
	for i := 0; i < 31; i++ {
		many = append(many, map[string]any{"item": fmt.Sprint("x", i)})
	}
	if _, c := e.toolJSON(tok, "add_shopping_items", map[string]any{"request_id": "m", "items": many}); c != "bad_input" {
		t.Fatalf("31 пункт: %s", c)
	}

	// Имён людей нет; в приложении видно, кто добавил.
	txt, _ := e.tool(tok, "get_shopping_list", nil)
	var owner models.User
	e.db.First(&owner, s.o.UserID)
	if strings.Contains(txt, owner.Name) || strings.Contains(txt, "by_name") || strings.Contains(txt, s.o.Email) {
		t.Fatalf("имя в списке: %s", txt)
	}

	// Правка: только с версией; устаревшая — отказ; чужой дом — нет такого.
	milk := rows["Молоко"]
	// SHOP-DEPT-04: отдел виден и правится; «Другое» не выбрать; версия от отдела не меняется.
	if !strings.Contains(strings.ReplaceAll(txt, " ", ""), `"department":"dairy"`) {
		t.Fatalf("отдел в списке: %s", txt)
	}
	if out, c := e.toolJSON(tok, "edit_shopping_item", map[string]any{"id": milk.id, "version": milk.version, "department": "grocery"}); c != "" || out["department"] != "grocery" {
		t.Fatalf("отдел: %s %v", c, out)
	}
	if _, c := e.toolJSON(tok, "edit_shopping_item", map[string]any{"id": milk.id, "version": milk.version, "department": "other"}); c != "bad_input" {
		t.Fatalf("«Другое»: %s", c)
	}
	if _, c := e.toolJSON(tok, "edit_shopping_item", map[string]any{"id": milk.id, "version": milk.version, "quantity": "3 л"}); c != "" {
		t.Fatalf("правка: %s", c)
	}
	if _, c := e.toolJSON(tok, "edit_shopping_item", map[string]any{"id": milk.id, "version": milk.version, "quantity": "4 л"}); c != "stale" {
		t.Fatalf("устаревшая правка: %s", c)
	}
	other := e.owner("mcpShopOther")
	_, foreign, _ := e.consent(other, other.Org, "", []string{"shopping"})
	milk = e.shopRows(tok)["Молоко"]
	for name, a := range map[string]map[string]any{"edit_shopping_item": {"id": milk.id, "version": milk.version, "quantity": "9"},
		"remove_shopping_items": {"items": []map[string]any{{"id": milk.id, "version": milk.version}}}} {
		if _, c := e.toolJSON(foreign, name, a); c != "not_found" {
			t.Fatalf("чужой дом, %s: %s", name, c)
		}
	}
	if len(e.shopRows(foreign)) != 0 {
		t.Fatal("чужой список виден")
	}

	// В корзине — нельзя ни поправить, ни убрать; имени нет.
	s.tick(s.h, rows["Хлеб"].id, true)
	bread := e.shopRows(tok)["Хлеб"]
	if bread.raw["in_cart"] != true {
		t.Fatalf("в корзине: %v", bread.raw)
	}
	if _, c := e.toolJSON(tok, "remove_shopping_items", map[string]any{"items": []map[string]any{{"id": milk.id, "version": milk.version}, {"id": bread.id, "version": bread.version}}}); c != "taken" {
		t.Fatalf("убрать из корзины: %s", c)
	}
	if _, ok := e.shopRows(tok)["Молоко"]; !ok {
		t.Fatal("всё или ничего: молоко убралось")
	}
	if _, c := e.toolJSON(tok, "remove_shopping_items", map[string]any{"items": []map[string]any{{"id": milk.id, "version": milk.version}}}); c != "" {
		t.Fatalf("убрать: %s", c)
	}

	// MCP-28: больше пяти — сначала список и код; код одноразовый, чужой и с другими параметрами не годится.
	six := []map[string]any{}
	add := []map[string]any{}
	for i := 0; i < 6; i++ {
		add = append(add, map[string]any{"item": fmt.Sprint("Товар ", i)})
	}
	e.toolJSON(tok, "add_shopping_items", map[string]any{"request_id": "six", "items": add})
	for n, r := range e.shopRows(tok) {
		if strings.HasPrefix(n, "Товар") {
			six = append(six, map[string]any{"id": r.id, "version": r.version})
		}
	}
	m, c := e.toolJSON(tok, "remove_shopping_items", map[string]any{"items": six})
	token, _ := m["confirm_token"].(string)
	if c != "" || m["status"] != "needs_confirmation" || token == "" || len(m["will_remove"].([]any)) != 6 || len(e.shopRows(tok)) != 7 {
		t.Fatalf("первый шаг: %s %v", c, m)
	}
	_, tok2, _ := e.consentVia(chatgptRedirect, s.o, s.o.Org, "", []string{"shopping"})
	for _, x := range []struct {
		who, token string
		items      any
	}{{tok2, token, six}, {tok, "чужой", six}, {tok, token, six[:5]}} {
		// Пять — без подтверждения вовсе, поэтому для другого набора берём шесть с другой версией.
		if list, ok := x.items.([]map[string]any); ok && len(list) == 5 {
			x.items = append(append([]map[string]any{}, six[1:]...), map[string]any{"id": six[0]["id"], "version": "другая"})
		}
		if _, c := e.toolJSON(x.who, "remove_shopping_items", map[string]any{"items": x.items, "confirm_token": x.token}); c != "confirmation_expired" {
			t.Fatalf("негодный код: %s", c)
		}
	}
	// Код с другими параметрами сгорел: просим заново.
	m, _ = e.toolJSON(tok, "remove_shopping_items", map[string]any{"items": six})
	token = m["confirm_token"].(string)
	if _, c := e.toolJSON(tok, "remove_shopping_items", map[string]any{"items": six, "confirm_token": token}); c != "" || len(e.shopRows(tok)) != 1 {
		t.Fatalf("второй шаг: %s, осталось %d", c, len(e.shopRows(tok)))
	}
	if _, c := e.toolJSON(tok, "remove_shopping_items", map[string]any{"items": six, "confirm_token": token}); c != "confirmation_expired" {
		t.Fatalf("код второй раз: %s", c)
	}

	// Меню: сначала посмотреть, потом добавить; повтор тот же; блюда видны только вместе с правом на меню.
	for _, d := range []int{0, 8} {
		if _, c := e.toolJSON(tok, "get_menu_products", map[string]any{"days": d}); c != "bad_input" {
			t.Fatalf("дней %d: %s", d, c)
		}
	}
	s.routineFood(t)
	m, c = e.toolJSON(tok, "get_menu_products", map[string]any{"days": 2})
	if b, _ := json.Marshal(m); c != "" || len(m["add"].([]any)) == 0 || strings.Contains(string(b), "dishes") || len(e.shopRows(tok)) != 1 {
		t.Fatalf("что добавится: %s %v", c, m)
	}
	am := map[string]any{"days": 2, "request_id": "menu"}
	m = e.addMenu(tok, am)
	n := len(e.shopRows(tok))
	if len(m["added_days"].([]any)) == 0 || n < 2 {
		t.Fatalf("добавили меню: %v", m)
	}
	if m2, _ := e.toolJSON(tok, "add_menu_to_shopping", am); fmt.Sprint(m2) != fmt.Sprint(m) || len(e.shopRows(tok)) != n {
		t.Fatalf("повтор меню: %v", m2)
	}
	txt, _ = e.tool(tok, "get_shopping_list", nil)
	if strings.Contains(txt, "Борщ") {
		t.Fatalf("блюда без права на меню: %s", txt)
	}
	_, both, _ := e.consent(s.o, s.o.Org, "", []string{"shopping", "kitchen"})
	if txt, _ = e.tool(both, "get_shopping_list", nil); !strings.Contains(txt, "Борщ") {
		t.Fatalf("блюда с правом на меню: %s", txt)
	}
	// Без права — ни одного действия.
	_, kitchen, _ := e.consentVia(grokRedirect, s.o, s.o.Org, "", []string{"kitchen"})
	for _, name := range []string{"get_shopping_list", "get_menu_products", "add_shopping_items", "edit_shopping_item", "remove_shopping_items", "add_menu_to_shopping"} {
		if _, c := e.toolJSON(kitchen, name, map[string]any{}); c != "no_access" {
			t.Fatalf("%s без права: %s", name, c)
		}
	}
}

// routineFood — обед каждый день с рецептом «Борщ» (две порции свёклы).
func (s *shop) routineFood(t *testing.T) {
	t.Helper()
	dt := s.dishType(s.o, "Обед mcp")
	w := s.do(req{method: "POST", path: "/admin/api/recipes", token: s.o.Token, org: s.o.Org, body: map[string]any{"name": "Борщ",
		"ingredients": "Свёкла — 80 г\nКапуста — 100 г", "servings": 1, "dish_type_id": dt}})
	s.expect("рецепт", w, 201)
	w = s.do(req{method: "POST", path: "/admin/api/routines", token: s.o.Token, org: s.o.Org, body: map[string]any{"kind": "food", "title": "Обед",
		"repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7}, "time_mode": "exact", "times": []string{"23:30"},
		"assigned_to_user_id": s.o.UserID, "dishes": []map[string]any{{"dish_type_id": dt, "servings": 2}}}})
	s.expect("обед", w, 201)
}
