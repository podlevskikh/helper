package server

import (
	"fmt"
	"testing"
)

// PL-B22..B25 (CR-09): «Осталось N» у пакета в запасе; 0 — закончилось; не хватает еде — уходит из неё.
func TestReadyPackLeft(t *testing.T) {
	s := newTwice(t, "rleft")
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	pack := s.addPack(soup, "freezer", map[string]any{"servings_half": 6})
	left := func(n int) map[string]any {
		return s.api(s.o, "POST", fmt.Sprintf("/stock/%d/left", pack), map[string]any{"servings_half": n})
	}
	if r := left(4); r["_code"] != 404 || r["code"] != "prep_link_off" {
		t.Errorf("без пачки: %v", r)
	}
	s.prepLink()
	if r := left(8); r["code"] != "bad_left" {
		t.Errorf("больше, чем было: %v", r)
	}
	if r := left(4); r["_code"] != 200 || r["servings"] != 2.0 || r["left_meal"] != false {
		t.Errorf("осталось 2: %v", r)
	}
	if p := s.packByID(pack); p["servings"] != 2.0 {
		t.Errorf("пакет: %v", p)
	}
	if r := left(4); r["_code"] != 200 {
		t.Errorf("повтор: %v", r)
	}
	// Отдан ужину на 2 порции; осталось 1 — уходит из еды, там снова курица, строка ready_gone.
	wed := s.meal(2, "Ужин", chicken, 2)
	if r := s.put(s.o, pack, wed.ID, chicken); r["_code"] != 200 {
		t.Fatalf("в еду: %v", r)
	}
	s.wantDishes("ужин ср с супом", wed.ID, "Суп")
	if r := left(2); r["left_meal"] != true || r["state"] != "in_stock" {
		t.Errorf("не хватает: %v", r)
	}
	s.wantDishes("ужин ср снова", wed.ID, "Курица")
	if n := s.notes(); n != "ready_gone;" {
		t.Errorf("строки: %q", n)
	}
	if r := left(0); r["state"] != "eaten" {
		t.Errorf("закончилось: %v", r)
	}
	if p := s.packByID(pack); p != nil {
		t.Errorf("закончился, а в запасе: %v", p)
	}
}
