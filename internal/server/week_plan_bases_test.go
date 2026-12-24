package server

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/shopping"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Основы в плане недели (B10): PB-21, KIT-22, P11-AC13, P17-AC27. План и брони в базе согласны после утверждения, замены,
// пересборки, переноса и отмены.

const thisWeek, nextWeek = "2026-11-16", "2026-11-23"

type basePlanHome struct {
	*baseHome
	wp         *wp
	dinnerType float64
}

// newBasePlan — дом с основами и автопланом: ужин пн–сб в 19:00 на 4 порции, готовка впрок по вторникам 12:30–14:30,
// бюджет 30 минут. Блюда ужина — «Паста» (100 минут или 15 из соуса) и «Суп» (20 минут).
func newBasePlan(t *testing.T, tag string, autoplan bool) *basePlanHome {
	b := newBases(t, tag)
	s := &basePlanHome{baseHome: b, wp: &wp{twice: b.twice}}
	b.putKitchen(k5())
	if autoplan {
		b.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "budget_min": 30})
	}
	s.dinnerType = b.dishType(b.o, "Ужин")
	s.wp.dinner = s.dinnerType
	twenty := 20
	b.db.Model(&models.Recipe{}).Where("organization_id = ?", b.o.Org).Update("dish_type_id", uint(s.dinnerType))
	b.db.Model(&models.Recipe{}).Where("id = ?", b.soupID).Update("active_min", &twenty)
	b.prepDays(2)
	b.db.Model(&models.Routine{}).Where("organization_id = ? AND kind = ?", b.o.Org, models.RoutinePrep).Update("duration_min", 120)
	b.db.Model(&models.ScheduleTask{}).Where("organization_id = ? AND task_type = ?", b.o.Org, models.TaskPrep).Update("duration", 120)
	s.dinners(4)
	return s
}

func (s *basePlanHome) dinners(servings int) {
	s.wp.routine = s.wp.twice.routine(s.wp.o, map[string]any{"kind": "food", "title": "Ужин", "repeat_kind": "weekdays",
		"weekdays": []int{1, 2, 3, 4, 5, 6}, "start_date": thisWeek, "time_mode": "exact", "times": []string{"19:00"},
		"assigned_to_user_id": s.wp.h.UserID, "dishes": []map[string]any{{"dish_type_id": s.dinnerType, "servings": servings}}})
}

func (s *basePlanHome) only(ids ...uint) {
	s.wp.db.Model(&models.Recipe{}).Where("organization_id = ? AND id NOT IN ?", s.wp.o.Org, ids).Update("is_active", false)
}

func (s *basePlanHome) org() uint { return s.wp.o.Org }

func (s *basePlanHome) approvedPlan(week string) *plans.Plan {
	s.wp.t.Helper()
	_, p, err := plans.Week(s.wp.db, s.org(), mustDay(week))
	if err != nil {
		s.wp.t.Fatal(err)
	}
	return p
}

func (s *basePlanHome) take(week string) {
	s.wp.t.Helper()
	s.wp.approve(s.wp.build(week, nil))
}

// sauces — задуманные готовки соуса в базе: «дата заготовок».
func (s *basePlanHome) sauces() string {
	var rows []models.Cook
	s.wp.db.Where("organization_id = ? AND recipe_id = ? AND prep AND state = ?", s.org(), s.sauceID, models.CookPlanned).Order("date, id").Find(&rows)
	var out []string
	for _, c := range rows {
		var n int64
		s.wp.db.Model(&models.Batch{}).Where("cook_id = ? AND state <> ?", c.ID, models.BatchCancelled).Count(&n)
		out = append(out, fmt.Sprint(c.Date.Format("02"), "×", n))
	}
	return strings.Join(out, " ")
}

// bases — «день порции» блюд из основы в плане.
func bases(p *plans.Plan) string {
	var out []string
	for _, c := range p.Core.Cooks {
		if c.Base != nil {
			out = append(out, fmt.Sprintf("%s:%g", c.Date.String()[8:], float64(c.Base.Halves)/2))
		}
	}
	return strings.Join(out, " ")
}

