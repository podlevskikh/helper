package server

import (
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// П-3: в доме пачки блюдо «только к столу» (keeps_days = 0) в готовку впрок не берут — 400 table_only; без флага и
// с неизвестным сроком (nil) — как раньше (сверка в симуляторе 18.12: Болоньезе легла в холодильник готовкой впрок).
func TestReadyPrepCookTableOnly(t *testing.T) {
	s := &wp{twice: newTwice(t, "rtableonly")}
	pasta := s.recipe("Паста", "Макароны — 100 г")
	soup := s.recipe("Суп", "Морковь — 100 г")
	stew := s.recipe("Рагу", "Говядина — 200 г")
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{uint(pasta), uint(soup)}).Update("keeps_days", 0)
	s.db.Model(&models.Recipe{}).Where("id = ?", uint(stew)).Update("keeps_days", nil)
	s.prepRoutine(5)
	fri := s.prepID("2026-11-20")
	if r := s.addCook(s.o, fri, map[string]any{"recipe_id": pasta, "packs": 1, "pack_servings": 1, "place": "fridge"}); r["_code"] != 200 {
		t.Fatalf("без флага «к столу» добавлялось как раньше: %v", r)
	}
	s.prepLink()
	if r := s.addCook(s.o, fri, map[string]any{"recipe_id": soup, "packs": 1, "pack_servings": 1, "place": "fridge"}); r["_code"] != 400 || r["code"] != "table_only" {
		t.Errorf("с флагом «к столу» в готовку впрок: %v", r)
	}
	if r := s.addCook(s.o, fri, map[string]any{"recipe_id": stew, "packs": 1, "pack_servings": 1}); r["_code"] != 200 {
		t.Errorf("с флагом срок неизвестен — можно: %v", r)
	}
}
