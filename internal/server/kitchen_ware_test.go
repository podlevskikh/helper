package server

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/pantry"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/scheduler"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Посуда и техника в подборе меню (Р11, Р23; 03-тесты 4.5, 4.6): завтрак пн–сб, «Вафли» (5★, нужна вафельница) и
// «Шакшука» (ничего не нужно). Вафельницы нет — вафли само не ставит никто.

const (
	wareNext = "2026-11-23"
	noWaffle = `{"items": ["meat_grinder", "scale"]}`
	waffle   = `{"items": ["meat_grinder", "scale", "waffle_maker"]}`
)

type wareHome struct {
	*wp
	waffles, shakshuka uint
}

// setKitchen — «Посуда и техника» дома сохранена такой.
func setKitchen(t *testing.T, db *gorm.DB, org uint, raw string) {
	t.Helper()
	data, err := kitchen.Equipment{}.Apply([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := db.Save(&models.KitchenEquipment{OrganizationID: org, Data: data, FilledAt: &now}).Error; err != nil {
		t.Fatal(err)
	}
}

func needWaffle(t *testing.T, db *gorm.DB, ids ...uint) {
	t.Helper()
	if err := db.Model(&models.Recipe{}).Where("id IN ?", ids).Update("needs", kitchen.Needs{{"waffle_maker"}}).Error; err != nil {
		t.Fatal(err)
	}
}

func newWareHome(t *testing.T, tag, equipment string, autoplan bool) *wareHome {
	s := &wareHome{wp: &wp{twice: newTwice(t, tag)}}
	if autoplan {
		s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	}
	s.dinner = s.dishType(s.o, "Завтрак")
	s.waffles = s.recipeOfType("Вафли", "Мука — 100 г\nЯйца — 2 шт", uint(s.dinner))
	s.shakshuka = s.recipeOfType("Шакшука", "Помидоры — 200 г\nЯйца — 2 шт", uint(s.dinner))
	s.db.Model(&models.Recipe{}).Where("id = ?", s.waffles).Update("rating", 5)
	needWaffle(t, s.db, s.waffles)
	setKitchen(t, s.db, s.o.Org, equipment)
	s.breakfast()
	return s
}

func (s *wareHome) breakfast() {
	s.routine = s.twice.routine(s.o, map[string]any{"kind": "food", "title": "Завтрак", "repeat_kind": "weekdays",
		"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{"10:00"},
		"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": s.dinner, "servings": 2}}})
}

func (s *wareHome) only(id uint) { // в доме остаётся один рецепт
	s.db.Model(&models.Recipe{}).Where("organization_id = ? AND id <> ?", s.o.Org, id).Update("is_active", false)
}

// planned — рецепты слотов и готовок черновика недели после сборки.
func (s *wareHome) planned(week string) []uint {
	s.t.Helper()
	w, _ := time.Parse(time.DateOnly, week)
	p, err := plans.Build(s.db, s.o.Org, w, 0)
	if err != nil {
		s.t.Fatal(err)
	}
	return planRecipes(p.Core)
}

func planRecipes(p weekplan.Plan) []uint {
	var out []uint
	for _, sp := range p.Slots {
		out = append(out, sp.RecipeID)
	}
	for _, c := range p.Cooks {
		out = append(out, c.RecipeID)
	}
	return out
}

// inDays — рецепты блюд дней с завтрашнего; clear убирает их (как день, заведённый без рецептов).
func (s *wareHome) inDays() []uint {
	var out []uint
	s.db.Raw(`SELECT COALESCE(td.recipe_id, 0) FROM task_dishes td JOIN schedule_tasks t ON t.id = td.task_id
		JOIN daily_schedules ds ON ds.id = t.schedule_id WHERE t.organization_id = ? AND ds.date > ? ORDER BY ds.date`,
		s.o.Org, clock.OrgToday(s.db, s.o.Org)).Scan(&out)
	return out
}

func (s *wareHome) clearDays() {
	tasks := s.db.Model(&models.ScheduleTask{}).Select("id").Where("organization_id = ?", s.o.Org)
	s.db.Exec("DELETE FROM meal_recipes WHERE schedule_task_id IN (?)", tasks)
	s.db.Exec("UPDATE task_dishes SET recipe_id = NULL WHERE task_id IN (?)", tasks)
	s.db.Exec("UPDATE schedule_tasks SET recipe_id = NULL WHERE organization_id = ?", s.o.Org)
}

