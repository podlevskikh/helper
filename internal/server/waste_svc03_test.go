package server

import (
	"encoding/json"
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/scheduler"
)

// SVC-03: кейсы WASTE приёмки «еда без лишнего» (PRD-разработка-по-коду.md, раздел 9), которых не было в тестах.
// Дом из newTwice: сегодня пн 16.11.2026, 09:00 в Никосии.

// discarded — события ready_discarded дома: причина → props (последнее с этой причиной).
func (s *twice) discarded() map[string]map[string]any {
	s.t.Helper()
	var rows []models.AppEvent
	s.db.Where("organization_id = ? AND name = ?", s.o.Org, "ready_discarded").Order("id").Find(&rows)
	out := map[string]map[string]any{}
	for _, r := range rows {
		var p map[string]any
		_ = json.Unmarshal([]byte(r.Props), &p)
		out[fmt.Sprint(p["reason"])] = p
	}
	return out
}

// notifications — уведомления дома (пуши и строки ленты) с id больше after.
func (s *twice) notifications(after uint) []string {
	s.t.Helper()
	var rows []models.Notification
	s.db.Where("organization_id = ? AND id > ?", s.o.Org, after).Order("id").Find(&rows)
	var out []string
	for _, n := range rows {
		out = append(out, n.Kind)
	}
	return out
}

