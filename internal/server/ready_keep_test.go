package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// notes — коды строк админу в «Запасе».
func (s *twice) notes() string {
	s.t.Helper()
	out := ""
	for _, n := range objs(s.must("GET", "/stock", nil)["notes"]) {
		out += fmt.Sprint(n["code"], ";")
	}
	return out
}

// partOf — часть в базе по id из ответа задачи.
func (s *twice) partOf(id any) models.Batch {
	s.t.Helper()
	var b models.Batch
	s.db.First(&b, uint(id.(float64)))
	return b
}

// PL-B06..B09 (CR-04): приготовленное не пропадает — отмена, замена и удаление рецепта оставляют порцию без еды.
func TestReadyKeepCooked(t *testing.T) {
	s := newTwice(t, "rkeep")
	s.prepLink()
	beef := s.keeps(s.recipe("Говядина", "Говядина — 200 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	mon := s.meal(0, "Ужин", beef, 2)
	wed := s.meal(2, "Ужин", chicken, 2)

	// Не приготовлено: отмена как раньше.
	s.set(mon.ID, beef, wed.ID)
	s.cancel(s.batch(wed.ID)["id"])
	s.wantDishes("ещё не готовили", wed.ID, "Курица")
	if n := s.notes(); n != "" {
		t.Errorf("строк нет: %q", n)
	}

	// Приготовили и отменили часть: еда среды снова своя, говядина лежит в холодильнике до чт.
	s.set(mon.ID, beef, wed.ID)
	s.complete(mon.ID, true)
	id := s.batch(wed.ID)["id"]
	s.cancel(id)
	s.wantDishes("вернулось своё", wed.ID, "Курица")
	b := s.partOf(id)
	if b.State != models.BatchInStock || b.EatTaskID != 0 || b.Place != models.PlaceFridge || b.BestBefore == nil ||
		b.BestBefore.Format("2006-01-02") != "2026-11-19" || b.Label != "Говядина" {
		t.Fatalf("порция без еды: %+v", b)
	}
	if n := s.notes(); n != "ready_orphan;" {
		t.Errorf("строка админу: %q", n)
	}
	if p := s.packByID(b.ID); p == nil || p["state"] != "in_stock" {
		t.Errorf("в «Запасе»: %v", p)
	}
	s.complete(mon.ID, false)

	// Время готовки прошло без отметки (П-4): замена блюда в еде готовки оставляет часть среды готовой.
	thu := s.meal(3, "Ужин", chicken, 2)
	s.set(mon.ID, beef, thu.ID)
	withNow(t, "2026-11-16T12:00:00Z") // пн 14:00, ужин в 13:00 прошёл
	s.swap(mon.ID, beef, fish)
	s.wantDishes("часть осталась", thu.ID, "Говядина")
	if b := s.batch(thu.ID); b == nil || b["state"] != "cooked" {
		t.Errorf("часть готова: %v", b)
	}

	// Рецепт удалили: приготовленная часть — порция, строки не удаляются, строка админу.
	if r := s.api(s.o, "DELETE", fmt.Sprintf("/recipes/%d", beef), nil); r["_code"] != 200 {
		t.Fatalf("удалить рецепт: %v", r)
	}
	var left int64
	s.db.Model(&models.Batch{}).Where("organization_id = ? AND recipe_id = ? AND state = ?", s.o.Org, beef, models.BatchInStock).Count(&left)
	if left != 2 {
		t.Errorf("порции говядины после удаления рецепта: %d", left)
	}
	if n := s.notes(); n != "ready_recipe_gone;ready_orphan;ready_orphan;" {
		t.Errorf("строки: %q", n)
	}
}

// PL-B10 (CR-04, REG-00): без пачки приготовленная часть отменяется, как раньше.
func TestReadyKeepOff(t *testing.T) {
	s := newTwice(t, "rkeepoff")
	beef := s.keeps(s.recipe("Говядина", "Говядина — 200 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.meal(0, "Ужин", beef, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	s.set(mon.ID, beef, wed.ID)
	s.complete(mon.ID, true)
	id := s.batch(wed.ID)["id"]
	s.cancel(id)
	if b := s.partOf(id); b.State != models.BatchCancelled {
		t.Errorf("без пачки — отменена: %s", b.State)
	}
}
