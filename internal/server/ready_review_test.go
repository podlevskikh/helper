package server

import (
	"fmt"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// Находки ревью части A (PL-B45..B50).
func TestReadyReviewFixes(t *testing.T) {
	s := newTwice(t, "rrev")
	s.prepLink()
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.meal(0, "Обед", soup, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	s.set(mon.ID, soup, wed.ID)
	cook := s.cookOfTask(mon.ID, soup)
	path := fmt.Sprintf("/cooks/%d/left", cook)
	withNow(t, "2026-11-16T12:00:00Z")
	// PL-B46: «Осталось» без id отметки — 400, повтор не плодит лишнее.
	if r := s.api(s.o, "POST", path, map[string]any{"servings": 3}); r["code"] != "bad_left" {
		t.Errorf("без mark_id: %v", r)
	}
	r := s.must("POST", path, map[string]any{"servings": 3, "mark_id": "a"})
	pack := uint(r["extra_pack_id"].(float64))
	left := func() any {
		for _, c := range objs(s.must("GET", "/stock", nil)["cooks"]) {
			if c["cook_id"] == float64(cook) {
				return c["left"]
			}
		}
		return 0.0
	}
	if l := left(); l != 2.0 {
		t.Fatalf("остаток после «осталось 3»: %v", l)
	}
	// PL-B50: часть заготовки съели («осталось ½» из 1) — остаток готовки не растёт.
	if r := s.must("POST", fmt.Sprintf("/stock/%d/left", pack), map[string]any{"servings_half": 1}); r["servings"] != 0.5 {
		t.Fatalf("осталось ½: %v", r)
	}
	if l := left(); l != 2.0 {
		t.Errorf("остаток после частичного «осталось»: %v", l)
	}
	// PL-B47: выброшенная заготовка готовки остаток не поднимает.
	s.must("POST", fmt.Sprintf("/stock/%d/close", pack), map[string]any{"state": "discarded"})
	if l := left(); l != 2.0 {
		t.Errorf("остаток после «выбросили»: %v", l)
	}
	// PL-B48: помощница не снимает пакет с еды «осталось 0» (это правка меню); просроченный «0» — expired.
	p2 := s.addPack(soup, "freezer", map[string]any{"servings_half": 2})
	thu := s.meal(3, "Ужин", chicken, 2)
	if r := s.put(s.o, p2, thu.ID, chicken); r["_code"] != 200 {
		t.Fatalf("в еду: %v", r)
	}
	if r := s.api(s.h, "POST", fmt.Sprintf("/stock/%d/left", p2), map[string]any{"servings_half": 0}); r["code"] != "pack_in_meal" {
		t.Errorf("помощница снимает с еды: %v", r)
	}
	old := s.addPack(soup, "fridge", map[string]any{"servings_half": 2})
	s.db.Model(&models.Batch{}).Where("id = ?", old).Update("best_before", time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	if r := s.api(s.o, "POST", fmt.Sprintf("/stock/%d/left", old), map[string]any{"servings_half": 0}); r["code"] != "expired" {
		t.Errorf("просроченный «0»: %v", r)
	}
	// PL-B45: обе еды прошли и отмечены (done) — остатка нет, ср не пропадает из еды.
	withNow(t, "2026-11-19T07:00:00Z")
	if l := left(); l != 0.0 {
		t.Errorf("после всех еды остаток: %v", l)
	}
}
