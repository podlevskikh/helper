package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
)

// Пачка «еда без лишнего», часть A (готовое): кейсы PL-B* в заметке qa-batches.md.

// keeps — сроки рецепта: холодильник fridge дней, «вкусно» keeps дней, морозится.
func (s *twice) keeps(id uint, fridge, keeps int, freezer bool) uint {
	s.t.Helper()
	s.db.Model(&models.Recipe{}).Where("id = ?", id).Updates(map[string]any{"fridge_days": fridge, "keeps_days": keeps,
		"freezer_ok": freezer, "keeps_source": "manual"})
	return id
}

// prepLink — дому включена пачка (на время теста).
func (s *twice) prepLink() {
	s.t.Helper()
	s.t.Cleanup(features.SetPrepLinkHomes(s.o.Org))
}

// places — «дата место» вариантов дней для части рецепта.
func (s *twice) places(task, recipe uint) string {
	s.t.Helper()
	out := ""
	for _, d := range objs(s.must("GET", fmt.Sprintf("/tasks/%d/batch-days?recipe_id=%d", task, recipe), nil)["days"]) {
		out += fmt.Sprint(d["date"], " ", d["place"], "; ")
	}
	return out
}

// PL-B01..B03 (CR-03): окно порции П-1 вместо «на завтра» — только в доме пачки; «к столу» дальше дня не откладываем.
func TestReadyWindow(t *testing.T) {
	s := newTwice(t, "rwin")
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	rice := s.keeps(s.recipe("Рис", "Рис — 80 г"), 3, 0, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.meal(0, "Ужин", soup, 2)
	monRice := s.meal(0, "Обед", rice, 2)
	for d := 1; d <= 4; d++ {
		s.meal(d, "Ужин", chicken, 2)
	}
	// Без пачки — как было: назавтра холодильник, дальше морозилка.
	if got, want := s.places(mon.ID, soup), "2026-11-17 fridge; 2026-11-18 freezer; 2026-11-19 freezer; 2026-11-20 freezer; "; got != want {
		t.Errorf("без пачки: %q", got)
	}
	s.prepLink()
	if got, want := s.places(mon.ID, soup), "2026-11-17 fridge; 2026-11-18 fridge; 2026-11-19 fridge; 2026-11-20 freezer; "; got != want {
		t.Errorf("суп по окну 3 дня: %q", got)
	}
	if got := s.places(monRice.ID, rice); got != "" {
		t.Errorf("рис «к столу» — некуда: %q", got)
	}
	tue := s.meal(1, "Обед", chicken, 2)
	if r := s.api(s.o, "PUT", fmt.Sprintf("/tasks/%d/batch", monRice.ID), map[string]any{"recipe_id": rice, "eat_task_id": tue.ID}); r["code"] != "bad_day" {
		t.Errorf("рис назавтра: %v", r)
	}
	s.set(mon.ID, soup, tue.ID)
	if b := s.batch(tue.ID); b == nil || b["place"] != "fridge" {
		t.Errorf("часть супа: %v", b)
	}
	// Пакет в холодильник — до конца окна рецепта; детский — до завтра.
	if p := s.packByID(s.addPack(soup, "fridge", nil)); p["best_before"] != "2026-11-19" {
		t.Errorf("пакет супа: %v", p["best_before"])
	}
	if p := s.packByID(s.addPack(soup, "fridge", map[string]any{"before_salt": true})); p["best_before"] != "2026-11-17" {
		t.Errorf("детский пакет: %v", p["best_before"])
	}
}

// PL-B04, B05 (CR-03): детскую порцию не съели к 18:00 второго дня — взрослая еда в окне взрослых, иначе «Выбросить».
func TestReadyKidOffer(t *testing.T) {
	s := newTwice(t, "rkid")
	s.prepLink()
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	rice := s.keeps(s.recipe("Рис", "Рис — 80 г"), 3, 0, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	kidSoup := s.addPack(soup, "fridge", map[string]any{"before_salt": true})
	kidRice := s.addPack(rice, "fridge", map[string]any{"before_salt": true})
	wed := s.meal(2, "Ужин", chicken, 2)
	if p := s.packByID(kidSoup); p["offer"] != nil {
		t.Errorf("в первый день предложения нет: %v", p)
	}
	withNow(t, "2026-11-17T16:30:00Z") // вт 18:30 в Никосии
	p := s.packByID(kidSoup)
	if p["offer"] != "to_adult" || p["offer_meal"] == nil || p["offer_meal"].(map[string]any)["task_id"] != float64(wed.ID) {
		t.Fatalf("суп малыша → ужин ср: %v", p)
	}
	if p := s.packByID(kidRice); p["offer"] != "discard" || p["offer_meal"] != nil {
		t.Errorf("рис малыша — только выбросить: %v", p)
	}
	if r := s.put(s.o, kidSoup, wed.ID, 0); r["_code"] != 200 {
		t.Fatalf("во взрослую еду после срока детской: %v", r)
	}
	s.wantDishes("ужин ср", wed.ID, "Курица, Суп") // типа блюда нет — суп добавился
	if r := s.api(s.o, "POST", fmt.Sprintf("/stock/%d/close", kidRice), map[string]any{"state": "discarded"}); r["_code"] != 200 {
		t.Errorf("выбросить: %v", r)
	}
	var n int64
	s.db.Model(&models.AppEvent{}).Where("organization_id = ? AND name = ? AND props LIKE ?", s.o.Org, "ready_discarded", "%kid_window%").Count(&n)
	if n != 1 {
		t.Errorf("ready_discarded kid_window: %d", n)
	}
}
