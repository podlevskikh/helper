package server

import (
	"fmt"
	"strings"
	"testing"
)

// SHOP-63: «Добавить в покупки» после утверждения берёт утверждённую неделю целиком — с понедельника по воскресенье,
// а не 7 дней с сегодня. Сегодня пт 20.11, неделя 23–29.11 (ужин пн–сб): её конец дальше 7 дней, которые приложение
// держит собранными.
func TestShoppingWeekFromMonday(t *testing.T) {
	s := newWP(t, "shop-week", false)
	next := s.approve(s.build("2026-11-23", 0))
	withNow(t, "2026-11-20T07:00:00Z")

	old := s.ok(s.o, "GET", "/menu?days=7", nil, 200)
	if old["from"] != "2026-11-20" || old["to"] != "2026-11-26" {
		t.Fatalf("без from — с сегодня, как раньше: %v – %v", old["from"], old["to"])
	}
	m := s.ok(s.o, "GET", "/menu?days=7&from=2026-11-23", nil, 200)
	if m["from"] != "2026-11-23" || m["to"] != "2026-11-29" {
		t.Fatalf("неделя: %v – %v", m["from"], m["to"])
	}
	want := "[2026-11-23 2026-11-24 2026-11-25 2026-11-26 2026-11-27 2026-11-28]"
	if fmt.Sprint(m["new_days"]) != want {
		t.Fatalf("новые дни: %v", m["new_days"])
	}
	for _, d := range objs(m["days"]) {
		sl := slotOf(next, fmt.Sprint(d["date"]))
		if sl == nil {
			continue // воскресенье: ужина нет
		}
		if got := fmt.Sprint(d["dishes"]); got != fmt.Sprintf("[%v]", sl["recipe_name"]) {
			t.Errorf("%v: %v, в плане %v", d["date"], got, sl["recipe_name"])
		}
	}
	if got := s.list(s.o); got != "" {
		t.Errorf("SHOP-48: просмотр написал в список: %q", got)
	}
	body := map[string]any{"days": 7, "from": "2026-11-23", "op_id": "week-1"}
	for i := 0; i < 2; i++ { // повтор после сбоя сети не добавляет второй раз
		if r := s.ok(s.o, "POST", "/menu", body, 200); fmt.Sprint(r["added_days"]) != want {
			t.Fatalf("добавлены: %v", r["added_days"])
		}
	}
	full := s.list(s.o)
	if full == "" {
		t.Fatal("список пуст")
	}

	// Правка распорядка убирает будущие дни; заводятся снова и дальние — список прежний.
	s.must("PUT", fmt.Sprintf("/routines/%.0f", s.routine), map[string]any{"kind": "food", "title": "Ужин", "repeat_kind": "weekdays",
		"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{"19:30"},
		"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": s.dinner, "servings": 2}}})
	if got := s.list(s.o); got != full {
		t.Errorf("после правки распорядка:\n%s\nбыло:\n%s", got, full)
	}

	// Среди недели: прошедшие дни отрезаны, конец — воскресенье.
	withNow(t, "2026-11-25T07:00:00Z")
	m = s.ok(s.o, "GET", "/menu?days=7&from=2026-11-23", nil, 200)
	if m["from"] != "2026-11-25" || m["to"] != "2026-11-29" || fmt.Sprint(m["new_days"]) != "[]" {
		t.Errorf("среда: %v – %v, новые %v", m["from"], m["to"], m["new_days"])
	}
	for _, q := range []string{"from=2027-11-23", "from=завтра"} {
		s.ok(s.o, "GET", "/menu?days=7&"+q, nil, 400)
	}
	s.ok(s.o, "POST", "/menu", map[string]any{"days": 7, "from": "2027-11-23", "op_id": "week-far"}, 400)
}

// SHOP-63: сбор недели не трогает дни до неё: «изменилось» ближнего дня ждёт своего «Взять из меню».
func TestShoppingWeekLeavesEarlierDays(t *testing.T) {
	s := newShop(t, "week-near")
	soup := s.recipe("Soup", "Carrot — 100 г")
	toast := s.recipe("Toast", "Avocado — 1 шт")
	s.meal(1, "Обед", soup, 2)
	s.collect(s.o, 2)
	s.meal(1, "Ужин", toast, 2) // день уже в списке, блюдо новое
	s.meal(4, "Обед", soup, 1)
	m := s.ok(s.o, "GET", "/menu?days=3&from="+s.date(3), nil, 200)
	if fmt.Sprint(m["new_days"]) != fmt.Sprintf("[%s]", s.date(4)) || fmt.Sprint(m["changed_days"]) != "[]" {
		t.Errorf("новые %v, изменились %v", m["new_days"], m["changed_days"])
	}
	s.ok(s.o, "POST", "/menu", map[string]any{"days": 3, "from": s.date(3), "op_id": "near-1"}, 200)
	if got := s.list(s.o); strings.Contains(got, "Avocado") || !strings.Contains(got, "Carrot") {
		t.Errorf("список: %q", got)
	}
}
