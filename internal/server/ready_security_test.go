package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// PL-B82..B86 (ревью безопасности): помощница лишнее в еду не ставит; «Вернуть» выброшенное — сутки; строки — ведущей.
func TestSecurityHelperExtra(t *testing.T) {
	s := newTwice(t, "secextra")
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	withNow(t, "2026-11-16T12:00:00Z") // 14:00, обед и ужин в 13:00 уже прошли
	mon := s.meal(0, "Ужин", soup, 2)
	tue := s.meal(1, "Обед", chicken, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	lunch := s.meal(0, "Обед", soup, 2)
	thu := s.meal(3, "Ужин", chicken, 2)
	s.db.Model(&models.ScheduleTask{}).Where("id IN ?", []uint{mon.ID, tue.ID, wed.ID, lunch.ID, thu.ID}).
		Update("assigned_to_user_id", s.h.UserID)
	s.set(mon.ID, soup, wed.ID)
	s.set(lunch.ID, soup, thu.ID)
	cook, cook2 := s.cookOfTask(mon.ID, soup), s.cookOfTask(lunch.ID, soup)
	s.prepLink()
	path := fmt.Sprintf("/cooks/%d/yield", cook)

	// PL-B82: шторка помощницы — без еды: холодильник, морозилка, выбросить.
	v := s.api(s.h, "GET", path, nil)
	opts := objs(v["options"])
	if v["_code"] != 200 || v["preselected"] != "fridge" || len(opts) != 3 || opts[0]["kind"] != "fridge" || opts[0]["task_id"] != nil ||
		opts[1]["kind"] != "freezer" || opts[2]["kind"] != "discard" {
		t.Fatalf("шторка помощницы: %v", v)
	}
	// «Съесть завтра» с task_id от помощницы — заготовка в холодильнике без еды, обед вт не тронут.
	r := s.api(s.h, "POST", path, map[string]any{"servings": 6, "extra_to": "tomorrow", "task_id": tue.ID})
	if r["_code"] != 200 || r["extra"] != 2.0 || r["extra_to"] != "fridge" || r["extra_meal"] != nil {
		t.Fatalf("помощница, вышло больше: %v", r)
	}
	s.wantDishes("обед вт тот же", tue.ID, "Курица")
	var packs []models.Batch
	s.db.Where("cook_id = ? AND best_before IS NOT NULL AND state = ?", cook, models.BatchInStock).Find(&packs)
	if len(packs) != 1 || packs[0].Place != models.PlaceFridge || packs[0].Servings != 4 || packs[0].EatTaskID != 0 {
		t.Errorf("лишнее помощницы: %+v", packs)
	}
	if n := s.notes(); n != "ready_more;" {
		t.Errorf("строка ведущей: %q", n)
	}
	// «Вернуть» снимает и эту заготовку.
	s.must("POST", path+"/undo", nil)
	var n int64
	s.db.Model(&models.Batch{}).Where("cook_id = ? AND best_before IS NOT NULL AND state = ?", cook, models.BatchInStock).Count(&n)
	if n != 0 {
		t.Errorf("после «Вернуть» заготовка осталась: %d", n)
	}

	// PL-B83: «Осталось» от помощницы: меньше — снимаем с еды (факт), больше — в холодильник без еды.
	left := fmt.Sprintf("/cooks/%d/left", cook2)
	if r := s.api(s.h, "POST", left, map[string]any{"servings": 1, "mark_id": "h1"}); r["_code"] != 200 || r["left"] != 1.0 {
		t.Fatalf("осталось 1: %v", r)
	}
	if b := s.batch(thu.ID); b == nil || b["eat_servings"] != 1.0 {
		t.Errorf("ужину чт — 1: %v", b)
	}
	r = s.api(s.h, "POST", left, map[string]any{"servings": 3, "mark_id": "h2"})
	if r["_code"] != 200 || r["extra_pack_id"] == nil {
		t.Fatalf("осталось 3: %v", r)
	}
	if p := s.packByID(uint(r["extra_pack_id"].(float64))); p == nil || p["place"] != "fridge" || p["servings"] != 2.0 {
		t.Errorf("лишнее без еды: %v", p)
	}

	// PL-B84: строки об изменениях готового — только ведущей.
	if r := s.api(s.h, "GET", "/stock", nil); r["_code"] != 200 || r["notes"] != nil || r["cooks"] == nil {
		t.Errorf("запас помощницы: notes=%v cooks=%v", r["notes"], r["cooks"])
	}
	if r := s.must("GET", "/stock", nil); r["notes"] == nil {
		t.Errorf("у ведущей строк нет: %v", r)
	}

	// PL-B85: «Вернуть» выброшенное — в первые сутки; позже 409 undo_unsafe.
	pack := s.addPack(soup, "fridge", nil)
	s.must("POST", fmt.Sprintf("/stock/%d/close", pack), map[string]any{"state": "discarded"})
	if r := s.must("POST", fmt.Sprintf("/stock/%d/reopen", pack), nil); r["state"] != "in_stock" {
		t.Errorf("вернуть сразу: %v", r)
	}
	s.must("POST", fmt.Sprintf("/stock/%d/close", pack), map[string]any{"state": "discarded"})
	withNow(t, "2026-11-17T12:30:00Z")
	if r := s.api(s.o, "POST", fmt.Sprintf("/stock/%d/reopen", pack), nil); r["_code"] != 409 || r["code"] != "undo_unsafe" {
		t.Errorf("через 24,5 ч: %v", r)
	}
	// PL-B86: выброшенное до правки (без discarded_at) не возвращается.
	s.db.Model(&models.Batch{}).Where("id = ?", pack).Update("discarded_at", nil)
	if r := s.api(s.o, "POST", fmt.Sprintf("/stock/%d/reopen", pack), nil); r["_code"] != 409 || r["code"] != "undo_unsafe" {
		t.Errorf("без времени: %v", r)
	}
}
