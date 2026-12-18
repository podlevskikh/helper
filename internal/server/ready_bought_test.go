package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// boughtNote — строка ready_bought в «Запасе» (nil — нет).
func (s *twice) boughtNote() map[string]any {
	s.t.Helper()
	for _, n := range objs(s.must("GET", "/stock", nil)["notes"]) {
		if n["code"] == "ready_bought" {
			return n
		}
	}
	return nil
}

// buy — отметить пункт списка купленным.
func (s *twice) buy(name string) {
	s.t.Helper()
	it := s.item(name)
	if it == nil {
		s.t.Fatalf("нет пункта %q: %s", name, s.list(s.o))
	}
	s.expect("купили "+name, s.tick(s.h, it["id"].(float64), true), 200)
}

// PL-B95..B98 (NEW-08, плашка A3): «Подобрать другое», а продукты уже куплены — «Сливки и тыква для супа уже куплены.
// Приготовьте суп до сб», «Сварить в …» и «Понятно»; ничего не купили — плашки нет.
func TestReadyNotDoneBought(t *testing.T) {
	s := newTwice(t, "rbought")
	soup := s.keeps(s.recipe("Суп", "Сливки — 200 мл\nТыква — 500 г\nМакароны — 100 г"), 3, 3, true)
	borsch := s.keeps(s.recipe("Борщ", "Свёкла — 300 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	main := models.DishType{OrganizationID: s.o.Org, Name: "Основное"}
	s.db.Create(&main)
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{soup, borsch, chicken}).Update("dish_type_id", main.ID)
	mon := s.meal(0, "Ужин", soup, 2)
	tue := s.meal(1, "Ужин", soup, 2)
	wed := s.meal(2, "Обед", chicken, 2)
	thu := s.meal(3, "Обед", chicken, 2)
	fri := s.meal(4, "Обед", chicken, 2)
	sat := s.meal(5, "Ужин", borsch, 2)
	sun := s.meal(6, "Обед", chicken, 2)
	s.setParts(mon.ID, soup, wed.ID, thu.ID)
	s.setParts(tue.ID, soup, fri.ID)
	s.setParts(sat.ID, borsch, sun.ID)
	s.collect(s.o, 7)
	s.buy("Сливки")
	s.buy("Тыква")
	s.prepLink()
	c1, c2, c3 := s.cookOfTask(mon.ID, soup), s.cookOfTask(tue.ID, soup), s.cookOfTask(sat.ID, borsch)

	// PL-B95: «Подобрать другое» — сливки (5 дней) и тыква (7) куплены сегодня, пн 16.11: приготовить до сб 21.11,
	// «Сварить в ср» вместо курицы. Макароны не скоропорт (и не куплены) — их нет.
	s.must("POST", fmt.Sprintf("/cooks/%d/not-done", c1), nil)
	r := s.must("POST", fmt.Sprintf("/cooks/%d/not-done/choice", c1), map[string]any{"choice": "other"})
	b, _ := r["bought"].(map[string]any)
	if b == nil || fmt.Sprint(b["products"]) != "[Сливки Тыква]" || b["until"] != "2026-11-21" {
		t.Fatalf("уже куплены: %v", r)
	}
	if rd, _ := b["redo"].(map[string]any); rd == nil || rd["task_id"] != float64(wed.ID) || rd["replaces"] != "Курица" {
		t.Errorf("сварить в: %v", b["redo"])
	}
	n := s.boughtNote()
	if n == nil || n["cook_id"] != float64(c1) || n["task_id"] != float64(wed.ID) {
		t.Fatalf("строка: %v", n)
	}
	if p := n["params"].(map[string]any); p["recipe"] != "Суп" || p["until"] != "2026-11-21" || fmt.Sprint(p["products"]) != "[Сливки Тыква]" {
		t.Errorf("параметры: %v", p)
	}
	s.wantDishes("ср — снова курица", wed.ID, "Курица")
	before := s.list(s.o)

	// PL-B96: помощник ответить на плашку не может; «Сварить в ср» — суп в ср вместо курицы, плашка ушла, покупки те же.
	if r := s.api(s.h, "POST", fmt.Sprintf("/cooks/%d/not-done/choice", c1), map[string]any{"choice": "redo"}); r["_code"] != 403 {
		t.Errorf("помощник: %v", r)
	}
	if r := s.api(s.o, "POST", fmt.Sprintf("/cooks/%d/not-done/choice", c1), map[string]any{"choice": "redo", "task_id": mon.ID}); r["_code"] != 400 || r["code"] != "bad_choice" {
		t.Errorf("еда, где суп уже есть: %v", r)
	}
	r = s.must("POST", fmt.Sprintf("/cooks/%d/not-done/choice", c1), map[string]any{"choice": "redo"})
	if rd, _ := r["redo"].(map[string]any); rd == nil || rd["task_id"] != float64(wed.ID) {
		t.Errorf("ответ «Сварить в»: %v", r)
	}
	s.wantDishes("ср — суп", wed.ID, "Суп")
	if n := s.boughtNote(); n != nil {
		t.Errorf("плашка осталась: %v", n)
	}
	if got := s.list(s.o); got != before {
		t.Errorf("покупки: %q, были %q", got, before)
	}
	if r := s.api(s.o, "POST", fmt.Sprintf("/cooks/%d/not-done/choice", c1), map[string]any{"choice": "ok"}); r["_code"] != 404 {
		t.Errorf("повтор (готовка отменена, плашки нет): %v", r)
	}

	// PL-B97: вторая готовка супа — те же купленные продукты; «Понятно» убирает плашку, меню не меняется.
	s.must("POST", fmt.Sprintf("/cooks/%d/not-done", c2), nil)
	s.must("POST", fmt.Sprintf("/cooks/%d/not-done/choice", c2), map[string]any{"choice": "other"})
	if n := s.boughtNote(); n == nil || n["task_id"] != float64(thu.ID) {
		t.Fatalf("вторая плашка (чт: в пн, вт и ср суп уже есть): %v", n)
	}
	s.must("POST", fmt.Sprintf("/cooks/%d/not-done/choice", c2), map[string]any{"choice": "ok"})
	if n := s.boughtNote(); n != nil {
		t.Errorf("«Понятно»: %v", n)
	}
	s.wantDishes("чт — курица", thu.ID, "Курица")

	// PL-B98: борщ — свёклу не купили: плашки нет.
	s.must("POST", fmt.Sprintf("/cooks/%d/not-done", c3), nil)
	if r := s.must("POST", fmt.Sprintf("/cooks/%d/not-done/choice", c3), map[string]any{"choice": "other"}); r["bought"] != nil {
		t.Errorf("ничего не купили: %v", r)
	}
	if n := s.notes(); n != "" {
		t.Errorf("строки: %q", n)
	}
}
