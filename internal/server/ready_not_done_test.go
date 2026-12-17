package server

import (
	"fmt"
	"testing"
)

// PL-B68..B72 (NEW-08): «Не сделано» у готовки — ждущие еды, «Снять отметку», «Сварить в …», «Подобрать другое».
func TestReadyNotDone(t *testing.T) {
	s := newTwice(t, "rnotdone")
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.meal(0, "Ужин", soup, 2)
	wed := s.meal(2, "Обед", chicken, 2)
	thu := s.meal(3, "Обед", chicken, 2)
	if r := s.setParts(mon.ID, soup, wed.ID, thu.ID); r["_code"] != 200 {
		t.Fatalf("части: %v", r)
	}
	cook := s.cookOfTask(mon.ID, soup)
	path := fmt.Sprintf("/cooks/%d/not-done", cook)
	if r := s.api(s.o, "POST", path, nil); r["_code"] != 404 || r["code"] != "prep_link_off" {
		t.Errorf("без флага: %v", r)
	}
	s.prepLink()

	// PL-B68: отметили — обед ср и чт без супа, вариант «Сварить в ср на 2 обеда» (4 порции); части пока на месте.
	r := s.must("POST", path, nil)
	meals := objs(r["meals"])
	redo, _ := r["redo"].(map[string]any)
	if len(meals) != 2 || meals[0]["task_id"] != float64(wed.ID) || redo == nil || redo["task_id"] != float64(wed.ID) || redo["servings"] != 4.0 {
		t.Fatalf("не сделано: %v", r)
	}
	if n := s.notes(); n != "ready_not_done;" {
		t.Errorf("строка: %q", n)
	}
	if v := s.cookView(mon.ID); v == nil || v["not_done"] != true {
		t.Errorf("отметка в задаче: %v", v)
	}
	// PL-B69: «Снять отметку» — всё как было.
	if r := s.must("DELETE", path, nil); r["not_done"] != nil {
		t.Errorf("снять: %v", r)
	}
	if b := s.batch(thu.ID); b == nil || b["eat_servings"] != 2.0 || b["cook_task_id"] != float64(mon.ID) {
		t.Errorf("часть чт: %v", b)
	}
	if n := s.notes(); n != "" {
		t.Errorf("строка осталась: %q", n)
	}
	if r := s.api(s.o, "DELETE", path, nil); r["_code"] != 409 || r["code"] != "not_marked" {
		t.Errorf("снять второй раз: %v", r)
	}

	// PL-B70: помощник выбрать вариант не может.
	s.must("POST", path, nil)
	if r := s.api(s.h, "POST", path+"/choice", map[string]any{"choice": "redo"}); r["_code"] != 403 {
		t.Errorf("помощник: %v", r)
	}
	// PL-B71: «Сварить в ср на 2 обеда» — суп варят в ср на 4, чт получает часть из ср.
	if r := s.must("POST", path+"/choice", map[string]any{"choice": "redo"}); r["_code"] != 200 {
		t.Fatalf("сварить в ср: %v", r)
	}
	s.wantDishes("обед ср — суп", wed.ID, "Суп")
	if b := s.batch(thu.ID); b == nil || b["cook_task_id"] != float64(wed.ID) || b["eat_servings"] != 2.0 {
		t.Errorf("чт из ср: %v", b)
	}
	if b := s.batch(wed.ID); b == nil || b["total"] != 4.0 {
		t.Errorf("ср на 4: %v", b)
	}
	if n := s.notes(); n != "" {
		t.Errorf("строки после выбора: %q", n)
	}

	// PL-B72: «Подобрать другое» — в пт снова курица.
	tue := s.meal(1, "Ужин", soup, 2)
	fri := s.meal(4, "Обед", chicken, 2)
	s.setParts(tue.ID, soup, fri.ID)
	c2 := s.cookOfTask(tue.ID, soup)
	s.must("POST", fmt.Sprintf("/cooks/%d/not-done", c2), nil)
	if r := s.must("POST", fmt.Sprintf("/cooks/%d/not-done/choice", c2), map[string]any{"choice": "other"}); r["_code"] != 200 {
		t.Fatalf("другое: %v", r)
	}
	s.wantDishes("обед пт — снова курица", fri.ID, "Курица")
}
