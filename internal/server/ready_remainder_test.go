package server

import (
	"fmt"
	"testing"
)

// PL-B26..B29 (NEW-03): остаток готовки = вышло − съеденные части; «Осталось N» с id отметки.
func TestReadyCookRemainder(t *testing.T) {
	s := newTwice(t, "rrest")
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.meal(0, "Обед", soup, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	s.set(mon.ID, soup, wed.ID)
	cook := s.cookOfTask(mon.ID, soup)
	if _, ok := s.must("GET", "/stock", nil)["cooks"]; ok {
		t.Errorf("без пачки — без готовок")
	}
	s.prepLink()
	if l := objs(s.must("GET", "/stock", nil)["cooks"]); len(l) != 0 {
		t.Errorf("до обеда остатка нет: %v", l)
	}
	withNow(t, "2026-11-16T12:00:00Z") // 14:00, обед прошёл (П-4)
	l := objs(s.must("GET", "/stock", nil)["cooks"])
	if len(l) != 1 || l[0]["left"] != 2.0 || l[0]["total"] != 4.0 || l[0]["eat_by"] != "2026-11-19" {
		t.Fatalf("остаток: %v", l)
	}
	if m := objs(l[0]["meals"]); len(m) != 2 || m[0]["eaten"] != true || m[0]["own"] != true || m[1]["eaten"] != false || m[1]["task_id"] != float64(wed.ID) {
		t.Errorf("еды: %v", m)
	}
	path := fmt.Sprintf("/cooks/%d/left", cook)
	if r := s.must("POST", path, map[string]any{"servings": 1, "mark_id": "m1"}); r["left"] != 1.0 || r["yield"] != 3.0 {
		t.Errorf("осталось 1: %v", r)
	}
	if b := s.batch(wed.ID); b == nil || b["eat_servings"] != 1.0 {
		t.Errorf("ужину ср — 1: %v", b)
	}
	if r := s.must("POST", path, map[string]any{"servings": 1, "mark_id": "m1"}); r["yield"] != 3.0 {
		t.Errorf("повтор отметки: %v", r)
	}
	// Осталось больше, чем ждут еды: лишнее — в холодильник без еды.
	r := s.must("POST", path, map[string]any{"servings": 3, "mark_id": "m2"})
	if r["extra_pack_id"] == nil || r["yield"] != 5.0 {
		t.Fatalf("осталось 3: %v", r)
	}
	if p := s.packByID(uint(r["extra_pack_id"].(float64))); p == nil || p["place"] != "fridge" || p["servings"] != 2.0 {
		t.Errorf("лишнее: %v", p)
	}
	if l := objs(s.must("GET", "/stock", nil)["cooks"]); len(l) != 1 || l[0]["left"] != 1.0 {
		t.Errorf("остаток после: %v", l)
	}
}
