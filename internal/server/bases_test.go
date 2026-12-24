package server

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/pantry"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/shopping"
)

// Основы: «Паста» из отложенного «Соуса» (docs/заготовки/разработка-24-12/03-тесты.md: PB-18, PB-19, PB-20).
// Дом с флагом пачки, сегодня понедельник 16 ноября 2026, 09:00.

type baseHome struct {
	*twice
	sauceID, pastaID, soupID uint
}

func newBases(t *testing.T, tag string) *baseHome {
	b := &baseHome{twice: newTwice(t, tag)}
	b.prepLink()
	b.sauceID = b.sauce()
	b.pastaID = b.pasta("Паста", "Beef shoulder — 150 г\nTomatoes — 200 г\nПаста — 80 г\nКабачок — 75 г\nПармезан — 10 г")
	b.db.Model(&models.Recipe{}).Where("id = ?", b.sauceID).Update("ingredients", "Beef shoulder — 150 г\nЛук — 50 г\nTomatoes — 200 г")
	b.soupID = b.recipe("Суп", "Чечевица — 100 г\nTomatoes — 100 г")
	return b
}

// pasta — блюдо из соуса: порция на порцию, вместо говядины и томатов, 15 минут, всего 25.
func (s *baseHome) pasta(name, ingr string) uint {
	s.t.Helper()
	id := s.recipe(name, ingr)
	total := 25
	if err := s.db.Model(&models.Recipe{ID: id}).Select("MadeFrom", "PrepTime", "CookTime").Updates(models.Recipe{PrepTime: 20, CookTime: 80,
		MadeFrom: &kitchen.MadeFrom{BaseRecipeID: s.sauceID, Servings: 2, Replaces: []string{"beef shoulder", "Tomato"}, ActiveMin: 15,
			TotalMin: &total, Steps: "Сварить пасту, прогреть соус", Reheat: "На сковороде 10 минут"}}).Error; err != nil {
		s.t.Fatal(err)
	}
	return id
}

// packs — n заготовок соуса по half половинок порции.
func (s *baseHome) packs(n, half int, extra map[string]any) []uint {
	s.t.Helper()
	var out []uint
	for range n {
		m := map[string]any{"servings_half": half}
		for k, v := range extra {
			m[k] = v
		}
		out = append(out, s.addPack(s.sauceID, "freezer", m))
	}
	return out
}

// prepOn — день готовки впрок; пустой в доме с пачкой не заводят, поэтому берём его, пока флаг выключен.
func (s *baseHome) prepOn(date string) uint {
	s.t.Helper()
	defer features.SetPrepLinkHomes()()
	return s.prepID(date)
}

func (s *baseHome) prepDays(days ...int) {
	s.t.Helper()
	defer features.SetPrepLinkHomes()()
	s.prepRoutine(days...)
}

func (s *baseHome) sync() { batches.SyncNow(s.db, s.o.Org) }

// held — заготовки блюда этой еды после сверки: «id состояние».
func (s *baseHome) held(task uint) []uint {
	s.t.Helper()
	s.sync()
	return s.heldNow(task)
}

func (s *baseHome) heldNow(task uint) []uint {
	out := []uint{}
	s.db.Model(&models.Batch{}).Where("base_task_id = ?", task).Order("id").Pluck("id", &out)
	return out
}

func (s *baseHome) count(state string) int64 {
	var n int64
	s.db.Model(&models.Batch{}).Where("organization_id = ? AND recipe_id = ? AND state = ?", s.o.Org, s.sauceID, state).Count(&n)
	return n
}

func (s *baseHome) wantHeld(name string, task uint, want ...uint) {
	s.t.Helper()
	if got := s.held(task); !slices.Equal(got, want) {
		s.t.Errorf("%s: отложены %v, ждали %v", name, got, want)
	}
}

func (s *baseHome) base(task uint) map[string]any {
	s.t.Helper()
	l := objs(s.task(task)["bases"])
	if len(l) == 0 {
		return nil
	}
	return l[0]
}

func (s *baseHome) baseOff(task uint) bool {
	var t models.ScheduleTask
	s.db.First(&t, task)
	return t.BaseOff
}

// P13-AC1, AC3, AC4, AC11, AC12: заметка в дне, «Готово» и «Снять», «Заменить», запас.
func TestBaseMeal(t *testing.T) {
	s := newBases(t, "base-meal")
	p := s.packs(6, 4, nil)
	thu := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
	s.wantHeld("первые две", thu.ID, p[0], p[1])

	for name, a := range map[string]acct{"владелица": s.o, "помощник": s.h} {
		var v map[string]any
		for _, x := range s.dayTasks(a, "2026-11-19") {
			if x["id"] == float64(thu.ID) {
				v = x
			}
		}
		l := objs(v["bases"])
		if len(l) != 1 {
			t.Fatalf("%s: bases %v", name, v["bases"])
		}
		b := l[0]
		got := fmt.Sprint(b["for_recipe_id"], b["base_recipe_id"], b["name"], b["packs"], b["servings"], b["place"], b["cooked_on"], b["planned"],
			b["active_min"], b["total_min"], b["reheat"], b["steps"], b["replaces"], b["prep_date"])
		want := fmt.Sprint(float64(s.pastaID), float64(s.sauceID), "Соус", 2.0, 4.0, "freezer", []any{"2026-11-16"}, false, 15.0, 25.0,
			"На сковороде 10 минут", "Сварить пасту, прогреть соус", []any{"Beef shoulder", "Tomatoes"}, nil)
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
		if objs(v["batches"]) != nil && len(objs(v["batches"])) > 0 {
			t.Errorf("основа видна частью еды: %v", v["batches"])
		}
	}
	list := []models.ScheduleTask{}
	s.db.Preload("Recipes").Where("id = ?", thu.ID).Find(&list)
	models.FillBatches(s.db, list)
	if at := notify.StartAt(&list[0]); at != "12:35" {
		t.Errorf("начать готовить: %s", at)
	}
	v := s.packByID(p[0])
	if v["state"] != "cooked" || v["eat_task_id"] != float64(thu.ID) || v["eat_date"] != "2026-11-19" || v["eat_meal"] != "Обед" ||
		v["for_recipe_id"] != float64(s.pastaID) || v["eat_time"] != "13:00" {
		t.Errorf("в запасе: %v", v)
	}
	if v := s.packByID(p[2]); v["state"] != "in_stock" || v["for_recipe_id"] != nil || len(s.stock()) != 6 {
		t.Errorf("свободная: %v", v)
	}

	s.complete(thu.ID, true)
	if s.count("done") != 2 || s.count("in_stock") != 4 || s.count("base") != 0 {
		t.Errorf("после «Готово»: %d съедено, %d в запасе", s.count("done"), s.count("in_stock"))
	}
	if b := s.base(thu.ID); b == nil || b["packs"] != 2.0 {
		t.Errorf("заметка отмеченной еды: %v", b)
	}
	s.complete(thu.ID, false)
	s.wantHeld("сняли отметку", thu.ID, p[0], p[1])
	if s.count("base") != 2 || s.count("done") != 0 {
		t.Errorf("сняли отметку: %d отложено", s.count("base"))
	}
	s.swap(thu.ID, s.pastaID, s.soupID)
	if n := s.count("in_stock"); n != 6 || len(s.heldNow(thu.ID)) != 0 {
		t.Errorf("«Заменить»: свободно %d", n)
	}
	s.swap(thu.ID, s.soupID, s.pastaID)
	if got := s.heldNow(thu.ID); len(got) != 2 {
		t.Errorf("вернули Пасту: %v", got)
	}
	s.db.Exec("UPDATE batches SET state = 'in_stock', base_task_id = NULL, base_recipe_id = NULL WHERE organization_id = ?", s.o.Org)
	s.must("POST", fmt.Sprintf("/tasks/%d/swap", thu.ID), map[string]any{"from_recipe_id": s.pastaID, "to_recipe_id": s.soupID})
	s.must("POST", fmt.Sprintf("/tasks/%d/swap/undo", thu.ID), map[string]any{"recipe_id": s.soupID})
	if got := s.heldNow(thu.ID); len(got) != 2 {
		t.Errorf("отменили замену: %v", got)
	}
}

