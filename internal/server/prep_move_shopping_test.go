package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// Перенос готовки впрок и покупки: перенос — не покупка и не отказ от неё. Продукты остаются теми же, даже когда из
// нового дня в список ещё ничего не брали; купленное не меняется, «Вернуть» возвращает список точь-в-точь.

// listRows — живой список как в базе: что, сколько, отметки, вписанное руками и для каких блюд. where=false — без
// дней: их перенос меняет.
func (s *twice) listRows(where bool) string {
	s.t.Helper()
	s.shopLines() // чтение списка само подстраивает его под меню
	var its []models.ShoppingListItem
	s.db.Joins("JOIN shopping_lists l ON l.id = shopping_list_items.list_id AND l.status = 'open'").
		Where("shopping_list_items.organization_id = ? AND removed_at IS NULL", s.o.Org).Order("shopping_list_items.id").Find(&its)
	out := []string{}
	for _, it := range its {
		x := fmt.Sprint(it.ID, " ", it.Item, " ", it.Quantity, " ", it.Purchased, it.PurchasedAt != nil, it.Edited, it.Manual, it.ManualQty, it.PastAt != nil)
		if where || it.Purchased {
			x += " " + it.Sources
		}
		out = append(out, x)
	}
	return strings.Join(out, "\n")
}

// moveShopHome — готовка впрок во вторник 17.11 (рагу, 4 порции: 2 заготовки и ужин пт), свой ужин в пятницу; список
// собран на days дней. Морковь куплена.
func moveShopHome(t *testing.T, tag string, days int) (s *twice, prep uint) {
	s = newTwice(t, tag)
	stew := s.keeps(s.recipe("Рагу", "Говядина — 200 г\nМорковь — 100 г\nЛук — 1 шт"), 3, 3, true)
	s.prepRoutine(2)
	prep = s.prepID("2026-11-17")
	fri := s.mealAt(4, "Ужин", "19:00", s.recipe("Курица", "Курица — 150 г\nЛук — 1 шт"), 2)
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": stew, "packs": 1, "pack_servings": 2, "eat_task_ids": []uint{fri.ID}}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	s.takeMenu(days)
	s.buy("Морковь")
	if l := s.shopLines(); !strings.Contains(l, "Говядина 800 г") {
		t.Fatalf("список: %s", l)
	}
	return s, prep
}

func (s *twice) sameList(name, want string, where bool) {
	s.t.Helper()
	s.resettle()
	if got := s.listRows(where); got != want {
		s.t.Errorf("%s:\n было %s\nстало %s", name, want, got)
	}
}

func TestPrepMoveKeepsShopping(t *testing.T) {
	for name, days := range map[string]int{"внутри собранных дней": 7, "за собранными днями": 2} {
		t.Run(name, func(t *testing.T) {
			s, prep := moveShopHome(t, fmt.Sprint("prepmshop", days), days)
			full, short := s.listRows(true), s.listRows(false)
			s.moved("вт → ср", s.movePrep(prep, "2026-11-18", nil), true)
			s.sameList("вт → ср", short, false)
			s.moved("ср → чт, другое время", s.movePrep(prep, "2026-11-19", "10:00"), true)
			s.sameList("ср → чт", short, false)
			if !strings.Contains(s.listRows(true), `"date":"2026-11-19"`) {
				t.Errorf("для чего продукт — прежний день: %s", s.listRows(true))
			}
			s.moved("вернули", s.movePrep(prep, "2026-11-17", "12:30"), true)
			s.sameList("вернули", full, true)

			// В новый день добавили своё блюдо: «Взять из меню» докупает его, а рагу второй раз не берёт.
			s.moved("вт → чт", s.movePrep(prep, "2026-11-19", nil), true)
			s.mealAt(3, "Ужин", "19:00", s.recipe("Рыба", "Треска — 150 г"), 2)
			s.takeMenu(7)
			if l := s.shopLines(); !strings.Contains(l, "Треска 300 г") || !strings.Contains(l, "Говядина 800 г") {
				t.Errorf("взяли из меню: %s", l)
			}
			s.takeMenu(7)
			if l := s.shopLines(); !strings.Contains(l, "Треска 300 г") || !strings.Contains(l, "Говядина 800 г") {
				t.Errorf("взяли ещё раз: %s", l)
			}
			// Отменили — некупленное уходит, купленное остаётся.
			if r := s.cancelPrep(prep); r["_code"] != 200 {
				t.Fatalf("отмена: %v", r)
			}
			if l := s.shopLines(); strings.Contains(l, "Говядина") || !strings.Contains(l, "Морковь") {
				t.Errorf("после отмены: %s", l)
			}
		})
	}
}