// agree — утверждённые планы согласны с бронями: у заведённой еды обещано ровно отложенное, у ещё не заведённых — не
// больше, чем свободно; готовка основы плана не задваивает готовку дня; минуты — сборки, только если основа есть.
func (s *basePlanHome) agree() string {
	if e := s.broken(); e != "" {
		return e
	}
	now := clock.Now().In(clock.OrgLocation(s.wp.db, s.org()))
	var free, promised models.Halves
	s.wp.db.Raw(`SELECT COALESCE(SUM(b.servings_half), 0)::int FROM batches b LEFT JOIN cooks c ON c.id = b.cook_id WHERE b.organization_id = ? AND b.recipe_id = ?
		AND b.base_task_id IS NULL AND b.eat_task_id IS NULL AND (b.state = 'in_stock' OR b.state = 'planned' AND c.date >= ?)`, s.org(), s.sauceID,
		clock.OrgToday(s.wp.db, s.org())).Scan(&free)
	for _, w := range []string{thisWeek, nextWeek} {
		p := s.approvedPlan(w)
		if p == nil {
			continue
		}
		for _, c := range p.Core.Cooks {
			at := c.Date.Time().Add(time.Duration(c.ReadyBy) * time.Minute)
			if c.Slot == nil {
				var n int64
				s.wp.db.Model(&models.Cook{}).Where("organization_id = ? AND prep AND recipe_id = ? AND date = ? AND state <> 'cancelled'", s.org(), c.RecipeID, c.Date.Time()).Count(&n)
				if c.RecipeID == s.sauceID && !c.Fixed && c.Date.String() >= now.Format(time.DateOnly) {
					if n > 0 {
						return fmt.Sprintf("%s: соус и в плане, и в дне: %+v", w, c)
					}
					for _, k := range c.Packs {
						free += models.Halves(k.Halves)
					}
				}
				continue
			}
			if c.Date.String() < now.Format(time.DateOnly) || c.Date.String() == now.Format(time.DateOnly) && at.Format("15:04") <= now.Format("15:04") {
				continue
			}
			if c.Base != nil && c.ActiveMin != 15 || c.Base == nil && c.RecipeID == s.pastaID && c.ActiveMin != 100 {
				return fmt.Sprintf("%s: минуты %+v", w, c)
			}
			if !slices.ContainsFunc(p.Core.Slots, func(sp weekplan.SlotPlan) bool { return sp.Key == *c.Slot && sp.Source.CookID == c.ID }) {
				if c.Base != nil {
					return fmt.Sprintf("%s: основа у готовки, чьё блюдо сменили: %+v", w, c)
				}
				continue
			}
			var made []models.ScheduleTask
			s.wp.db.Raw(`SELECT t.* FROM schedule_tasks t JOIN daily_schedules ds ON ds.id = t.schedule_id WHERE t.organization_id = ? AND ds.date = ? AND t.routine_id = ?`,
				s.org(), c.Date.Time(), c.Slot.RoutineID).Scan(&made)
			has := weekplan.Halves(0)
			if c.Base != nil {
				has = c.Base.Halves
			}
			if len(made) == 0 {
				promised += models.Halves(has)
				continue
			}
			if made[0].Completed {
				continue
			}
			var held models.Halves
			s.wp.db.Raw("SELECT COALESCE(SUM(servings_half), 0)::int FROM batches WHERE base_task_id = ? AND base_recipe_id = ?", made[0].ID, c.RecipeID).Scan(&held)
			if held != models.Halves(has) && !(held == 0 && c.Base != nil && strings.HasPrefix(c.Base.PrepCookID, "p:")) {
				return fmt.Sprintf("%s %s: в плане %d, отложено %d", w, c.Date, has, held)
			}
		}
	}
	if promised > free {
		return fmt.Sprintf("обещано %d, свободно %d", promised, free)
	}
	return ""
}

func (s *basePlanHome) want(name, sauces, week, base string) {
	s.wp.t.Helper()
	if got := s.sauces(); got != sauces {
		s.wp.t.Errorf("%s: соус %q, ждали %q", name, got, sauces)
	}
	if got := bases(s.approvedPlan(week)); got != base {
		s.wp.t.Errorf("%s: в плане из основы %q, ждали %q", name, got, base)
	}
	if e := s.agree(); e != "" {
		s.wp.t.Errorf("%s: %s", name, e)
	}
}