// Случаи 4.1 в–к, P13-AC5, AC6, AC9, AC10.
func TestBasesRules(t *testing.T) {
	t.Run("не хватает — обычное блюдо", func(t *testing.T) {
		s := newBases(t, "base-one")
		s.packs(1, 4, nil)
		m := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
		s.wantHeld("одна из двух", m.ID)
		if s.base(m.ID) != nil {
			t.Error("заметка есть")
		}
	})
	t.Run("по сроку, срок до дня еды включительно", func(t *testing.T) {
		s := newBases(t, "base-term")
		late := s.packs(2, 4, map[string]any{"best_before": "2027-01-29"})
		soon := s.packs(2, 4, map[string]any{"best_before": "2026-11-19"})
		thu := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
		fri := s.mealAt(4, "Обед", "13:00", s.pastaID, 4)
		s.wantHeld("чт", thu.ID, soon...)
		s.wantHeld("пт", fri.ID, late...)
	})
	t.Run("две еды — ранняя первой", func(t *testing.T) {
		s := newBases(t, "base-two")
		p := s.packs(3, 4, nil)
		b := s.mealAt(4, "Обед", "13:00", s.pastaID, 4)
		a := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
		s.wantHeld("чт", a.ID, p[0], p[1])
		s.wantHeld("пт", b.ID)
		if s.count("in_stock") != 1 {
			t.Error("третья не свободна")
		}
		// Порций стало меньше — лишняя уходит второй еде; у неё всё ещё не хватает до 4, а на 2 хватит.
		s.servings(a.ID, 2)
		s.servings(b.ID, 2)
		if x, y := s.held(a.ID), s.held(b.ID); len(x) != 1 || len(y) != 1 || x[0] == y[0] {
			t.Errorf("по одной: %v %v", x, y)
		}
	})
	t.Run("детская — только до соли", func(t *testing.T) {
		s := newBases(t, "base-kid")
		s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{s.sauceID, s.pastaID}).Update("kid_ok", true)
		s.must("PUT", "/kitchen-rules", map[string]any{"kid_stock_enabled": true})
		s.packs(2, 4, nil)
		m := s.kidMeal(3, "Обед малыша", "13:00", s.pastaID)
		s.wantHeld("с солью", m.ID)
		p := s.packs(1, 1, map[string]any{"before_salt": true})
		s.wantHeld("до соли", m.ID, p[0])
	})
	t.Run("вернули в запас руками", func(t *testing.T) {
		s := newBases(t, "base-off")
		p := s.packs(6, 4, nil)
		m := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
		s.held(m.ID)
		if r := s.api(s.h, "DELETE", fmt.Sprintf("/batches/%d", p[0]), nil); r["_code"] != 403 {
			t.Errorf("помощник: %v", r)
		}
		s.cancel(float64(p[0]))
		s.wantHeld("вернули", m.ID)
		if s.count("in_stock") != 6 || !s.baseOff(m.ID) || s.dishes(m.ID) != "Паста" {
			t.Errorf("вернули: %d в запасе, base_off %v, %s", s.count("in_stock"), s.baseOff(m.ID), s.dishes(m.ID))
		}
		s.swap(m.ID, s.pastaID, s.soupID)
		if s.baseOff(m.ID) {
			t.Error("новое блюдо не сбросило base_off")
		}
		s.swap(m.ID, s.soupID, s.pastaID)
		s.wantHeld("блюдо выбрали снова", m.ID, p[0], p[1])
	})
	t.Run("связь убрана, рецепт соуса убран", func(t *testing.T) {
		s := newBases(t, "base-link")
		s.packs(2, 4, nil)
		m := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
		if len(s.held(m.ID)) != 2 {
			t.Fatal("нет брони")
		}
		s.db.Model(&models.Recipe{}).Where("id = ?", s.sauceID).Update("is_active", false)
		s.wantHeld("соус убран", m.ID)
		s.db.Model(&models.Recipe{}).Where("id = ?", s.sauceID).Update("is_active", true)
		if len(s.held(m.ID)) != 2 {
			t.Error("соус вернули — брони нет")
		}
		s.db.Exec("UPDATE recipes SET made_from = NULL WHERE id = ?", s.pastaID)
		s.wantHeld("связи нет", m.ID)
	})
	t.Run("чужой дом", func(t *testing.T) {
		s := newBases(t, "base-foreign")
		p := s.packs(2, 4, nil)
		m := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
		s.held(m.ID)
		x := s.owner("base-foreign2")
		t.Cleanup(features.SetPrepLinkHomes(s.o.Org, x.Org))
		if r := s.api(x, "DELETE", fmt.Sprintf("/batches/%d", p[0]), nil); r["_code"] != 404 {
			t.Errorf("отмена из чужого дома: %v", r)
		}
		if r := s.api(x, "POST", fmt.Sprintf("/stock/%d/close", p[0]), map[string]any{"state": "discarded"}); r["_code"] != 404 {
			t.Errorf("списание из чужого дома: %v", r)
		}
		s.wantHeld("не тронуто", m.ID, p...)
	})
	t.Run("флаг выключен", func(t *testing.T) {
		s := newBases(t, "base-flag")
		s.packs(2, 4, nil)
		m := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
		s.held(m.ID)
		off := features.SetPrepLinkHomes()
		s.wantHeld("выключили", m.ID)
		if s.base(m.ID) != nil || s.count("in_stock") != 2 {
			t.Error("след основы")
		}
		off()
		if len(s.held(m.ID)) != 2 {
			t.Error("включили обратно — брони нет")
		}
	})
}

