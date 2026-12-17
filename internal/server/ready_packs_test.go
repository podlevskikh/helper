package server

import (
	"fmt"
	"testing"
)

// PL-B11..B13 (NEW-04): заготовки в морозилку из любой готовки — сколько и по сколько; приготовили — в «Запасе».
func TestReadyCookPacks(t *testing.T) {
	s := newTwice(t, "rpacks")
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	rice := s.keeps(s.recipe("Рис", "Рис — 80 г"), 3, 0, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.meal(0, "Обед", soup, 2)
	monRice := s.meal(0, "Ужин", rice, 2)
	wed := s.meal(2, "Обед", chicken, 2)
	body := func(recipe uint, eats []uint, packs int) map[string]any {
		return map[string]any{"recipe_id": recipe, "eat_task_ids": eats, "packs": packs}
	}
	if r := s.api(s.o, "PUT", fmt.Sprintf("/tasks/%d/batch", mon.ID), body(soup, []uint{wed.ID}, 2)); r["code"] != "bad_parts" {
		t.Errorf("без пачки заготовок нет: %v", r)
	}
	s.prepLink()
	if r := s.api(s.o, "PUT", fmt.Sprintf("/tasks/%d/batch", monRice.ID), body(rice, []uint{}, 1)); r["code"] != "table_only" {
		t.Errorf("рис «к столу» в морозилку: %v", r)
	}
	r := s.must("PUT", fmt.Sprintf("/tasks/%d/batch", mon.ID), body(soup, []uint{wed.ID}, 2))
	list := objs(r["batches"])
	if len(list) != 3 || list[0]["total"] != 8.0 {
		t.Fatalf("суп на 8: сейчас, среда и 2 заготовки: %v", list)
	}
	packs := 0
	for _, b := range list {
		if b["eat_task_id"] == 0.0 && b["place"] == "freezer" && b["eat_servings"] == 2.0 {
			packs++
		}
	}
	if packs != 2 {
		t.Errorf("заготовки по порции одной еды: %v", list)
	}
	// Ещё раз с другим числом — заготовки заменяются; без packs — остаются.
	s.must("PUT", fmt.Sprintf("/tasks/%d/batch", mon.ID), map[string]any{"recipe_id": soup, "eat_task_ids": []uint{wed.ID}, "packs": 1, "pack_servings_half": 8})
	s.must("PUT", fmt.Sprintf("/tasks/%d/batch", mon.ID), map[string]any{"recipe_id": soup, "eat_task_ids": []uint{wed.ID}})
	if list := objs(s.task(mon.ID)["batches"]); len(list) != 2 || list[0]["total"] != 8.0 {
		t.Errorf("одна заготовка на 4: %v", list)
	}
	s.complete(mon.ID, true)
	var got string
	for _, p := range s.stock() {
		got += fmt.Sprint(p["place"], " ", p["servings"], " ", p["best_before"], "; ")
	}
	if got != "freezer 4 2027-02-16; " {
		t.Errorf("в «Запасе»: %q", got)
	}
}