// В новом дне когда-то собирали то же блюдо, но ту готовку отменили: её запись не мешает переносу и «Вернуть».
func TestPrepMoveOverCancelledShopping(t *testing.T) {
	s := newTwice(t, "prepmshopc")
	stew := s.recipe("Рагу", "Говядина — 200 г\nМорковь — 100 г")
	s.prepRoutine(2, 4)
	tue, thu := s.prepID("2026-11-17"), s.prepID("2026-11-19")
	for _, id := range []uint{tue, thu} {
		if r := s.addCook(s.o, id, map[string]any{"recipe_id": stew, "packs": 1, "pack_servings": 2}); r["_code"] != 200 {
			t.Fatalf("рагу: %v", r)
		}
	}
	s.takeMenu(7)
	if r := s.cancelPrep(thu); r["_code"] != 200 {
		t.Fatalf("отмена чт: %v", r)
	}
	full, short := s.listRows(true), s.listRows(false)
	if !strings.Contains(full, "Говядина 400 г") {
		t.Fatalf("список: %s", full)
	}
	s.moved("вт → чт", s.movePrep(tue, "2026-11-19", nil), true)
	s.sameList("вт → чт", short, false)
	s.moved("вернули", s.movePrep(tue, "2026-11-17", nil), true)
	s.sameList("вернули", full, true)
	if got := s.prepsAt("2026-11-16", "2026-11-22"); got != fmt.Sprint("17 12:30 ", tue) {
		t.Errorf("отменённая готовка чт вернулась: %s", got)
	}
}

// Не приготовили в понедельник, перенесли в среду на пятницу: продукты прошедшего дня снова в «Купить».
func TestPrepMovePassedShopping(t *testing.T) {
	s := newTwice(t, "prepmshopp")
	stew := s.recipe("Рагу", "Говядина — 200 г\nМорковь — 100 г")
	s.prepRoutine(1)
	prep := s.prepID("2026-11-16")
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": stew, "packs": 1, "pack_servings": 2}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	s.takeMenu(1)
	short := s.listRows(false)
	withNow(t, "2026-11-18T07:00:00Z")
	if got := s.listRows(false); got == short {
		t.Fatalf("ждали «Блюда уже прошли»: %s", got)
	}
	s.moved("на пятницу", s.movePrep(prep, "2026-11-20", nil), false)
	s.sameList("на пятницу", short, false)
}

// Тот же перенос решением о выходном («Перенести на завтра»).
func TestPrepDayOffMoveKeepsShopping(t *testing.T) {
	s := newTwice(t, "prepmshopd")
	stew := s.recipe("Рагу", "Говядина — 200 г\nМорковь — 100 г")
	rid := s.prepRoutine(7)
	prep := s.prepID("2026-11-22")
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": stew, "packs": 1, "pack_servings": 2}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	s.takeMenu(7)
	s.buy("Морковь")
	full, short := s.listRows(true), s.listRows(false)
	decide := func(action string) {
		s.must("PUT", fmt.Sprintf("/routines/%.0f/day-decision", rid), map[string]any{"date": "2026-11-22", "action": action})
	}
	decide("move")
	if s.prepID("2026-11-23") == 0 {
		t.Fatal("не перенесли")
	}
	s.sameList("вс → пн", short, false)
	decide("me")
	s.sameList("передумали", full, true)
}