// Отложенную едят, выбрасывают, уменьшают и ставят в другую еду: еда не остаётся с половиной, а порция — у двух.
func TestBasesTaken(t *testing.T) {
	s := newBases(t, "base-taken")
	p := s.packs(3, 4, nil)
	m := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
	other := s.mealAt(1, "Ужин", "19:00", s.soupID, 2)
	s.wantHeld("бронь", m.ID, p[0], p[1])
	if r := s.api(s.h, "POST", fmt.Sprintf("/stock/%d/close", p[0]), map[string]any{"state": "eaten"}); r["code"] != "pack_in_meal" {
		t.Errorf("помощник съел отложенную: %v", r)
	}
	if r := s.api(s.h, "POST", fmt.Sprintf("/stock/%d/left", p[0]), map[string]any{"servings_half": 1}); r["code"] != "pack_in_meal" {
		t.Errorf("помощник уменьшил отложенную: %v", r)
	}
	s.must("POST", fmt.Sprintf("/stock/%d/close", p[0]), map[string]any{"state": "discarded"})
	if got := s.heldNow(m.ID); !slices.Equal(got, p[1:]) || s.packState(p[0]).BaseTaskID != nil {
		t.Errorf("выбросили одну: %v", got)
	}
	if r := s.put(s.o, p[1], other.ID, s.soupID); r["_code"] != 200 {
		t.Fatalf("в другую еду: %v", r)
	}
	if b := s.packState(p[1]); b.EatTaskID != other.ID || b.BaseTaskID != nil {
		t.Errorf("в другой еде: %+v", b)
	}
	s.wantHeld("осталась одна", m.ID)
	s.db.Model(&models.Batch{}).Where("id = ?", p[2]).Update("servings_half", 8)
	s.wantHeld("большая", m.ID, p[2])
	s.must("POST", fmt.Sprintf("/stock/%d/left", p[2]), map[string]any{"servings_half": 2})
	s.wantHeld("осталась порция", m.ID)
}

// Соус ещё в готовке впрок: бронь до «Приготовлено», «Вышло меньше», «Не сделано», удаление, не отмеченная вовремя.
func TestBasesPlanned(t *testing.T) {
	day := func(t *testing.T, tag string) (*baseHome, uint, uint, uint) {
		s := newBases(t, tag)
		s.prepDays(1)
		s.putKitchen(k5())
		prep := s.prepOn("2026-11-16") // 12:30–14:00
		if r := s.addCook(s.o, prep, map[string]any{"recipe_id": s.sauceID, "packs": 6, "pack_servings": 2}); r["_code"] != 200 {
			t.Fatalf("соус: %v", r)
		}
		return s, prep, s.cookID(prep, "Соус"), s.mealAt(3, "Обед", "13:00", s.pastaID, 4).ID
	}
	t.Run("до готовки и после", func(t *testing.T) {
		s, _, cook, m := day(t, "bplan-done")
		early := s.mealAt(0, "Обед", "13:00", s.pastaID, 4)
		s.wantHeld("раньше конца готовки", early.ID)
		held := s.held(m)
		b := s.base(m)
		if len(held) != 2 || b["planned"] != true || b["prep_date"] != "2026-11-16" || b["packs"] != 2.0 || len(b["cooked_on"].([]any)) != 0 {
			t.Fatalf("из готовки впрок: %v %v", held, b)
		}
		if n := len(s.stock()); n != 0 {
			t.Errorf("задуманные видны в запасе: %d", n)
		}
		meals, err := batches.BaseMeals(s.db, s.o.Org, []uint{cook})
		if err != nil || len(meals) != 1 || meals[0].TaskID != m || meals[0].RecipeID != s.pastaID ||
			meals[0].Date.Format(time.DateOnly) != "2026-11-19" || meals[0].Time != "13:00" {
			t.Errorf("BaseMeals: %v %v", meals, err)
		}
		s.must("POST", fmt.Sprintf("/prep-cooks/%d/done", cook), map[string]any{})
		if got := s.heldNow(m); !slices.Equal(got, held) || s.count("base") != 4 || len(s.heldNow(early.ID)) != 2 { // сварили утром — хватит и сегодняшнему обеду
			t.Errorf("приготовили: %v, %d отложено", got, s.count("base"))
		}
		if b := s.base(m); b["planned"] != false || fmt.Sprint(b["cooked_on"]) != "[2026-11-16]" {
			t.Errorf("приготовили: %v", b)
		}
		if r := s.api(s.o, "DELETE", fmt.Sprintf("/prep-cooks/%d/done", cook), nil); r["_code"] != 200 {
			t.Fatalf("сняли «Приготовлено»: %v", r)
		}
		s.wantHeld("сняли «Приготовлено»", m, held...)
		if s.count("planned") != 6 {
			t.Errorf("задумано %d", s.count("planned"))
		}
	})
	t.Run("вышло 2 порции", func(t *testing.T) {
		s, _, cook, m := day(t, "bplan-less")
		s.held(m)
		s.must("POST", fmt.Sprintf("/prep-cooks/%d/done", cook), map[string]any{"yield": 2})
		s.wantHeld("не хватило", m)
		if s.count("in_stock") != 1 {
			t.Errorf("в запасе %d", s.count("in_stock"))
		}
	})
	t.Run("меньше готовим, потом убрали", func(t *testing.T) {
		s, _, cook, m := day(t, "bplan-cut")
		held := s.held(m)
		if r := s.change(s.o, cook, map[string]any{"packs": 2}); r["_code"] != 200 || r["shopping_growth"] != nil {
			t.Fatalf("2 заготовки: %v", r)
		}
		s.wantHeld("отложенные остаются", m, held...)
		s.change(s.o, cook, map[string]any{"packs": 1})
		s.wantHeld("одной не хватит", m)
		s.change(s.o, cook, map[string]any{"packs": 4})
		if len(s.held(m)) != 2 {
			t.Error("снова хватает")
		}
		if err := batches.ReleaseCooks(s.db, s.o.Org, []uint{cook}); err != nil || len(s.heldNow(m)) != 0 {
			t.Errorf("ReleaseCooks: %v %v", err, s.heldNow(m))
		}
		s.must("DELETE", fmt.Sprintf("/prep-cooks/%d", cook), nil)
		s.wantHeld("готовку убрали", m)
	})
	t.Run("соус отметили после еды", func(t *testing.T) { // С9
		s, _, cook, m := day(t, "bplan-c9")
		held := s.held(m)
		withNow(t, "2026-11-19T11:30:00Z")
		s.db.Model(&models.ScheduleTask{}).Where("id = ?", m).Updates(map[string]any{"completed": true, "completed_at": clock.Now()})
		s.wantHeld("бронь ждёт", m, held...)
		s.db.Exec("UPDATE cooks SET not_done_at = now() WHERE id = ?", cook)
		s.wantHeld("«Не сделано»", m)
		s.db.Exec("UPDATE cooks SET not_done_at = NULL WHERE id = ?", cook)
		s.db.Exec("UPDATE batches SET base_task_id = ?, base_recipe_id = ? WHERE id IN ?", m, s.pastaID, held)
		s.must("POST", fmt.Sprintf("/prep-cooks/%d/done", cook), map[string]any{})
		if s.count("done") != 2 || s.count("in_stock") != 4 {
			t.Errorf("съедено %d, в запасе %d", s.count("done"), s.count("in_stock"))
		}
	})
	t.Run("готовка прошла без отметки", func(t *testing.T) {
		s, _, _, m := day(t, "bplan-past")
		s.held(m)
		withNow(t, "2026-11-18T07:00:00Z")
		s.wantHeld("вторник прошёл", m)
	})
	t.Run("не сделано", func(t *testing.T) {
		s, _, cook, m := day(t, "bplan-not")
		s.held(m)
		withNow(t, "2026-11-16T13:00:00Z")
		if r := s.api(s.h, "POST", fmt.Sprintf("/cooks/%d/not-done", cook), map[string]any{}); r["_code"] != 200 {
			t.Fatalf("«Не сделано»: %v", r)
		}
		s.wantHeld("не сделано", m)
	})
}

