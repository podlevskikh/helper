package server

import (
	"fmt"
	"testing"
)

func (s *twice) cookView(task uint) map[string]any {
	s.t.Helper()
	l := objs(s.task(task)["cooks"])
	if len(l) == 0 {
		return nil
	}
	return l[0]
}

// PL-B55..B60: cook_id у каждой готовки, итог «Вышло N», «Вернуть» ответ и «Выбросить».
func TestReadyYieldUndo(t *testing.T) {
	s := newTwice(t, "rundo")
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	rice := s.keeps(s.recipe("Рис", "Рис — 80 г"), 3, 0, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.meal(0, "Ужин", soup, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	s.set(mon.ID, soup, wed.ID)
	cook := s.cookOfTask(mon.ID, soup)
	ricy := s.meal(1, "Обед", rice, 2)
	rc := s.cookOfTask2(ricy.ID, rice)
	if v := s.cookView(mon.ID); v != nil {
		t.Errorf("без флага готовок в задаче нет: %v", v)
	}
	s.prepLink()

	// PL-B55: cook_id и у готовки с частями, и у простой (без частей).
	if v := s.cookView(mon.ID); v == nil || v["cook_id"] != float64(cook) || v["outcome"] != nil {
		t.Fatalf("готовка с частью: %v", v)
	}
	if v := s.cookView(ricy.ID); v == nil || v["cook_id"] != float64(rc) {
		t.Fatalf("простая готовка: %v", v)
	}

	// PL-B56: «Вышло 6» → 2 сейчас, 2 → ужин ср, 2 в морозилку.
	path := fmt.Sprintf("/cooks/%d/yield", cook)
	if r := s.must("POST", path, map[string]any{"servings": 6, "extra_to": "freezer"}); r["extra_to"] != "freezer" {
		t.Fatalf("вышло больше: %v", r)
	}
	v := s.cookView(mon.ID)
	out, _ := v["outcome"].(map[string]any)
	parts := objs(out["parts"])
	if out == nil || out["now"] != 2.0 || out["to"] != "freezer" || out["extra"] != 2.0 || v["can_undo"] != true || len(parts) != 2 ||
		parts[0]["kind"] != "meal" || parts[0]["task_id"] != float64(wed.ID) || parts[0]["date"] != "2026-11-18" || parts[0]["meal"] != "Ужин" ||
		parts[1]["kind"] != "freezer" || parts[1]["extra"] != true {
		t.Fatalf("итог: %v", v)
	}
	packs := len(s.stock())

	// PL-B57: «Вернуть» — заготовка из лишнего уходит, yield снят, часть ср как была.
	r := s.must("POST", path+"/undo", nil)
	if r["yield"] != nil || r["outcome"] != nil || r["total"] != 4.0 || r["can_undo"] != nil {
		t.Fatalf("вернуть: %v", r)
	}
	if n := len(s.stock()); n != packs-1 {
		t.Errorf("заготовка лишнего осталась: было %d, стало %d", packs, n)
	}
	if b := s.batch(wed.ID); b == nil || b["eat_servings"] != 2.0 {
		t.Errorf("часть ср: %v", b)
	}
	if n := s.notes(); n != "" {
		t.Errorf("строки ответа остались: %q", n)
	}
	if r := s.api(s.o, "POST", path+"/undo", nil); r["_code"] != 409 || r["code"] != "undo_unsafe" {
		t.Errorf("второй раз: %v", r)
	}

	// PL-B58: «Вышло меньше» → «Вернуть» — порции ср назад.
	s.must("POST", path, map[string]any{"servings": 3})
	if b := s.batch(wed.ID); b == nil || b["eat_servings"] != 1.0 {
		t.Fatalf("меньше: %v", b)
	}
	if r := s.must("POST", path+"/undo", nil); r["state"] != "cooked" {
		t.Errorf("состояние после «Вернуть»: %v", r)
	}
	if b := s.batch(wed.ID); b == nil || b["eat_servings"] != 2.0 {
		t.Errorf("ср после «Вернуть»: %v", b)
	}

	// PL-B59: после ответа ужин ср съели — «Вернуть» нельзя (409, кнопки нет).
	s.must("POST", path, map[string]any{"servings": 3})
	s.complete(wed.ID, true)
	if r := s.api(s.o, "POST", path+"/undo", nil); r["_code"] != 409 || r["code"] != "undo_unsafe" {
		t.Errorf("еда отмечена: %v", r)
	}

	// PL-B60: «Выбросить» детскую порцию → «Вернуть»: снова в запасе; второй раз — 409.
	pack := s.addPack(soup, "fridge", map[string]any{"before_salt": true})
	s.must("POST", fmt.Sprintf("/stock/%d/close", pack), map[string]any{"state": "discarded"})
	if r := s.must("POST", fmt.Sprintf("/stock/%d/reopen", pack), nil); r["state"] != "in_stock" {
		t.Errorf("вернуть порцию: %v", r)
	}
	if r := s.api(s.o, "POST", fmt.Sprintf("/stock/%d/reopen", pack), nil); r["_code"] != 409 || r["code"] != "not_discarded" {
		t.Errorf("не выброшена: %v", r)
	}
}