// Вафли без вафельницы не ставит ни один автоматический путь; с вафельницей каждый путь их ставит (положительный
// контроль: иначе проверка пути ничего не значит).
func TestNoWareNowhereAutomatic(t *testing.T) {
	const seeds = 20
	repeat := func(f func() []uint) []uint {
		var out []uint
		for range seeds {
			out = append(out, f()...)
		}
		return out
	}
	paths := []struct {
		name     string
		autoplan bool
		flag     bool // проверить и дом с флагом пачки
		run      func(s *wareHome) []uint
	}{
		{"сборка и пересборка недели", true, true, func(s *wareHome) []uint {
			return repeat(func() []uint { return s.planned(wareNext) })
		}},
		{"день без автоплана", false, true, func(s *wareHome) []uint {
			out := s.inDays()
			var r models.Routine
			s.db.Preload("Dishes").First(&r, uint(s.routine))
			return append(out, repeat(func() []uint {
				rec := routines.PickRecipe(s.db, r, r.Dishes[0], clock.OrgToday(s.db, s.o.Org).AddDate(0, 0, 20), nil)
				if rec == nil {
					return []uint{0}
				}
				return []uint{rec.ID}
			})...)
		}},
		{"пустые блюда дней после правки рецептов", false, false, func(s *wareHome) []uint {
			return repeat(func() []uint { s.clearDays(); routines.FillRecipes(s.db, s.o.Org); return s.inDays() })
		}},
		{"меньше 48 часов, плана нет", true, false, func(s *wareHome) []uint {
			return repeat(func() []uint { s.clearDays(); routines.EnsureDays(s.db, s.o.Org, 2); return s.inDays()[:1] })
		}},
		{"меньше 48 часов, еды нет в утверждённом плане", true, false, func(s *wareHome) []uint {
			p := s.approve(s.build("2026-11-16", 0))
			day := clock.OrgToday(s.db, s.o.Org).AddDate(0, 0, 1)
			// Еда стоит в дне, а в плане и в распорядке на этот день её нет (перенесли сюда).
			for _, m := range []any{&models.WeekPlanSlot{}, &models.WeekPlanCook{}} {
				s.db.Where("week_plan_id = ? AND date = ?", uint(p["id"].(float64)), day).Delete(m)
			}
			s.db.Create(&models.RoutineSkip{RoutineID: uint(s.routine), Date: day})
			return repeat(func() []uint {
				s.clearDays()
				if err := plans.Sync(s.db, s.o.Org, day); err != nil {
					s.t.Fatal(err)
				}
				return s.inDays()[:1]
			})
		}},
		{"замена убранного рецепта", false, false, func(s *wareHome) []uint {
			omelette := s.recipeOfType("Омлет", "Яйца — 3 шт", uint(s.dinner))
			s.clearDays()
			tasks := s.db.Model(&models.ScheduleTask{}).Select("id").Where("organization_id = ?", s.o.Org)
			s.db.Exec("UPDATE task_dishes SET recipe_id = ? WHERE task_id IN (?)", omelette, tasks)
			s.db.Exec("INSERT INTO meal_recipes (schedule_task_id, recipe_id) SELECT id, ? FROM schedule_tasks WHERE organization_id = ?", omelette, s.o.Org)
			s.db.Exec("UPDATE schedule_tasks SET recipe_id = ? WHERE organization_id = ?", omelette, s.o.Org)
			s.rate(omelette, 1)
			return s.inDays()
		}},
		{"замена убранного рецепта в плане", true, false, func(s *wareHome) []uint {
			omelette := s.recipeOfType("Омлет", "Яйца — 3 шт", uint(s.dinner))
			p := s.build(wareNext, 0)
			s.db.Exec("UPDATE week_plan_slots SET recipe_id = ? WHERE week_plan_id = ? AND recipe_id IS NOT NULL", omelette, uint(p["id"].(float64)))
			s.db.Exec("UPDATE week_plan_cooks SET recipe_id = ? WHERE week_plan_id = ?", omelette, uint(p["id"].(float64)))
			s.rate(omelette, 1)
			var out []uint
			s.db.Raw("SELECT COALESCE(recipe_id, 0) FROM week_plan_slots WHERE week_plan_id = ?", uint(p["id"].(float64))).Scan(&out)
			return out
		}},
		{"пустое место утверждённого плана", true, false, func(s *wareHome) []uint {
			s.db.Model(&models.Recipe{}).Where("organization_id = ?", s.o.Org).Update("is_active", false)
			p := s.approve(s.build(wareNext, 0))
			s.db.Model(&models.Recipe{}).Where("organization_id = ?", s.o.Org).Update("is_active", true)
			plans.SyncFrom(s.db, s.o.Org)
			_, ok, err := plans.Week(s.db, s.o.Org, plans.Monday(time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)))
			if err != nil || ok == nil {
				s.t.Fatal(p["id"], err)
			}
			return planRecipes(ok.Core)
		}},
		{"рецепты под продукты дома", false, false, func(s *wareHome) []uint {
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
		{"старый генератор приёмов пищи", false, false, func(s *wareHome) []uint {
			var recs []models.Recipe
			s.db.Where("organization_id = ?", s.o.Org).Find(&recs)
			if err := s.db.Create(&models.MealTime{OrganizationID: s.o.Org, Name: "Полдник", DefaultTime: "16:00", FamilyMember: "all",
				Active: true, Recipes: recs}).Error; err != nil {
				s.t.Fatal(err)
			}
			if err := scheduler.NewScheduler(s.db).RefreshMeals(s.o.Org, 6); err != nil {
				s.t.Fatal(err)
			}
			for d := range 6 {
				_ = scheduler.NewScheduler(s.db).GenerateScheduleForOrgDate(s.o.Org, clock.OrgToday(s.db, s.o.Org).AddDate(0, 0, 10+d))
			}
			var out []uint
			s.db.Raw("SELECT COALESCE(recipe_id, 0) FROM schedule_tasks WHERE organization_id = ? AND title LIKE 'Полдник%'", s.o.Org).Scan(&out)
			return out
		}},
	}
	for i, p := range paths {
		for _, flag := range []bool{false, true} {
			if flag && !p.flag {
				continue
			}
			for _, equipment := range []string{noWaffle, waffle} {
				t.Run(fmt.Sprintf("%s, флаг %v, вафельница %v", p.name, flag, equipment == waffle), func(t *testing.T) {
					s := newWareHome(t, fmt.Sprintf("ware-%d-%v-%d", i, flag, len(equipment)), equipment, p.autoplan)
					if flag {
						t.Cleanup(features.SetPrepLinkHomes(s.o.Org))
					}
					got := p.run(s)
					if !slices.Contains(got, s.shakshuka) && equipment == noWaffle {
						t.Errorf("шакшуки нет, путь ничего не поставил: %v", got)
					}
					if has := slices.Contains(got, s.waffles); has != (equipment == waffle) {
						t.Errorf("%s: вафли (%d) стоят: %v, рецепты %v", equipment, s.waffles, has, got)
					}
				})
			}
		}
	}

	// Готовка впрок, вдвое, гарниры, детские части, запас: эталонные недели, половине рецептов нужна вафельница.
	t.Run("эталонные недели", func(t *testing.T) {
		e := newEnv(t, 1000)
		withNow(t, "2026-11-16T07:00:00Z")
		t.Cleanup(features.SetPrepLinkHomes(baselineFlagOrg))
		for _, equipment := range []string{noWaffle, waffle} {
			picked := 0
			for _, org := range []uint{baselineOrg, baselineFlagOrg} {
				tx := e.db.Begin()
				baselineHome(t, tx, org, false)
				var ids []uint
				for i := uint(0); i < 45; i += 2 {
					ids = append(ids, org*1000+100+i)
				}
				needWaffle(t, tx, ids...)
				setKitchen(t, tx, org, equipment)
				for _, week := range []string{"2026-11-16", "2026-11-23"} {
					w, _ := time.Parse(time.DateOnly, week)
					for range seeds {
						p, err := plans.Build(tx, org, w, 0)
						if err != nil {
							t.Fatal(err)
						}
						for _, sp := range p.Core.Slots {
							// Вторник заведён: показанное в дне остаётся (дом с флагом — тоже).
							if sp.Key.Date < weekplan.DateOf(2026, 11, 18) || sp.Source.Kind == weekplan.SourcePack || !slices.Contains(ids, sp.RecipeID) {
								continue
							}
							if picked++; equipment == noWaffle {
								t.Fatalf("дом %d: %s — рецепт %d без посуды, %v", org, sp.Key, sp.RecipeID, sp.Reasons)
							}
						}
						for _, c := range p.Core.Cooks {
							if equipment == noWaffle && c.Date >= weekplan.DateOf(2026, 11, 18) && slices.Contains(ids, c.RecipeID) {
								t.Fatalf("дом %d: готовка %s без посуды", org, c.ID)
							}
						}
					}
				}
				tx.Rollback()
			}
			if equipment == waffle && picked == 0 {
				t.Error("с вафельницей рецепты не ставятся: проверка ничего не значит")
			}
		}
	})

	t.Run("руками можно", func(t *testing.T) {
		s := newWareHome(t, "ware-hand", noWaffle, true)
		p := s.build(wareNext, 0)
		e := s.must("POST", fmt.Sprintf("/week-plans/%.0f/edit", p["id"]), map[string]any{"version": p["version"], "action": "replace",
			"slot": slotOf(p, "2026-11-25")["key"], "recipe_id": s.waffles})
		if sl := slotOf(e, "2026-11-25"); sl["recipe_name"] != "Вафли" {
			t.Fatalf("ручная замена: %v", sl)
		}
		if r := s.build(wareNext, e["version"]); slotOf(r, "2026-11-25")["recipe_name"] != "Вафли" {
			t.Errorf("пересборка убрала выбранное руками: %v", slots(r))
		}
	})
}

// В доме только вафли: место пустое с причиной и числом скрытых, событие — раз за сборку.
// Появилась вафельница — пустые места черновика заполняются (AC23).
func TestNoWareEmptyPlace(t *testing.T) {
	s := newWareHome(t, "ware-empty", noWaffle, true)
	s.only(s.waffles)
	p := s.build(wareNext, 0)
	for _, sl := range objs(p["slots"]) {
		var got map[string]any
		for _, r := range objs(sl["reasons"]) {
			if r["code"] == "no_kitchen_match" {
				got = r["params"].(map[string]any)
			}
		}
		if sl["recipe_id"] != nil || got == nil || got["hidden"] != 1.0 || got["dish_type_id"] != s.dinner {
			t.Errorf("слот %v: %v", sl["key"], sl["reasons"])
		}
	}
	var events []string
	s.db.Model(&models.AppEvent{}).Where("organization_id = ? AND name = 'slot_empty_ware'", s.o.Org).Pluck("props::jsonb ->> 'count'", &events)
	if len(events) != 1 || events[0] != "6" {
		t.Errorf("событие slot_empty_ware: %v", events)
	}
	n, err := plans.SwapNoWare(s.db, s.o.Org)
	if err != nil || n != 0 || s.weekPlans(s.o, wareNext)["draft"].(map[string]any)["version"] != 1.0 {
		t.Errorf("пустые места без перемен переписали черновик: %d %v", n, err)
	}
	setKitchen(t, s.db, s.o.Org, waffle)
	if n, err := plans.SwapNoWare(s.db, s.o.Org); err != nil || n != 1 {
		t.Fatalf("вафельница появилась: %d %v", n, err)
	}
	for _, sl := range objs(s.weekPlans(s.o, wareNext)["draft"].(map[string]any)["slots"]) {
		if sl["recipe_name"] != "Вафли" {
			t.Errorf("место не заполнилось: %v", sl)
		}
	}

}

// Пустое блюдо дня без автоплана: empty_reason, а с вафельницей — вафли.
func TestNoWareEmptyDay(t *testing.T) {
	d := newWareHome(t, "ware-empty-day", noWaffle, false)
	d.only(d.waffles)
	d.clearDays()
	reason := func() any { return findTask(d.dayTasks(d.o, "2026-11-18"), "Завтрак")["empty_reason"] }
	if got := reason(); got != "no_kitchen_match" {
		t.Errorf("причина пустого блюда дня: %v", got)
	}
	d.db.Model(&models.Recipe{}).Where("id = ?", d.waffles).Update("rating", 1)
	if got := reason(); got != nil {
		t.Errorf("подходящих рецептов нет и с посудой: %v", got)
	}
	d.db.Model(&models.Recipe{}).Where("id = ?", d.waffles).Update("rating", 5)
	setKitchen(t, d.db, d.o.Org, waffle)
	routines.FillRecipes(d.db, d.o.Org)
	if got := d.inDays(); slices.Contains(got, 0) || !slices.Contains(got, d.waffles) || reason() != nil {
		t.Errorf("дни после вафельницы: %v, причина %v", got, reason())
	}
}

// Р23: вафельницу убрали — в черновике меняются только незакреплённые вафли, версия +1; второй раз — ничего;
// утверждение со старой версией — 409.
func TestNoWareDraftSwap(t *testing.T) {
	for _, flag := range []bool{false, true} {
		t.Run(fmt.Sprintf("флаг %v", flag), func(t *testing.T) {
			s := newWareHome(t, fmt.Sprintf("ware-swap-%v", flag), waffle, true)
			if flag {
				t.Cleanup(features.SetPrepLinkHomes(s.o.Org))
			}
			for _, n := range []string{"Омлет", "Каша", "Сырники"} {
				s.recipeOfType(n, "Молоко — 100 мл", uint(s.dinner))
			}
			p := s.build(wareNext, 0)
			replace := func(date string, id uint) {
				p = s.must("POST", fmt.Sprintf("/week-plans/%.0f/edit", p["id"]), map[string]any{"version": p["version"], "action": "replace",
					"slot": slotOf(p, date)["key"], "recipe_id": id})
			}
			replace("2026-11-24", s.waffles) // закреплены руками
			replace("2026-11-26", s.waffles)
			p = s.must("POST", fmt.Sprintf("/week-plans/%.0f/edit", p["id"]), map[string]any{"version": p["version"], "action": "pin",
				"slot": slotOf(p, "2026-11-27")["key"]})
			// 26-го закрепление сняли, вафли остались: обычное блюдо черновика.
			s.db.Exec("UPDATE week_plan_slots SET pinned = false, fixed = false, reasons = '[]' WHERE week_plan_id = ? AND date = '2026-11-26'", uint(p["id"].(float64)))
			s.db.Exec("UPDATE week_plan_cooks SET fixed = false, mode = 'regular' WHERE week_plan_id = ? AND date = '2026-11-26'", uint(p["id"].(float64)))
			draft := func() map[string]any { return s.weekPlans(s.o, wareNext)["draft"].(map[string]any) }
			before := draft()
			if n, err := plans.SwapNoWare(s.db, s.o.Org); err != nil || n != 0 {
				t.Fatalf("вафельница есть, а черновик сменился: %d %v", n, err)
			}
			setKitchen(t, s.db, s.o.Org, noWaffle)
			if n, err := plans.SwapNoWare(s.db, s.o.Org); err != nil || n != 1 {
				t.Fatalf("черновик не сменился: %d %v", n, err)
			}
			after := draft()
			if after["version"] != before["version"].(float64)+1 {
				t.Errorf("версия %v → %v", before["version"], after["version"])
			}
			for _, sl := range objs(before["slots"]) {
				date := sl["key"].(map[string]any)["date"].(string)
				now := slotOf(after, date)
				unpinned := sl["recipe_name"] == "Вафли" && sl["pinned"] != true
				if unpinned == (now["recipe_name"] == sl["recipe_name"]) || now["recipe_name"] == nil || now["pinned"] != sl["pinned"] {
					t.Errorf("%s: было %v (закреплено %v), стало %v", date, sl["recipe_name"], sl["pinned"], now["recipe_name"])
				}
			}
			if slotOf(after, "2026-11-24")["recipe_name"] != "Вафли" || slotOf(after, "2026-11-26")["recipe_name"] == "Вафли" {
				t.Errorf("закреплённое и обычное: %v", slots(after))
			}
			if n, err := plans.SwapNoWare(s.db, s.o.Org); err != nil || n != 0 || draft()["version"] != after["version"] {
				t.Errorf("повторный вызов: %d %v, версия %v", n, err, draft()["version"])
			}
			if r := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/approve", p["id"]), map[string]any{"version": before["version"]}); r["_code"] != 409 {
				t.Errorf("утвердили старую версию: %v", r)
			}
		})
	}
}