// shop — «продукт количество» списка, по алфавиту.
func (s *baseHome) shop() string {
	l := strings.Split(s.list(s.o), "; ")
	slices.Sort(l)
	return strings.Join(l, "; ")
}

func (s *baseHome) wantShop(name, want string) {
	s.t.Helper()
	l := strings.Split(want, "; ")
	slices.Sort(l)
	want = strings.Join(l, "; ")
	if got := s.shop(); got != want {
		s.t.Errorf("%s:\n got %s\nwant %s", name, got, want)
	}
}

// Количества в списке округляет показ: паста 320 г — «350 г», 160 г — «200 г», 1200 г — «1,2 кг».
// Покупки 4.2: P13-AC2 (количества), AC7, AC8, AC9.
func TestBaseShopping(t *testing.T) {
	const own = "Кабачок 300 г; Пармезан 40 г; Паста 350 г"
	t.Run("из запаса", func(t *testing.T) {
		s := newBases(t, "bshop-stock")
		p := s.packs(2, 4, nil)
		m := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
		s.sync()
		s.collect(s.o, 7)
		s.wantShop("взяли", own)
		s.servings(m.ID, 2)
		s.wantShop("на двоих", "Кабачок 150 г; Пармезан 20 г; Паста 200 г")
		// Соус выбросили: сам список не растёт, «Взять из меню» предложит.
		for _, id := range p {
			s.must("POST", fmt.Sprintf("/stock/%d/close", id), map[string]any{"state": "discarded"})
		}
		s.wantShop("основы нет", "Кабачок 150 г; Пармезан 20 г; Паста 200 г")
		s.collect(s.o, 7)
		s.wantShop("взяли снова", "Beef shoulder 300 г; Tomatoes 400 г; Кабачок 150 г; Пармезан 20 г; Паста 200 г")
		s.packs(1, 4, nil)
		s.sync()
		s.wantShop("соус появился", "Кабачок 150 г; Пармезан 20 г; Паста 200 г")
	})
	t.Run("общий продукт и купленное", func(t *testing.T) {
		s := newBases(t, "bshop-shared")
		s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
		s.mealAt(4, "Обед", "13:00", s.soupID, 4)
		s.collect(s.o, 7)
		s.wantShop("без основы", "Beef shoulder 600 г; Tomatoes 1,2 кг; "+strings.Split(own, "; Паста")[0]+"; Паста 350 г; Чечевица 400 г")
		s.tick(s.o, s.item("Beef shoulder")["id"].(float64), true)
		s.packs(2, 4, nil)
		s.sync()
		s.wantShop("уходит только доля Пасты", "Beef shoulder 600 г ✓; Tomatoes 400 г; "+own+"; Чечевица 400 г")
	})
	t.Run("соус готовят на этой неделе", func(t *testing.T) {
		s := newBases(t, "bshop-prep")
		s.prepDays(1)
		s.putKitchen(k5())
		prep := s.prepOn("2026-11-16")
		s.addCook(s.o, prep, map[string]any{"recipe_id": s.sauceID, "packs": 6, "pack_servings": 2})
		cook := s.cookID(prep, "Соус")
		m := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
		s.sync()
		s.collect(s.o, 7)
		s.wantShop("взяли", "Beef shoulder 1,8 кг; Tomatoes 2,4 кг; "+own+"; Лук 600 г")
		s.change(s.o, cook, map[string]any{"packs": 4})
		s.wantShop("12 → 8", "Beef shoulder 1,2 кг; Tomatoes 1,6 кг; "+own+"; Лук 400 г")
		if r := s.change(s.o, cook, map[string]any{"packs": 1}); r["shopping_growth"] != true {
			t.Errorf("основы нет — рост: %v", r["shopping_growth"])
		}
		if r := s.change(s.o, cook, map[string]any{"packs": 1}); r["shopping_growth"] != nil {
			t.Errorf("второй раз о том же: %v", r["shopping_growth"])
		}
		s.must("DELETE", fmt.Sprintf("/prep-cooks/%d", cook), nil)
		s.wantHeld("готовки нет", m.ID)
		s.wantShop("отменили", own) // С5: 600 г на Пасту ждут «Взять из меню»
		s.collect(s.o, 7)
		s.wantShop("взяли из меню", "Beef shoulder 600 г; Tomatoes 800 г; "+own)
	})
	t.Run("флаг выключен", func(t *testing.T) {
		s := newBases(t, "bshop-flag")
		t.Cleanup(features.SetPrepLinkHomes())
		s.packs(2, 4, nil)
		s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
		s.sync()
		s.collect(s.o, 7)
		s.wantShop("полное блюдо", "Beef shoulder 600 г; Tomatoes 800 г; "+own)
	})
	t.Run("продукты дома", func(t *testing.T) {
		s := newBases(t, "bshop-pantry")
		s.packs(2, 4, nil)
		m := s.mealAt(0, "Обед", "13:00", s.pastaID, 4)
		s.sync()
		n := 1000.0
		for _, x := range []string{"Tomatoes", "Паста"} {
			a := n
			s.db.Create(&models.PantryItem{OrganizationID: s.o.Org, Product: x, Key: pantry.Key(x), Unit: "г", Amount: &a, Start: &n, Source: "manual"})
		}
		s.complete(m.ID, true)
		var left []float64
		s.db.Model(&models.PantryItem{}).Where("organization_id = ?", s.o.Org).Order("id").Pluck("amount", &left)
		if fmt.Sprint(left) != "[1000 680]" {
			t.Errorf("осталось %v", left)
		}
	})
}

