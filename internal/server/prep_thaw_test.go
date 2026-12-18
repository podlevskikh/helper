package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// TestPrepPackThawed — заготовку из дня готовки впрок поставили в еду через день, «Достать заготовку» отметили:
// она в холодильнике, съесть за сутки (макет TH3), как пакет, положенный в запас руками. Раньше сверка частей
// дня заготовки (prepStep) отметку «Достать» не видела: заготовка оставалась в морозилке со сроком в месяцы.
func TestPrepPackThawed(t *testing.T) {
	s := newTwice(t, "prep-thaw")
	soup := s.recipe("Суп с чечевицей", "Чечевица — 100 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	s.freezable(soup)
	s.db.Model(&models.Recipe{}).Where("id = ?", soup).Updates(map[string]any{"freezer_months": 2, "active_min": 25})
	s.prepRoutine(1, 4)
	prep := s.prepID("2026-11-16")
	wed := s.mealAt(2, "Ужин", "18:30", chicken, 1)

	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": soup, "packs": 1, "pack_servings": 1, "place": "freezer"}); r["_code"] != 200 {
		t.Fatalf("суп: %v", r)
	}
	if r := s.api(s.h, "POST", fmt.Sprintf("/prep-cooks/%d/done", s.cookID(prep, "Суп с чечевицей")), map[string]any{}); r["_code"] != 200 {
		t.Fatalf("отметка: %v", r)
	}
	var pack uint
	for _, p := range s.stock() {
		if p["label"] == "Суп с чечевицей" {
			pack = uint(p["id"].(float64))
		}
	}
	if pack == 0 {
		t.Fatal("заготовки нет в запасе")
	}
	if r := s.put(s.o, pack, wed.ID, chicken); r["_code"] != 200 {
		t.Fatalf("в ужин ср: %v", r)
	}
	var th models.ScheduleTask
	s.db.Where("thaw_batch_id = ?", pack).First(&th)
	if th.ID == 0 {
		t.Fatal("нет «Достать заготовку»")
	}
	withNow(t, "2026-11-17T16:30:00Z") // вт, 18:30 по Никосии
	s.complete(th.ID, true)
	p := s.packByID(pack)
	if p["place"] != "fridge" || p["thawed_at"] == nil || p["best_before"] != "2026-11-18" || p["eat_task_id"] != float64(wed.ID) {
		t.Errorf("достали: %v", p)
	}
}