// Утверждённая неделя и заведённые дни не меняются: у вафель — missing; у прошедшего, отмеченного и готового из запаса
// его нет, как и в доме без посуды.
func TestNoWareApprovedKeepsDishes(t *testing.T) {
	s := newWareHome(t, "ware-approved", waffle, true)
	s.only(s.waffles)
	p := s.approve(s.build(wareNext, 0))
	withNow(t, "2026-11-23T05:00:00Z")
	routines.EnsureDays(s.db, s.o.Org, 6)
	setKitchen(t, s.db, s.o.Org, noWaffle)
	s.db.Model(&models.Recipe{}).Where("organization_id = ?", s.o.Org).Update("is_active", true)
	if n, err := plans.SwapNoWare(s.db, s.o.Org); err != nil || n != 0 {
		t.Fatalf("утверждённая неделя: %d %v", n, err)
	}
	plans.SyncFrom(s.db, s.o.Org)
	now := s.weekPlans(s.o, wareNext)["approved"].(map[string]any)
	if fmt.Sprint(slots(now)) != fmt.Sprint(slots(p)) {
		t.Errorf("утверждённая неделя сменилась: %v → %v", slots(p), slots(now))
	}
	missing := func(date string) any {
		tk := findTask(s.dayTasks(s.o, date), "Завтрак")
		if tk == nil {
			t.Fatalf("%s: нет завтрака", date)
		}
		d := objs(tk["dishes"])[0]
		if uint(d["recipe_id"].(float64)) != s.waffles {
			t.Errorf("%s: в дне %v", date, d)
		}
		return d["missing"]
	}
	if got := fmt.Sprint(missing("2026-11-24")); got != "[[waffle_maker]]" {
		t.Errorf("missing: %s", got)
	}
	s.complete(uint(findTask(s.dayTasks(s.o, "2026-11-23"), "Завтрак")["id"].(float64)), true)
	if got := missing("2026-11-23"); got != nil {
		t.Errorf("отмеченная еда: %v", got)
	}
	withNow(t, "2026-11-25T05:00:00Z")
	if got := missing("2026-11-24"); got != nil {
		t.Errorf("прошедший день: %v", got)
	}
	// Готовое из запаса уже приготовлено; из готовой основы посуда нужна только для сборки (С1).
	task := uint(findTask(s.dayTasks(s.o, "2026-11-26"), "Завтрак")["id"].(float64))
	c := models.Cook{OrganizationID: s.o.Org, RecipeID: s.waffles, RecipeName: "Вафли", TaskID: task, Date: clock.OrgToday(s.db, s.o.Org),
		Total: 4, State: models.CookCooked}
	s.db.Create(&c)
	best, pos := time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC), 1
	b := models.Batch{OrganizationID: s.o.Org, CookID: c.ID, RecipeID: s.waffles, Label: "Вафли", EatTaskID: task, Position: &pos,
		EatDate: time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC), Servings: 4, Place: models.PlaceFreezer, State: models.BatchCooked, BestBefore: &best}
	if err := s.db.Create(&b).Error; err != nil {
		t.Fatal(err)
	}
	if got := missing("2026-11-26"); got != nil {
		t.Errorf("готовое из запаса: %v", got)
	}
	base, err := kitchen.ParseBatch([]byte(strings.Replace(prepSauceBatch, `"vessels":[{"code":"pot","l_per_serving":0.45}]`, `"vessels":[]`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	s.db.Model(&models.Recipe{ID: s.shakshuka}).Select("Batch").Updates(models.Recipe{Batch: base})
	s.db.Model(&models.Recipe{}).Where("id = ?", s.waffles).Update("made_from", &kitchen.MadeFrom{BaseRecipeID: s.shakshuka, Servings: 2, Needs: kitchen.Needs{}})
	s.db.Model(&b).Updates(map[string]any{"recipe_id": s.shakshuka, "eat_task_id": nil, "position": nil, "state": models.BatchBase, "base_task_id": task, "base_recipe_id": s.waffles})
	t.Cleanup(features.SetPrepLinkHomes(s.o.Org))
	if got := missing("2026-11-26"); got != nil {
		t.Errorf("из выделенной основы: %v", got)
	}
	in, err := plans.SnapshotInput(s.db, s.o.Org, time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range in.Recipes {
		if want := r.ID == s.waffles; r.NoWare != want || r.BaseWareOK != want {
			t.Errorf("рецепт %d во входе ядра: с нуля нельзя %v, из основы можно %v", r.ID, r.NoWare, r.BaseWareOK)
		}
	}
	s.db.Delete(&b)
	if got := missing("2026-11-26"); fmt.Sprint(got) != "[[waffle_maker]]" {
		t.Errorf("основы больше нет: %v", got)
	}
	s.db.Model(&models.KitchenEquipment{}).Where("organization_id = ?", s.o.Org).Update("filled_at", nil)
	if got := missing("2026-11-26"); got != nil {
		t.Errorf("посуда не заполнена: %v", got)
	}
}