// Одну заготовку две еды не берут и при одновременных сверках, отметках и «В еду».
func TestBasesConcurrent(t *testing.T) {
	s := newBases(t, "base-race")
	p := s.packs(3, 4, nil)
	var meals []uint
	for d := 1; d <= 3; d++ {
		meals = append(meals, s.mealAt(d, "Обед", "13:00", s.pastaID, 4).ID)
	}
	other := s.mealAt(4, "Ужин", "19:00", s.soupID, 2)
	var wg sync.WaitGroup
	run := func(f func()) { wg.Add(1); go func() { defer wg.Done(); f() }() }
	for i := range 6 {
		run(s.sync)
		run(func() { s.do(req{method: "GET", path: "/admin/api/stock", token: s.o.Token, org: s.o.Org}) })
		run(func() {
			s.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%d/servings", meals[i%3]), token: s.o.Token, org: s.o.Org,
				body: map[string]any{"servings": 2 + i%2*2}})
		})
		run(func() {
			s.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/stock/%d/meal", p[i%3]), token: s.o.Token, org: s.o.Org,
				body: map[string]any{"task_id": other.ID, "replace_recipe_id": s.soupID}})
		})
	}
	wg.Wait()
	s.sync()
	s.sync()
	if err := s.broken(); err != "" {
		t.Error(err)
	}
}

// broken — нарушенное правило 4.1 (1, 2, 5, 6, 7, 8) или пусто.
func (s *baseHome) broken() string {
	s.t.Helper()
	var list []models.Batch
	s.db.Where("organization_id = ?", s.o.Org).Order("id").Find(&list)
	link := features.PrepLink(s.o.Org)
	groups := map[[2]uint][]models.Batch{}
	for _, b := range list {
		if (b.BaseTaskID == nil) != (b.BaseRecipeID == nil) || b.State == models.BatchBase && b.BaseTaskID == nil {
			return fmt.Sprintf("половина брони: %+v", b)
		}
		if b.BaseTaskID == nil {
			continue
		}
		if b.EatTaskID != 0 {
			return fmt.Sprintf("и в еде, и отложена: %+v", b)
		}
		if !link {
			return fmt.Sprintf("бронь без флага: %+v", b)
		}
		k := [2]uint{*b.BaseTaskID, *b.BaseRecipeID}
		groups[k] = append(groups[k], b)
	}
	for k, g := range groups {
		var st models.ScheduleTask
		if s.db.Preload("Recipes").Limit(1).Find(&st, k[0]); st.ID == 0 {
			return fmt.Sprint("бронь за удалённой едой ", k)
		}
		if st.Completed {
			continue
		}
		var day time.Time
		s.db.Raw("SELECT date FROM daily_schedules WHERE id = ?", st.ScheduleID).Scan(&day)
		if day.Format(time.DateOnly) < clock.OrgToday(s.db, s.o.Org).Format(time.DateOnly) {
			continue
		}
		if !slices.ContainsFunc(st.Recipes, func(r models.Recipe) bool { return r.ID == k[1] }) {
			return fmt.Sprint("блюда в еде нет ", k)
		}
		need := st.Servings
		sum, least := models.Halves(0), models.Halves(1000)
		for _, b := range g {
			sum, least = sum+b.Servings, min(least, b.Servings)
			if b.State == models.BatchPlanned {
				var c models.Cook
				s.db.First(&c, b.CookID)
				if c.State != models.CookPlanned || c.NotDoneAt != nil || c.Date.Format(time.DateOnly) > day.Format(time.DateOnly) {
					return fmt.Sprintf("бронь из несостоявшейся готовки %+v", c)
				}
			}
		}
		if sum < need || sum-need >= least {
			return fmt.Sprintf("еда %d: нужно %d, отложено %d, меньшая %d", k[0], need, sum, least)
		}
	}
	before := s.stamps()
	if err := s.db.Exec("SELECT 1").Error; err != nil {
		return err.Error()
	}
	s.sync()
	if after := s.stamps(); after != before {
		return "вторая сверка что-то изменила"
	}
	return ""
}

func (s *baseHome) stamps() string {
	var rows []string
	s.db.Raw("SELECT id || ' ' || state || ' ' || updated_at || ' ' || COALESCE(base_task_id, 0) FROM batches WHERE organization_id = ? ORDER BY id", s.o.Org).Scan(&rows)
	return strings.Join(rows, "\n")
}

