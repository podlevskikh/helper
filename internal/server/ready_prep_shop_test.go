package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// shopLines — «продукт количество [отдел]» списка покупок.
func (s *twice) shopLines() string {
	s.t.Helper()
	out := []string{}
	r := s.do(req{method: "GET", path: shopAPI, token: s.o.Token, org: s.o.Org})
	var v map[string]any
	_ = json.Unmarshal(r.Body.Bytes(), &v)
	for _, it := range objs(v["items"]) {
		out = append(out, strings.TrimSpace(fmt.Sprint(it["item"], " ", it["quantity"], " [", it["department"], "]")))
	}
	return strings.Join(out, "; ")
}

func (s *twice) takeMenu(days int) {
	s.t.Helper()
	r := s.do(req{method: "POST", path: shopAPI + "/menu", token: s.o.Token, org: s.o.Org, body: map[string]any{"days": days, "op_id": uniq()}})
	if r.Code != 200 {
		s.t.Fatalf("взять из меню: %d %s", r.Code, r.Body.String())
	}
}

// PL-B65..B67 (CR-18): продукты готовки впрок — в своих отделах, соус один раз, повторный «Взять из меню» не задваивает,
// еда из готового продуктов не даёт.
func TestReadyPrepShopping(t *testing.T) {
	s := newTwice(t, "rprepshop")
	sauce := s.keeps(s.recipe("Томатный соус", "Помидоры — 200 г"), 3, 3, true)
	pasta := s.recipe("Паста", "Макароны — 100 г")
	s.prepRoutine(4)
	sun := s.prepID("2026-11-19")
	tue := s.mealAt(4, "Ужин", "19:00", sauce, 2)
	s.db.Exec("INSERT INTO meal_recipes (schedule_task_id, recipe_id) VALUES (?, ?)", tue.ID, pasta)
	// Сначала соус варят к ужину пт (2 порции) — «Взять из меню»; потом его переносят в готовку впрок чт.
	s.takeMenu(7)
	if l := s.shopLines(); !strings.Contains(l, "Помидоры 400 г") {
		t.Fatalf("до готовки впрок: %s", l)
	}
	if r := s.addCook(s.o, sun, map[string]any{"recipe_id": sauce, "eat_task_ids": []uint{tue.ID}, "packs": 1, "pack_servings": 2}); r["_code"] != 200 {
		t.Fatalf("соус: %v", r)
	}
	s.prepLink()
	s.takeMenu(7)
	first := s.shopLines()
	if !strings.Contains(first, "Помидоры 800 г") || strings.Count(first, "Помидоры") != 1 || strings.Count(first, "Макароны") != 1 || strings.Contains(first, "впрок") {
		t.Errorf("список: %s", first)
	}
	s.takeMenu(7)
	if again := s.shopLines(); again != first {
		t.Errorf("повторный «Взять из меню»: было %s, стало %s", first, again)
	}
	t.Log(first)
}
