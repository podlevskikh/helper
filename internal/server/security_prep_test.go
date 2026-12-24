package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
)

// Замечания проверки безопасности к готовке впрок и основам.

func (s *baseHome) row(id uint) string {
	s.t.Helper()
	var b models.Batch
	s.db.First(&b, id)
	base := ""
	if b.BaseTaskID != nil || b.BaseRecipeID != nil {
		base = " бронь"
	}
	return fmt.Sprint(b.State, " ", b.EatTaskID, base)
}

// Сервер откатывали на прежний и вернули: тот про base_* не знает и меняет состояние и еду, а бронь остаётся в строке.
// Выброшенное и съеденное запасом не становится, отданное другой еде остаётся в ней, а новые брони ставятся.
func TestBasesAfterRollback(t *testing.T) {
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("дом пачки %v", on), func(t *testing.T) {
			s := newBases(t, fmt.Sprint("base-roll-", on))
			p := s.packs(8, 2, nil)
			thu := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
			fri := s.mealAt(4, "Ужин", "19:00", s.soupID, 1)
			s.wantHeld("до отката", thu.ID, p[0], p[1], p[2], p[3])
			if r := s.api(s.o, "PUT", fmt.Sprintf("/stock/%d/meal", p[7]), map[string]any{"task_id": fri.ID}); r["_code"] != 200 {
				t.Fatalf("в еду: %v", r)
			}
			given := s.row(p[7])
			// Прежний сервер: base он не знает, поэтому перед ним строки вернули в in_stock, а base_* забыли.
			for id, state := range map[uint]string{p[0]: "discarded", p[1]: "eaten", p[2]: "in_stock", p[3]: "cancelled"} {
				s.db.Exec("UPDATE batches SET state = ? WHERE id = ?", state, id)
			}
			s.db.Exec("UPDATE batches SET base_task_id = ?, base_recipe_id = ? WHERE id = ?", thu.ID, s.pastaID, p[7])
			if !on {
				t.Cleanup(features.SetPrepLinkHomes())
			}
			s.sync()
			s.sync()
			for id, want := range map[uint]string{p[0]: "discarded 0", p[1]: "eaten 0", p[3]: "cancelled 0", p[7]: given} {
				if got := s.row(id); got != want {
					t.Errorf("заготовка %d: %q, ждали %q", id, got, want)
				}
			}
			if on {
				if got := s.heldNow(thu.ID); len(got) != 4 || s.count("base") != 4 {
					t.Errorf("новые брони: %v", got)
				}
			} else if n := len(s.heldNow(thu.ID)); n != 0 || s.count("base") != 0 {
				t.Errorf("флаг выключен, а отложено %d", n)
			}
		})
	}
}

// Отданную еде заготовку с забытой бронью закрыли, уменьшили или вернули: брони в строке не остаётся.
func TestBasesStaleClosed(t *testing.T) {
	s := newBases(t, "base-stale")
	p := s.packs(3, 4, nil)
	thu := s.mealAt(3, "Обед", "13:00", s.pastaID, 2)
	for i, day := range []int{1, 2} {
		eat := s.mealAt(day, "Ужин", "19:00", s.soupID, 2)
		if r := s.put(s.o, p[i+1], eat.ID, s.soupID); r["_code"] != 200 {
			t.Fatalf("в еду: %v", r)
		}
	}
	s.db.Exec("UPDATE batches SET base_task_id = ?, base_recipe_id = ? WHERE id IN ?", thu.ID, s.pastaID, p[1:])
	s.must("POST", fmt.Sprintf("/stock/%d/close", p[1]), map[string]any{"state": "discarded"})
	s.must("POST", fmt.Sprintf("/stock/%d/left", p[2]), map[string]any{"servings_half": 0})
	for i := 0; i < 2; i++ {
		if a, b := s.row(p[1]), s.row(p[2]); a != "discarded 0" || b != "eaten 0" {
			t.Errorf("закрыли: %q, %q", a, b)
		}
		s.sync()
	}
}