// Случайные последовательности действий (03-тесты, 4.1). Дом на все прогоны один, seed печатаем.
func TestBasesRandomWalk(t *testing.T) {
	seeds, steps := 15, 40
	if n, err := strconv.Atoi(os.Getenv("BASES_SEEDS")); err == nil { // полный прогон — BASES_SEEDS=200, минут пять
		seeds = n
	}
	s := newBases(t, "base-walk")
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{s.sauceID, s.pastaID}).Update("kid_ok", true)
	s.putKitchen(k5())
	t0 := clock.Now()
	for seed := range seeds {
		clock.Now = func() time.Time { return t0 }
		on := features.SetPrepLinkHomes(s.o.Org)
		for _, q := range []string{"DELETE FROM batches WHERE organization_id = ?", "DELETE FROM cooks WHERE organization_id = ?",
			"DELETE FROM meal_recipes WHERE schedule_task_id IN (SELECT id FROM schedule_tasks WHERE organization_id = ?)",
			"DELETE FROM schedule_tasks WHERE organization_id = ? AND task_type = 'meal'",
			"DELETE FROM schedule_tasks WHERE organization_id = ? AND task_type = 'prep'",
			"DELETE FROM routine_day_decisions WHERE routine_id IN (SELECT id FROM routines WHERE organization_id = ?)",
			"DELETE FROM routine_skips WHERE routine_id IN (SELECT id FROM routines WHERE organization_id = ?)",
			"DELETE FROM routines WHERE organization_id = ?",
			"DELETE FROM shopping_needs WHERE organization_id = ?", "DELETE FROM shopping_menu_dishes WHERE organization_id = ?",
			"DELETE FROM shopping_list_items WHERE organization_id = ?"} {
			if err := s.db.Exec(q, s.o.Org).Error; err != nil {
				t.Fatal(err)
			}
		}
		r := rand.New(rand.NewPCG(uint64(seed), 9))
		s.packs(3, 4, nil)
		s.packs(2, 3, map[string]any{"best_before": "2026-11-25"})
		s.packs(1, 1, map[string]any{"before_salt": true})
		s.prepDays(1, 4)
		prep := s.prepOn("2026-11-19")
		s.addCook(s.o, prep, map[string]any{"recipe_id": s.sauceID, "packs": 4, "pack_servings": 2})
		var cooks []uint
		s.db.Model(&models.Cook{}).Where("task_id = ?", prep).Pluck("id", &cooks)
		meals := []uint{s.mealAt(2, "Обед", "13:00", s.pastaID, 4).ID, s.mealAt(5, "Обед", "13:00", s.pastaID, 2).ID,
			s.kidMeal(3, "Обед малыша", "13:00", s.pastaID).ID}
		s.collect(s.o, 7)
		log := []string{}
		for range steps {
			m := meals[r.IntN(len(meals))]
			var ids []uint
			s.db.Model(&models.Batch{}).Where("organization_id = ? AND eat_task_id IS NULL AND state <> 'cancelled'", s.o.Org).Order("id").Pluck("id", &ids)
			id := uint(0)
			if len(ids) > 0 {
				id = ids[r.IntN(len(ids))]
			}
			before := s.menuNow()
			act, menuMoves := "", false
			hit := func(method, path string, body any) {
				w := s.do(req{method: method, path: path, token: s.o.Token, org: s.o.Org, body: body})
				act += fmt.Sprintf(" %s %s %v → %d;", method, path, body, w.Code)
				if w.Code >= 500 {
					t.Fatalf("seed %d: %s %s\n%s", seed, act, w.Body, strings.Join(log, "\n"))
				}
			}
			switch n := r.IntN(19); n {
			case 0, 1:
				from, to := s.pastaID, s.soupID
				if n == 1 {
					from, to = to, from
				}
				menuMoves = true
				hit("POST", fmt.Sprintf("/admin/api/tasks/%d/swap", m), map[string]any{"from_recipe_id": from, "to_recipe_id": to})
			case 2:
				hit("PUT", fmt.Sprintf("/admin/api/tasks/%d/servings", m), map[string]any{"servings": 1 + r.IntN(6)})
			case 3: // перенесли еду
				menuMoves = true
				var sc models.DailySchedule
				s.db.Where("organization_id = ? AND date = ?", s.o.Org, clock.OrgToday(s.db, s.o.Org).AddDate(0, 0, r.IntN(6))).Limit(1).Find(&sc)
				if sc.ID != 0 {
					s.db.Exec("UPDATE schedule_tasks SET schedule_id = ? WHERE id = ?", sc.ID, m)
				}
				act = fmt.Sprint("перенос ", m, " на ", sc.Date)
			case 4:
				if s.isDone(m) { // отмечена раньше: блюдо и порции с тех пор могли смениться
					break
				}
				before := s.heldNow(m)
				hit("POST", fmt.Sprintf("/helper/api/tasks/%d/complete", m), nil)
				if !s.isDone(m) { // день ещё не настал
					break
				}
				hit("POST", fmt.Sprintf("/helper/api/tasks/%d/uncomplete", m), nil)
				if after := s.heldNow(m); len(before) > 0 && !slices.Equal(before, after) && !s.pastMeal(m) {
					t.Fatalf("seed %d: «Готово» и «Снять»: %v → %v\n%s", seed, before, after, strings.Join(log, "\n"))
				}
			case 5:
				s.db.Exec("UPDATE schedule_tasks SET completed = NOT completed, completed_at = now() WHERE id = ?", m)
				act = fmt.Sprint("отметка ", m)
			case 6:
				if r.IntN(4) == 0 && len(meals) > 1 {
					menuMoves = true
					s.db.Exec("DELETE FROM meal_recipes WHERE schedule_task_id = ?", m)
					s.db.Exec("DELETE FROM schedule_tasks WHERE id = ?", m)
					meals = slices.DeleteFunc(meals, func(x uint) bool { return x == m })
					act = fmt.Sprint("удалили еду ", m)
				}
			case 7:
				hit("POST", fmt.Sprintf("/admin/api/stock/%d/close", id), map[string]any{"state": []string{"eaten", "discarded"}[r.IntN(2)]})
			case 8:
				hit("DELETE", fmt.Sprintf("/admin/api/batches/%d", id), nil)
			case 9:
				hit("POST", fmt.Sprintf("/admin/api/stock/%d/left", id), map[string]any{"servings_half": 1 + r.IntN(4)})
			case 10, 11:
				if len(cooks) > 0 {
					hit([]string{"POST", "DELETE"}[n-10], fmt.Sprintf("/admin/api/prep-cooks/%d/done", cooks[0]),
						map[string]any{"yield": 1 + r.IntN(8)})
				}
			case 12:
				if len(cooks) > 0 {
					hit("PUT", fmt.Sprintf("/admin/api/prep-cooks/%d", cooks[0]), map[string]any{"packs": 1 + r.IntN(6)})
				}
			case 13:
				if len(cooks) > 0 && r.IntN(4) == 0 {
					hit("DELETE", fmt.Sprintf("/admin/api/prep-cooks/%d", cooks[0]), nil)
				}
			case 17:
				hit("POST", fmt.Sprintf("/admin/api/tasks/%d/prep/move", prep), map[string]any{"date": []string{"2026-11-17", "2026-11-18", "2026-11-19", "2026-11-20"}[r.IntN(4)]})
			case 18:
				if r.IntN(4) == 0 {
					hit("POST", fmt.Sprintf("/admin/api/tasks/%d/prep/cancel", prep), nil)
				}
			case 14:
				if clock.Now().Sub(t0) < 4*24*time.Hour {
					now := clock.Now().AddDate(0, 0, 1)
					clock.Now = func() time.Time { return now }
					act = "следующий день"
				}
			case 15:
				off := features.SetPrepLinkHomes()
				s.sync()
				if e := s.broken(); e != "" {
					t.Fatalf("seed %d, флаг выключен: %s\n%s", seed, e, strings.Join(log, "\n"))
				}
				off()
				act = "флаг туда-обратно"
			case 16:
				s.packs(1, 4, nil)
				act = "ещё заготовка"
			}
			log = append(log, act)
			s.sync()
			if err := shopping.SyncNow(s.db, s.o.Org); err != nil {
				t.Fatal(err)
			}
			if e := s.broken(); e != "" {
				t.Fatalf("seed %d: %s\n%s", seed, e, strings.Join(log, "\n"))
			}
			if after := s.menuNow(); !menuMoves && after != before {
				t.Fatalf("seed %d: меню изменилось само:\n%s\n%s\n%s", seed, before, after, strings.Join(log, "\n"))
			}
		}
		on()
	}
}