// PB-21, P14: соуса нет, пасту не успеть за 30 минут — план варит соус во вторник, и заготовки отложены едам.
func TestBasePlan(t *testing.T) {
	s := newBasePlan(t, "base-plan", true)
	s.only(s.pastaID, s.sauceID)
	s.take(thisWeek)
	s.want("утвердили", "17×6", thisWeek, "17:4 18:4 19:4")
	thu, dish := s.wp.dinnerOn("2026-11-19")
	if dish != "Паста" || len(s.heldNow(thu)) != 2 || s.base(thu)["planned"] != true {
		t.Errorf("четверг: %s %v %v", dish, s.heldNow(thu), s.base(thu))
	}
	version := s.approvedPlan(thisWeek).Row.Version
	for range 2 {
		plans.SyncFrom(s.wp.db, s.org())
	}
	if v := s.approvedPlan(thisWeek).Row.Version; v != version {
		t.Errorf("сверка без перемен меняет план: %d → %d", version, v)
	}
	if p := s.wp.build(thisWeek, nil); p["state"] != models.PlanApproved {
		t.Errorf("«Обновить меню» без перемен собрало черновик: %v", p["cooks"])
	}
	s.want("пересобрали", "17×6", thisWeek, "17:4 18:4 19:4")

	// Замена: заготовки четверга достаются пятнице.
	s.wp.db.Model(&models.Recipe{}).Where("id = ?", s.soupID).Update("is_active", true)
	s.wp.swap(thu, s.pastaID, s.soupID)
	s.want("в четверг суп", "17×6", thisWeek, "17:4 18:4 20:4")

	// Во вторник тоже суп: первая паста из соуса — в среду, и готовку впрок можно перенести на её утро.
	tueMeal, _ := s.wp.dinnerOn("2026-11-17")
	s.wp.swap(tueMeal, s.pastaID, s.soupID)
	s.want("и во вторник", "17×6", thisWeek, "18:4 20:4 21:4")
	tue := s.prepID("2026-11-17")
	s.moved("на среду", s.movePrep(tue, "2026-11-18", "10:00"), true)
	s.want("перенесли", "18×6", thisWeek, "18:4 20:4 21:4")

	// Соус убрали руками: план его не возвращает ни сверкой, ни сборкой.
	var cook models.Cook
	s.wp.db.Where("organization_id = ? AND recipe_id = ? AND state = ?", s.org(), s.sauceID, models.CookPlanned).First(&cook)
	s.wp.must("DELETE", fmt.Sprintf("/prep-cooks/%d", cook.ID), nil)
	s.want("убрали соус", "", thisWeek, "")
	s.wp.build(thisWeek, nil)
	s.want("и пересобрали", "", thisWeek, "")

	// Соус положили в запас: собирают ближайшую пасту.
	s.packs(2, 4, nil)
	s.sync()
	plans.SyncFrom(s.wp.db, s.org())
	s.want("две заготовки", "", thisWeek, "16:4")
}

func TestBasePlanCancelPrep(t *testing.T) {
	s := newBasePlan(t, "base-cancel", true)
	s.only(s.pastaID, s.sauceID)
	s.take(thisWeek)
	s.packs(2, 4, nil)
	if r := s.cancelPrep(s.prepID("2026-11-17")); r["_code"] != 200 {
		t.Fatal(r)
	}
	s.want("отменили", "", thisWeek, "16:4")
	plans.SyncFrom(s.wp.db, s.org())
	s.want("и сверили", "", thisWeek, "16:4")
}

// Две недели: заготовки, обещанные одной, вторая не берёт; дни следующей недели заводятся — обещание становится бронью.
func TestBasePlanWeeks(t *testing.T) {
	for _, order := range [][]string{{thisWeek, nextWeek}, {nextWeek, thisWeek}} {
		t.Run(order[0], func(t *testing.T) { basePlanWeeks(t, order) })
	}
}

func basePlanWeeks(t *testing.T, order []string) {
	s := newBasePlan(t, "base-weeks-"+order[0], true)
	s.only(s.pastaID, s.sauceID)
	s.wp.db.Exec("UPDATE routines SET active = false WHERE organization_id = ? AND kind = 'prep'", s.org())
	s.packs(8, 4, nil)
	for _, w := range order {
		s.take(w)
		if e := s.agree(); e != "" {
			t.Errorf("%v, утвердили %s: %s", order, w, e)
		}
	}
	if a, b := bases(s.approvedPlan(thisWeek)), bases(s.approvedPlan(nextWeek)); len(strings.Fields(a+" "+b)) < 4 {
		t.Errorf("%v: заготовок на четыре ужина, а из основы: %q и %q", order, a, b)
	}
	for i := range 5 {
		now := time.Date(2026, 11, 17+i, 7, 0, 0, 0, time.UTC)
		clock.Now = func() time.Time { return now }
		shopping.EnsureDays(s.wp.db, s.org())
		plans.SyncFrom(s.wp.db, s.org())
		if e := s.agree(); e != "" {
			t.Errorf("%v, %s: %s", order, now.Format(time.DateOnly), e)
		}
	}
}