// WASTE-33: «Вышло больше» у риса (keeps_days = 0) на 2 порции — ни в еду, ни в морозилку, ни в холодильник; вопроса и
// шторки нет (вариантов нет, строк админу нет); в метрике выброшенного +2 порции.
func TestWaste33_RiceMoreGoesNowhere(t *testing.T) {
	s := newTwice(t, "waste33")
	s.prepLink()
	rice := s.keeps(s.recipe("Рис", "Рис — 80 г"), 3, 0, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	lunch := s.meal(0, "Обед", rice, 2)
	tue := s.meal(1, "Обед", chicken, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	cook := s.cookOfTask2(lunch.ID, rice) // 2 порции (4 половинки)
	path := fmt.Sprintf("/cooks/%d/yield", cook)
	if v := s.must("GET", path, nil); v["more"] != false || len(objs(v["options"])) != 0 || v["preselected"] != nil && v["preselected"] != "" {
		t.Fatalf("шторка у риса: %v", v)
	}
	r := s.must("POST", path, map[string]any{"servings": 4})
	if r["extra_to"] != "none" || r["extra_meal"] != nil {
		t.Fatalf("рис больше на 2: %v", r)
	}
	// Шторку нельзя обойти (старый клиент, MCP): «в морозилку», «завтра», «в холодильник» тоже не ставят — у каждой
	// своя готовка риса, иначе второй ответ — повтор первого.
	for _, to := range []string{"freezer", "tomorrow", "fridge"} {
		m := s.meal(0, "Обед", rice, 2)
		p := fmt.Sprintf("/cooks/%d/yield", s.cookOfTask2(m.ID, rice))
		if r := s.api(s.o, "POST", p, map[string]any{"servings": 4, "extra_to": to}); r["_code"] == 200 && r["extra_to"] != "none" {
			t.Errorf("extra_to=%s поставил рис: %v", to, r)
		}
	}
	s.wantDishes("обед вт", tue.ID, "Курица")
	s.wantDishes("ужин ср", wed.ID, "Курица")
	if p := s.stock(); len(p) != 0 {
		t.Errorf("лишний рис в запасе: %v", p)
	}
	if n := s.notes(); n != "" {
		t.Errorf("строки админу (вопрос): %q", n)
	}
	if p := s.discarded()["more_discard"]; p == nil {
		t.Fatalf("нет ready_discarded more_discard: %v", s.discarded())
	}
}

// WASTE-33, метрика: «+2» — те же единицы, что у ночной проверки (fridge_window считает порции: 4 половинки → 2).
// Иначе сумма выброшенного за неделю смешивает половинки и порции. То же у «Выбросить» пачки руками (manual).
func TestWaste33_DiscardedUnitsMatchNightlyCheck(t *testing.T) {
	s := newTwice(t, "waste33u")
	s.prepLink()
	rice := s.keeps(s.recipe("Рис", "Рис — 80 г"), 3, 0, true)
	lunch := s.meal(0, "Обед", rice, 2)
	cook := s.cookOfTask2(lunch.ID, rice)
	s.must("POST", fmt.Sprintf("/cooks/%d/yield", cook), map[string]any{"servings": 4})
	if p := s.discarded()["more_discard"]; p == nil || p["servings"] != 2.0 {
		t.Errorf("more_discard servings = %v, ждали 2 (порции, как fridge_window); props %v", p["servings"], p)
	}
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	pack := s.addPack(soup, "fridge", map[string]any{"servings_half": 3})
	if r := s.api(s.o, "POST", fmt.Sprintf("/stock/%d/close", pack), map[string]any{"state": "discarded"}); r["_code"] != 200 {
		t.Fatalf("выбросить: %v", r)
	}
	if p := s.discarded()["manual"]; p == nil || p["servings"] != 1.5 {
		t.Errorf("manual servings = %v, ждали 1.5 (порции); props %v", p["servings"], p)
	}
}

// WASTE-32: в «Запасе» тефтели 6 порций стоят в ужинах ср и чт; «Кончилось» (осталось 0) — оба ужина получили другое
// блюдо, админу строка об изменении у каждого, выброшенное +0 (кончилось = съели, не выброс).
func TestWaste32_StockGoneMealsGetOtherDish(t *testing.T) {
	s := newTwice(t, "waste32")
	s.prepLink()
	balls := s.keeps(s.recipe("Тефтели", "Фарш — 500 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	wed := s.meal(2, "Ужин", chicken, 2)
	thu := s.meal(3, "Ужин", fish, 2)
	// Одна строка «Тефтели · 6» — в базе пакет на еду: 3 + 3 порции.
	a := s.addPack(balls, "freezer", map[string]any{"servings_half": 6})
	b := s.addPack(balls, "freezer", map[string]any{"servings_half": 6})
	if r := s.put(s.o, a, wed.ID, chicken); r["_code"] != 200 {
		t.Fatalf("в ужин ср: %v", r)
	}
	if r := s.put(s.o, b, thu.ID, fish); r["_code"] != 200 {
		t.Fatalf("в ужин чт: %v", r)
	}
	s.wantDishes("ужин ср с тефтелями", wed.ID, "Тефтели")
	s.wantDishes("ужин чт с тефтелями", thu.ID, "Тефтели")
	for _, id := range []uint{a, b} {
		r := s.api(s.o, "POST", fmt.Sprintf("/stock/%d/left", id), map[string]any{"servings_half": 0})
		if r["_code"] != 200 || r["left_meal"] != true || r["state"] != "eaten" {
			t.Fatalf("кончилось %d: %v", id, r)
		}
	}
	s.wantDishes("ужин ср — другое блюдо", wed.ID, "Курица")
	s.wantDishes("ужин чт — другое блюдо", thu.ID, "Рыба")
	if n := s.notes(); n != "ready_gone;ready_gone;" {
		t.Errorf("строки об изменениях: %q", n)
	}
	if p := s.stock(); len(p) != 0 {
		t.Errorf("кончилось, а в запасе: %v", p)
	}
	for reason, p := range s.discarded() {
		if v, _ := p["servings"].(float64); v != 0 {
			t.Errorf("выброшенное +%v (%s), ждали +0", v, reason)
		}
	}
}

// WASTE-31: помощница неделю ничего не отмечает. Суп пн (обед пн + ужин ср) появляется в «Запасе» после своей еды и
// списывается по плану: после ужина ср остатка нет; строк и напоминаний о готовом нет; ночная проверка — выброшенное 0.
func TestWaste31_NoMarksWeekFollowsPlan(t *testing.T) {
	s := newTwice(t, "waste31")
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.meal(0, "Обед", soup, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	s.set(mon.ID, soup, wed.ID)
	s.prepLink()
	var since uint
	s.db.Model(&models.Notification{}).Select("COALESCE(MAX(id), 0)").Scan(&since)
	sched := scheduler.NewScheduler(s.db)

	cooks := func() []map[string]any { return objs(s.must("GET", "/stock", nil)["cooks"]) }
	if l := cooks(); len(l) != 0 {
		t.Fatalf("до обеда пн остатка нет: %v", l)
	}
	withNow(t, "2026-11-16T12:00:00Z") // пн 14:00: обед прошёл без отметки
	if l := cooks(); len(l) != 1 || l[0]["left"] != 2.0 {
		t.Fatalf("пн после обеда: %v", l)
	}
	withNow(t, "2026-11-17T03:30:00Z") // вт 05:30: ночная проверка за пн
	sched.RunReadyCheck()
	withNow(t, "2026-11-17T12:00:00Z")
	if l := cooks(); len(l) != 1 || l[0]["left"] != 2.0 {
		t.Errorf("вт: суп ждёт ужина ср: %v", l)
	}
	withNow(t, "2026-11-18T18:00:00Z") // ср 20:00: ужин прошёл без отметки
	for _, c := range cooks() {
		if c["left"] != 0.0 {
			t.Errorf("ср после ужина: остаток %v, ждали 0 по плану", c)
		}
	}
	withNow(t, "2026-11-19T03:30:00Z") // чт 05:30: ночная проверка за ср
	sched.RunReadyCheck()
	withNow(t, "2026-11-22T03:30:00Z") // вс 05:30: и за сб
	sched.RunReadyCheck()
	for reason, p := range s.discarded() {
		if v, _ := p["servings"].(float64); v != 0 {
			t.Errorf("выброшенное +%v (%s), ждали 0", v, reason)
		}
	}
	if n := s.notes(); n != "" {
		t.Errorf("строки админу без отметок: %q", n)
	}
	if n := s.notifications(since); len(n) != 0 {
		t.Errorf("напоминания: %v", n)
	}
}