func (s *baseHome) menuNow() string {
	var out []string
	s.db.Raw(`SELECT mr.schedule_task_id || '-' || mr.recipe_id FROM meal_recipes mr JOIN schedule_tasks st ON st.id = mr.schedule_task_id
		WHERE st.organization_id = ? ORDER BY 1`, s.o.Org).Scan(&out)
	return strings.Join(out, " ")
}

func (s *baseHome) isDone(task uint) bool {
	var t models.ScheduleTask
	s.db.First(&t, task)
	return t.Completed
}

func (s *baseHome) pastMeal(task uint) bool {
	var day time.Time
	s.db.Raw("SELECT ds.date FROM schedule_tasks t JOIN daily_schedules ds ON ds.id = t.schedule_id WHERE t.id = ?", task).Scan(&day)
	return day.Before(clock.OrgToday(s.db, s.o.Org))
}

// Рецепт-основу сам блюдом не ставит ни один автоматический путь, с флагом и без; руками — можно (P17-AC27).
// Положительный контроль — тот же рецепт обычным блюдом: путь его ставит.
func TestBaseNowhereAutomatic(t *testing.T) {
	const seeds = 5
	repeat := func(f func() []uint) (out []uint) {
		for range seeds {
			out = append(out, f()...)
		}
		return out
	}
	paths := []struct {
		name     string
		autoplan bool
		run      func(s *wareHome) []uint
	}{
		{"сборка и пересборка недели", true, func(s *wareHome) []uint { return repeat(func() []uint { return s.planned(wareNext) }) }},
		{"неделя с пакетом в запасе", true, func(s *wareHome) []uint {
			for range 3 {
				s.addPack(s.waffles, "freezer", map[string]any{"servings_half": 4})
			}
			return repeat(func() []uint { return s.planned(wareNext) })
		}},
		{"черновик после правки кухни", true, func(s *wareHome) []uint {
			p := s.build(wareNext, 0)
			s.db.Exec("UPDATE week_plan_slots SET recipe_id = NULL WHERE week_plan_id = ?", uint(p["id"].(float64)))
			if _, err := plans.SwapNoWare(s.db, s.o.Org); err != nil {
				s.t.Fatal(err)
			}
			var out []uint
			s.db.Raw("SELECT COALESCE(recipe_id, 0) FROM week_plan_slots WHERE week_plan_id = ?", uint(p["id"].(float64))).Scan(&out)
			return append(out, s.planned(wareNext)...)
		}},
		{"день без автоплана", false, func(s *wareHome) []uint {
			out := s.inDays()
			var r models.Routine
			s.db.Preload("Dishes").First(&r, uint(s.routine))
			return append(out, repeat(func() []uint {
				if rec := routines.PickRecipe(s.db, r, r.Dishes[0], clock.OrgToday(s.db, s.o.Org).AddDate(0, 0, 20), nil); rec != nil {
					return []uint{rec.ID}
				}
				return nil
			})...)
		}},
		{"пустые блюда дней", false, func(s *wareHome) []uint {
			return repeat(func() []uint { s.clearDays(); routines.FillRecipes(s.db, s.o.Org); return s.inDays() })
		}},
		{"завели день с пакетом в запасе", false, func(s *wareHome) []uint {
			for range 3 {
				s.addPack(s.waffles, "freezer", map[string]any{"servings_half": 4})
			}
			return repeat(func() []uint { s.clearDays(); routines.EnsureDays(s.db, s.o.Org, 5); return s.inDays() })
		}},
		{"замена убранного рецепта", false, func(s *wareHome) []uint {
			omelette := s.recipeOfType("Омлет", "Яйца — 3 шт", uint(s.dinner))
			s.clearDays()
			tasks := s.db.Model(&models.ScheduleTask{}).Select("id").Where("organization_id = ?", s.o.Org)
			s.db.Exec("UPDATE task_dishes SET recipe_id = ? WHERE task_id IN (?)", omelette, tasks)
			s.db.Exec("INSERT INTO meal_recipes (schedule_task_id, recipe_id) SELECT id, ? FROM schedule_tasks WHERE organization_id = ?", omelette, s.o.Org)
			s.db.Exec("UPDATE schedule_tasks SET recipe_id = ? WHERE organization_id = ?", omelette, s.o.Org)
			s.rate(omelette, 1)
			return s.inDays()
		}},
		{"рецепты под продукты дома", false, func(s *wareHome) []uint {
			today := clock.OrgToday(s.db, s.o.Org)
			s.db.Create(&models.PantryItem{OrganizationID: s.o.Org, Product: "Яйца", Key: pantry.Key("Яйца"), UseBy: &today, Source: "manual"})
			uses, err := pantry.RecipesUsing(s.db, s.o.Org, today)
			if err != nil {
				s.t.Fatal(err)
			}
			var out []uint
			for _, u := range uses {
				out = append(out, u.RecipeID)
			}
			return out
		}},
	}
	base, err := kitchen.ParseBatch([]byte(strings.Replace(prepSauceBatch, `"vessels":[{"code":"pot","l_per_serving":0.45}]`, `"vessels":[]`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range paths {
		for _, flag := range []bool{false, true} {
			for _, isBase := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, флаг %v, основа %v", p.name, flag, isBase), func(t *testing.T) {
					s := newWareHome(t, fmt.Sprintf("bauto-%d-%v-%v", i, flag, isBase), waffle, p.autoplan)
					if flag {
						t.Cleanup(features.SetPrepLinkHomes(s.o.Org))
					}
					s.db.Model(&models.Recipe{}).Where("id = ?", s.waffles).Updates(map[string]any{"freezer_ok": true, "freezer_months": 3, "keeps_days": 3, "fridge_days": 3})
					if isBase {
						if err := s.db.Model(&models.Recipe{ID: s.waffles}).Select("Batch").Updates(models.Recipe{Batch: base}).Error; err != nil {
							t.Fatal(err)
						}
						s.clearDays()
						routines.FillRecipes(s.db, s.o.Org)
					}
					got := p.run(s)
					if isBase && !slices.Contains(got, s.shakshuka) {
						t.Errorf("путь ничего не поставил: %v", got)
					}
					if has := slices.Contains(got, s.waffles); has == isBase {
						t.Errorf("рецепт %d стоит: %v, рецепты %v", s.waffles, has, got)
					}
					if !isBase || i != 0 {
						return
					}
					e := s.build(wareNext, s.weekPlans(s.o, wareNext)["draft"].(map[string]any)["version"])
					e = s.must("POST", fmt.Sprintf("/week-plans/%.0f/edit", e["id"]), map[string]any{"version": e["version"], "action": "replace",
						"slot": slotOf(e, "2026-11-25")["key"], "recipe_id": s.waffles})
					if r := s.build(wareNext, e["version"]); slotOf(r, "2026-11-25")["recipe_name"] != "Вафли" {
						raw, _ := json.Marshal(slotOf(r, "2026-11-25"))
						t.Errorf("выбранное руками ушло: %s", raw)
					}
				})
			}
		}
	}
}