// «Приготовили?» — вопрос про часть в еде: у заготовки без еды отвечать не на что. 400, и ничего не записано.
func TestAnswerPackWithoutMeal(t *testing.T) {
	s := newTwice(t, "answernomeal")
	s.prepRoutine(1)
	prep := s.prepID("2026-11-16")
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": s.recipe("Рагу", "Говядина — 200 г"), "packs": 1, "pack_servings": 2}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	var b models.Batch
	s.db.Where("cook_id = ?", s.cookID(prep, "Рагу")).First(&b)
	before := s.cooksOf(s.o, prep)
	for _, cooked := range []bool{true, false} {
		s.wantCode(fmt.Sprint("приготовили ", cooked), s.api(s.o, "POST", fmt.Sprintf("/batches/%d/answer", b.ID), map[string]any{"cooked": cooked}), 400, "not_in_meal")
		var now models.Batch
		s.db.First(&now, b.ID)
		if now.State != b.State || s.cooksOf(s.o, prep) != before {
			t.Errorf("после отказа: %s, %s", now.State, s.cooksOf(s.o, prep))
		}
	}
}

// Две готовки впрок с одним рецептом в один день: переносят одну — в списке остаётся на обе; купленное не меняется,
// передумали — список точь-в-точь прежний.
func TestPrepMoveSameRecipeTwiceShopping(t *testing.T) {
	s := newTwice(t, "prepmtwin")
	stew := s.recipe("Рагу", "Говядина — 200 г\nМорковь — 100 г\nЛук — 1 шт\nСоль")
	s.prepRoutine(2)
	s.routine(s.o, map[string]any{"kind": "prep", "title": "Заготовка", "repeat_kind": "weekdays", "weekdays": []int{2},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"16:00"}, "duration_min": 60, "assigned_to_user_id": s.h.UserID})
	s.dayTasks(s.o, "2026-11-17")
	var ids []uint
	s.db.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND task_type = 'prep' AND ds.date = ?", s.o.Org, time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)).
		Order("schedule_tasks.id").Pluck("schedule_tasks.id", &ids)
	if len(ids) != 2 {
		t.Fatalf("готовок впрок во вторник: %v", ids)
	}
	for i, id := range ids {
		if r := s.addCook(s.o, id, map[string]any{"recipe_id": stew, "packs": i + 1, "pack_servings": 1.5}); r["_code"] != 200 {
			t.Fatalf("рагу: %v", r)
		}
	}
	s.takeMenu(7)
	s.buy("Морковь")
	if l := s.shopLines(); !strings.Contains(l, "Говядина 900 г") {
		t.Fatalf("список: %s", l)
	}
	full, short := s.listRows(true), s.listRows(false)
	back := func(name string, id uint) {
		t.Helper()
		var tk models.ScheduleTask
		s.db.First(&tk, id)
		s.must("PUT", fmt.Sprintf("/routines/%d/day-decision", *tk.RoutineID), map[string]any{"date": "2026-11-17", "action": "me"})
		s.sameList(name, full, true)
		if got := s.prepsAt("2026-11-18", "2026-11-22"); got != "" {
			t.Errorf("%s: %s", name, got)
		}
	}
	prepOf := func(at string) uint { // после «передумали» номер задачи может быть другим
		var id uint
		s.db.Raw(`SELECT st.id FROM schedule_tasks st JOIN daily_schedules ds ON ds.id = st.schedule_id
			WHERE st.organization_id = ? AND st.task_type = 'prep' AND ds.date = ? AND st.time = ?`, s.o.Org,
			time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC), at).Scan(&id)
		return id
	}
	for _, at := range []string{"12:30", "16:00"} {
		id := prepOf(at)
		s.moved(at+" вт → чт", s.movePrep(id, "2026-11-19", nil), false) // во вторнике стоит вторая: «Вернуть» не предлагаем
		s.sameList(at+" вт → чт", short, false)
		s.takeMenu(7)
		s.sameList(at+": взяли из меню ещё раз", short, false)
		s.moved(at+" чт → ср", s.movePrep(id, "2026-11-18", nil), true)
		s.sameList(at+" чт → ср", short, false)
		back(at+": передумали", id)
	}
	// Перенесли одну и отменили: из списка уходит только её доля.
	ids[0] = prepOf("12:30")
	s.moved("вт → ср", s.movePrep(ids[0], "2026-11-18", nil), false)
	if r := s.cancelPrep(ids[0]); r["_code"] != 200 {
		t.Fatalf("отмена: %v", r)
	}
	if l := s.shopLines(); !strings.Contains(l, "Говядина 600 г") {
		t.Errorf("после отмены одной: %s", l)
	}
}
