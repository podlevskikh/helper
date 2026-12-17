package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// PL-B37..B39 (NEW-05): вафли по 3 шт. на порцию: «~12 шт. → …», «Вышло 15 шт.» — лишние в морозилку, «Осталось» в штуках.
func TestReadyPieces(t *testing.T) {
	s := newTwice(t, "rpcs")
	s.prepLink()
	waffles := s.keeps(s.recipe("Вафли", "Мука — 200 г"), 3, 3, true)
	s.db.Model(&models.Recipe{}).Where("id = ?", waffles).Updates(map[string]any{"pieces_per_serving": 3, "kcal": 300})
	oat := s.recipe("Каша", "Овсянка — 50 г")
	mon := s.meal(0, "Завтрак", waffles, 2)
	tue := s.meal(1, "Завтрак", oat, 2)
	s.set(mon.ID, waffles, tue.ID)
	cook := s.cookOfTask(mon.ID, waffles)
	path := fmt.Sprintf("/cooks/%d/yield", cook)
	v := s.must("GET", path, nil)
	split := objs(v["split"])
	if v["planned_pieces"] != 12.0 || v["pieces_per_serving"] != 3.0 || v["kcal_per_piece"] != 100.0 || len(split) != 2 ||
		split[0]["pieces"] != 6.0 || split[1]["task_id"] != float64(tue.ID) || v["preselected"] != "freezer" {
		t.Fatalf("шторка штук: %v", v)
	}
	r := s.must("POST", path, map[string]any{"pieces": 15})
	if r["pieces"] != 15.0 || r["yield"] != 5.0 || r["extra_to"] != "freezer" {
		t.Errorf("вышло 15 шт.: %v", r)
	}
	st := s.stock()
	if len(st) != 1 || st[0]["place"] != "freezer" || st[0]["servings"] != 1.0 {
		t.Fatalf("лишние штуки в морозилке: %v", st)
	}
	if r := s.must("POST", fmt.Sprintf("/stock/%d/left", uint(st[0]["id"].(float64))), map[string]any{"pieces": 1}); r["servings"] != 0.5 {
		t.Errorf("осталась 1 шт.: %v", r)
	}
	if r := s.api(s.o, "POST", fmt.Sprintf("/cooks/%d/left", cook), map[string]any{"pieces": 2}); r["_code"] != 400 && r["_code"] != 200 {
		t.Errorf("осталось штук у готовки: %v", r)
	}
	oatCook := s.cookOfTask2(tue.ID, oat)
	if r := s.api(s.o, "POST", fmt.Sprintf("/cooks/%d/left", oatCook), map[string]any{"pieces": 2}); r["code"] != "bad_left" {
		t.Errorf("не штучное: %v", r)
	}
}