// P17-AC27, KIT-22: мясорубки нет — без заготовок ни пасты, ни соуса; с заготовками паста стоит, пока их хватает.
func TestReadyNeedsNoWare(t *testing.T) {
	for packs, want := range map[int]int{0: 0, 1: 0, 2: 1, 5: 2} {
		t.Run(fmt.Sprint(packs), func(t *testing.T) { readyNeedsNoWare(t, packs, want) })
	}
}

func readyNeedsNoWare(t *testing.T, packs, want int) {
	s := newBasePlan(t, fmt.Sprint("base-ware-", packs), true)
	k := k5()
	k["items"] = []string{"scale"}
	s.putKitchen(k)
	s.wp.db.Model(&models.Recipe{}).Where("id IN ?", []uint{s.pastaID, s.sauceID}).Update("needs", `[["meat_grinder","food_processor"]]`)
	s.wp.db.Model(&models.Recipe{}).Where("id = ?", s.pastaID).Update("rating", 5)
	s.packs(packs, 4, nil)
	s.take(thisWeek)
	n := 0
	for _, r := range planRecipes(s.approvedPlan(thisWeek).Core) {
		if r == s.sauceID {
			t.Errorf("%d заготовок: план варит соус без мясорубки", packs)
		}
		if r == s.pastaID {
			n++
		}
	}
	if n /= 2; n > want || want > 0 && n == 0 { // рецепт слота и рецепт готовки
		t.Errorf("%d заготовок: паст %d, хватает на %d", packs, n, want)
	}
	if e := s.agree(); e != "" {
		t.Error(e)
	}
}

// Рецепт уже стоял в утверждённом плане и стал основой: правка недели не падает, на его месте — другое блюдо.
func TestBasePlanRecipeBecomesBase(t *testing.T) {
	s := newBasePlan(t, "base-became", true)
	batch := map[string]any{}
	s.wp.db.Model(&models.Recipe{}).Select("batch").Where("id = ?", s.sauceID).Take(&batch)
	s.wp.db.Model(&models.Recipe{}).Where("id = ?", s.sauceID).Updates(map[string]any{"batch": nil, "active_min": 10, "rating": 5})
	s.only(s.sauceID, s.soupID)
	s.take(nextWeek)
	if !slices.Contains(planRecipes(s.approvedPlan(nextWeek).Core), s.sauceID) {
		t.Fatal("план не поставил рецепт блюдом")
	}
	s.wp.db.Model(&models.Recipe{}).Where("id = ?", s.sauceID).Update("batch", batch["batch"])
	p := s.approvedPlan(nextWeek)
	k := p.Core.Slots[0].Key
	if _, _, err := plans.EditPlan(s.wp.db, s.org(), p.Row.ID, p.Row.Version, plans.Edit{Action: "replace", Slot: k, RecipeID: s.soupID}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(planRecipes(s.approvedPlan(nextWeek).Core), s.sauceID) {
		t.Error("основа осталась блюдом")
	}
}

// Дом без флага пачки: ни готовки основ, ни минут сборки, ни пометки в плане.
func TestBasePlanFlagOff(t *testing.T) {
	s := newBasePlan(t, "base-off", true)
	t.Cleanup(features.SetPrepLinkHomes())
	s.only(s.pastaID)
	s.packs(4, 4, nil)
	s.take(thisWeek)
	var n int64
	s.wp.db.Raw(`SELECT count(*) FROM week_plan_cooks c JOIN week_plans w ON w.id = c.week_plan_id WHERE w.organization_id = ? AND (c.base <> '' OR c.recipe_id = ? AND c.active_min <> 100)`,
		s.org(), s.pastaID).Scan(&n)
	if n != 0 || s.sauces() != "" {
		t.Errorf("без флага: %d готовок из основы, соус %q", n, s.sauces())
	}
}

// Случайные правки: план и брони согласны после каждой. BASE_PLAN_SEEDS — сколько прогонов.
func TestBasePlanWalk(t *testing.T) {
	seeds := 3
	if n, err := strconv.Atoi(os.Getenv("BASE_PLAN_SEEDS")); err == nil {
		seeds = n
	}
	for seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { basePlanWalk(t, seed) })
	}
}