// P13-AC8, §4.3 с основами: перенос везёт бронь, раньше еды не пускает (after_meal), отмена снимает и называет еду.
func TestBasesPrepMove(t *testing.T) {
	s := newBases(t, "base-move")
	s.prepDays(2)
	s.putKitchen(k5())
	prep := s.prepOn("2026-11-17") // вт 12:30–14:00
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": s.sauceID, "packs": 6, "pack_servings": 2}); r["_code"] != 200 {
		t.Fatalf("соус: %v", r)
	}
	thu, sat := s.mealAt(3, "Обед", "13:00", s.pastaID, 4), s.mealAt(5, "Обед", "13:00", s.pastaID, 4)
	s.mealAt(2, "Ужин", "19:00", s.recipe("Рис", "Рис — 100 г"), 2) // среда тоже собрана в покупки
	held, second := s.held(thu.ID), s.held(sat.ID)
	if len(held) != 2 || len(second) != 2 {
		t.Fatalf("брони: %v %v", held, second)
	}
	s.collect(s.o, 7)
	s.wantShop("взяли", "Beef shoulder 1,8 кг; Tomatoes 2,4 кг; Лук 600 г; Кабачок 600 г; Пармезан 80 г; Паста 650 г; Рис 200 г")
	if got := s.moveDays(prep, ""); got != "16 17 18 19:after_meal 20:after_meal 21:after_meal 22:day_off" {
		t.Errorf("дни: %s", got)
	}
	s.moved("на среду", s.movePrep(prep, "2026-11-18", "10:00"), true)
	s.wantHeld("чт после переноса", thu.ID, held...)
	s.wantHeld("сб после переноса", sat.ID, second...)
	if b := s.base(thu.ID); b["prep_date"] != "2026-11-18" || b["planned"] != true {
		t.Errorf("заметка: %v", b)
	}
	s.wantShop("перенос покупки не меняет", "Beef shoulder 1,8 кг; Tomatoes 2,4 кг; Лук 600 г; Кабачок 600 г; Пармезан 80 г; Паста 650 г; Рис 200 г")
	s.packs(2, 4, nil) // на одну еду соус есть в запасе
	r := s.cancelPrep(prep)
	if r["_code"] != 200 || fmt.Sprint(r["meals_changed"]) != fmt.Sprintf("[map[date:2026-11-21 task_id:%d]]", sat.ID) || r["shopping_growth"] != true {
		t.Errorf("отмена: %v", r)
	}
	if a, b := s.held(thu.ID), s.held(sat.ID); len(a) != 2 || a[0] == held[0] || len(b) != 0 {
		t.Errorf("после отмены: %v %v", a, b)
	}
	if s.dishes(thu.ID) != "Паста" || s.dishes(sat.ID) != "Паста" {
		t.Error("блюда сменились")
	}
	s.wantShop("отменили", "Кабачок 600 г; Пармезан 80 г; Паста 650 г; Рис 200 г")
	s.collect(s.o, 7)
	s.wantShop("взяли из меню", "Beef shoulder 600 г; Tomatoes 800 г; Кабачок 600 г; Пармезан 80 г; Паста 650 г; Рис 200 г")
	if e := s.broken(); e != "" {
		t.Error(e)
	}
}

// ИИ-приложение видит то же: bases у еды и for_recipe_id у заготовки.
func TestMCPBases(t *testing.T) {
	m := newMCPCooks(t, "mcpbases")
	s := &baseHome{twice: m.twice}
	s.prepLink()
	s.sauceID = s.sauce()
	s.pastaID = s.pasta("Паста", "Beef shoulder — 150 г\nTomatoes — 200 г\nПаста — 80 г")
	p := s.packs(2, 4, nil)
	thu := s.mealAt(3, "Обед", "13:00", s.pastaID, 4)
	s.sync()
	check := func(name string, list []map[string]any, id string) {
		for _, x := range list {
			if x[id] == float64(thu.ID) {
				if b := objs(x["bases"]); len(b) != 1 || b[0]["for_recipe_id"] != float64(s.pastaID) || b[0]["packs"] != 2.0 {
					t.Errorf("%s: %v", name, x)
				}
				return
			}
		}
		t.Errorf("%s: еды нет", name)
	}
	check("get_menu", objs(m.ok(m.tok, "get_menu", map[string]any{"from": s.date(0), "days": 7})["meals"]), "task_id")
	check("get_day", objs(m.ok(m.all, "get_day", map[string]any{"date": s.date(3)})["tasks"]), "id")
	for _, x := range objs(m.ok(m.tok, "get_stock", nil)["packs"]) {
		if x["id"] == float64(p[0]) && x["for_recipe_id"] != float64(s.pastaID) {
			t.Errorf("get_stock: %v", x)
		}
	}
}