func basePlanWalk(t *testing.T, seed int) {
	s := newBasePlan(t, fmt.Sprint("base-pwalk-", seed), true)
	r := rand.New(rand.NewPCG(uint64(seed), 10))
	s.packs(r.IntN(6), 3+r.IntN(2), nil)
	s.take(thisWeek)
	var log []string
	hit := func(method, path string, body any) {
		w := s.wp.do(req{method: method, path: "/admin/api" + path, token: s.wp.o.Token, org: s.org(), body: body})
		log = append(log, fmt.Sprint(method, " ", path, " ", body, " → ", w.Code))
		if w.Code >= 500 {
			t.Fatalf("seed %d: %s\n%s", seed, w.Body, strings.Join(log, "\n"))
		}
	}
	for range 14 {
		var meals, cooks, preps, packs []uint
		today := clock.OrgToday(s.wp.db, s.org())
		s.wp.db.Raw(`SELECT t.id FROM schedule_tasks t JOIN daily_schedules ds ON ds.id = t.schedule_id WHERE t.organization_id = ? AND t.task_type = 'meal' AND ds.date > ? ORDER BY t.id`, s.org(), today).Scan(&meals)
		s.wp.db.Raw(`SELECT t.id FROM schedule_tasks t JOIN daily_schedules ds ON ds.id = t.schedule_id WHERE t.organization_id = ? AND t.task_type = 'prep' AND ds.date >= ? ORDER BY t.id`, s.org(), today).Scan(&preps)
		s.wp.db.Raw("SELECT id FROM cooks WHERE organization_id = ? AND prep AND state = 'planned' ORDER BY id", s.org()).Scan(&cooks)
		s.wp.db.Raw("SELECT id FROM batches WHERE organization_id = ? AND state IN ('in_stock', 'base') ORDER BY id", s.org()).Scan(&packs)
		pickID := func(l []uint) uint {
			if len(l) == 0 {
				return 0
			}
			return l[r.IntN(len(l))]
		}
		switch r.IntN(12) {
		case 0, 1:
			from, to := s.pastaID, s.soupID
			if r.IntN(2) == 0 {
				from, to = to, from
			}
			hit("POST", fmt.Sprintf("/tasks/%d/swap", pickID(meals)), map[string]any{"from_recipe_id": from, "to_recipe_id": to})
		case 2:
			hit("PUT", fmt.Sprintf("/tasks/%d/servings", pickID(meals)), map[string]any{"servings": 1 + r.IntN(6)})
		case 3:
			hit("POST", fmt.Sprintf("/tasks/%d/prep/move", pickID(preps)), map[string]any{"date": []string{"2026-11-18", "2026-11-19", "2026-11-20"}[r.IntN(3)]})
		case 4:
			if r.IntN(3) == 0 {
				hit("POST", fmt.Sprintf("/tasks/%d/prep/cancel", pickID(preps)), nil)
			}
		case 5:
			hit("DELETE", fmt.Sprintf("/prep-cooks/%d", pickID(cooks)), nil)
		case 6:
			hit("PUT", fmt.Sprintf("/prep-cooks/%d", pickID(cooks)), map[string]any{"packs": 1 + r.IntN(6)})
		case 7:
			hit("POST", fmt.Sprintf("/stock/%d/close", pickID(packs)), map[string]any{"state": "eaten"})
		case 8:
			hit("DELETE", fmt.Sprintf("/batches/%d", pickID(packs)), nil) // «Вернуть в запас»
		case 9, 10: // пересобрать и утвердить, эту неделю или следующую
			week := []string{thisWeek, nextWeek}[r.IntN(2)]
			w := s.wp.do(req{method: "POST", path: "/admin/api/week-plans/build", token: s.wp.o.Token, org: s.org(), body: map[string]any{"week": week}})
			if log = append(log, fmt.Sprint("сборка ", week, " → ", w.Code)); w.Code >= 500 {
				t.Fatalf("seed %d: %s\n%s", seed, w.Body, strings.Join(log, "\n"))
			}
			if d, _, _ := plans.Week(s.wp.db, s.org(), mustDay(week)); d != nil {
				hit("POST", fmt.Sprintf("/week-plans/%d/approve", d.Row.ID), map[string]any{"version": d.Row.Version})
			}
		case 11:
			now := clock.Now().AddDate(0, 0, 1)
			if now.Day() < 21 {
				clock.Now = func() time.Time { return now }
				log = append(log, "следующий день")
			}
		}
		s.sync()
		shopping.EnsureDays(s.wp.db, s.org())
		plans.SyncFrom(s.wp.db, s.org())
		if e := s.agree(); e != "" {
			t.Fatalf("seed %d: %s\n%s", seed, e, strings.Join(log, "\n"))
		}
	}
}
