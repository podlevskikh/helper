package plans

import (
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Сборка входа ядра (weekplan.Input) из базы: распорядок, календарь, рецепты, запас, дни заготовки, история,
// «Не ела», «Дома». Уже заведённые дни входят как есть: показанный рецепт закреплён (RT-68), готовки и пакеты в
// них — зафиксированы (H8). Свободны только блюда без рецепта, которые ждут план.

const dateFormat = time.DateOnly

func wdate(t time.Time) weekplan.Date { return weekplan.DateOf(t.Year(), t.Month(), t.Day()) }

func tdate(d weekplan.Date) time.Time { return d.Time() }

// wclock — "13:00" → время; пусто (без времени) — полночь.
func wclock(s string) weekplan.Clock {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0
	}
	return weekplan.At(t.Hour(), t.Minute())
}

// hhmm — время слота так, как его пишет задача дня ("" у еды без времени).
func hhmm(c weekplan.Clock, empty bool) string {
	if empty {
		return ""
	}
	return c.String()
}

// mealKey — еда дня: регулярная, дата, время задачи.
type mealKey struct {
	routine uint
	date    weekplan.Date
	at      string
}

func (k mealKey) slot(pos int) weekplan.SlotKey {
	return weekplan.SlotKey{RoutineID: k.routine, Date: k.date, Time: wclock(k.at), Position: pos}
}

// dayMeal — заведённая еда регулярной: задача, её блюда по номеру и что в них уже стоит из готовок и запаса.
type dayMeal struct {
	task   models.ScheduleTask
	date   weekplan.Date
	dishes map[int]*models.TaskDish
	eats   map[int]*models.Batch // часть или пакет, что кормит блюдо (planned/cooked/done)
}

// servings — порции блюда: свои у блюда или порции еды.
func (m *dayMeal) servings(pos int) models.Halves {
	if d := m.dishes[pos]; d != nil && d.Servings > 0 {
		return d.Servings
	}
	return menu.Servings(m.task)
}

// days — заведённые дни недели: еды регулярных по ключу, задачи по id, какие даты заведены.
type days struct {
	meals  map[mealKey]*dayMeal
	byTask map[uint]*dayMeal
	made   map[weekplan.Date]bool
	preps  map[weekplan.Date][]models.ScheduleTask
}

// loadDays читает заведённые дни [from, to] пачкой.
func loadDays(db *gorm.DB, org uint, from, to time.Time) (*days, error) {
	out := &days{meals: map[mealKey]*dayMeal{}, byTask: map[uint]*dayMeal{}, made: map[weekplan.Date]bool{},
		preps: map[weekplan.Date][]models.ScheduleTask{}}
	var scheds []models.DailySchedule
	if err := db.Where("organization_id = ? AND date BETWEEN ? AND ?", org, from, to).Find(&scheds).Error; err != nil {
		return nil, err
	}
	dateOf := map[uint]weekplan.Date{}
	ids := []uint{}
	for _, s := range scheds {
		d := wdate(s.Date.UTC())
		out.made[d] = true
		dateOf[s.ID] = d
		ids = append(ids, s.ID)
	}
	if len(ids) == 0 {
		return out, nil
	}
	var tasks []models.ScheduleTask
	// Задачи распорядков и разовые готовки впрок (NEW-07): без них план не видел разовую и не ставил в неё готовки.
	if err := db.Where("schedule_id IN ? AND (routine_id IS NOT NULL OR task_type = ?)", ids, models.TaskPrep).Order("id").
		Find(&tasks).Error; err != nil {
		return nil, err
	}
	taskIDs := []uint{}
	for _, t := range tasks {
		d := dateOf[t.ScheduleID]
		if t.TaskType == models.TaskPrep {
			out.preps[d] = append(out.preps[d], t)
			continue
		}
		m := &dayMeal{task: t, date: d, dishes: map[int]*models.TaskDish{}, eats: map[int]*models.Batch{}}
		k := mealKey{*t.RoutineID, d, t.Time}
		if out.meals[k] == nil { // копия задачи (гонка старой версии) — первая
			out.meals[k] = m
		}
		out.byTask[t.ID] = m
		taskIDs = append(taskIDs, t.ID)
	}
	if len(taskIDs) == 0 {
		return out, nil
	}
	var dishes []models.TaskDish
	if err := db.Where("task_id IN ?", taskIDs).Order("position, id").Find(&dishes).Error; err != nil {
		return nil, err
	}
	for i := range dishes {
		if m := out.byTask[dishes[i].TaskID]; m != nil && m.dishes[dishes[i].Position] == nil {
			m.dishes[dishes[i].Position] = &dishes[i]
		}
	}
	var eats []models.Batch
	if err := db.Where("eat_task_id IN ? AND state IN ?", taskIDs,
		[]string{models.BatchPlanned, models.BatchCooked, models.BatchDone, models.BatchEaten}).Order("id").Find(&eats).Error; err != nil {
		return nil, err
	}
	for i := range eats {
		m := out.byTask[eats[i].EatTaskID]
		if m == nil {
			continue
		}
		pos := m.positionOf(&eats[i])
		if pos != 0 && m.eats[pos] == nil {
			m.eats[pos] = &eats[i]
		}
	}
	return out, nil
}

// hasBatch — пакет id уже кормит какое-то блюдо еды.
func (m *dayMeal) hasBatch(id uint) bool {
	for _, b := range m.eats {
		if b != nil && b.ID == id {
			return true
		}
	}
	return false
}

// positionOf — номер блюда, которое кормит часть или пакет: свой номер, иначе блюдо с тем же рецептом или ссылкой.
func (m *dayMeal) positionOf(b *models.Batch) int {
	if b.Position != nil {
		return *b.Position
	}
	for pos, d := range m.dishes {
		if (d.BatchID != nil && *d.BatchID == b.ID) || (d.RecipeID != nil && *d.RecipeID == b.RecipeID && b.RecipeID != 0) {
			return pos
		}
	}
	return 0
}

// keyOf — слот блюда pos заведённой еды.
func (ds *days) keyOf(taskID uint, pos int) (weekplan.SlotKey, bool) {
	m := ds.byTask[taskID]
	if m == nil || m.task.RoutineID == nil {
		return weekplan.SlotKey{}, false
	}
	return mealKey{*m.task.RoutineID, m.date, m.task.Time}.slot(pos), true
}

// gathered — вход ядра и то, из чего он собран (для проекции и сверки).
type gathered struct {
	in    weekplan.Input
	days  *days
	rules Rules
	// slots — слоты недели по распорядку (заведённые и нет): ключ → регулярная.
	slots map[weekplan.SlotKey]models.Routine
	// shown — показанные блюда: рецепт стоит в заведённом дне (закреплён во входе).
	shown map[weekplan.SlotKey]uint
	// dbCooks — готовки базы, вошедшие во вход зафиксированными: id ядра → готовка.
	dbCooks map[string]models.Cook
	// at — время слота так, как его пишет задача дня.
	at times
	// needsSide — рецепты, заготовкам которых нужен гарнир (NEW-06, дома пачки).
	needsSide map[uint]bool
	// bases — основы дома со сроками с учётом вакууматора; linked — у дома есть блюда из основ (дома пачки, bases.go).
	bases  map[uint]models.Recipe
	linked bool
	// busy — что в дни готовки впрок этой недели уже ставят планы других недель.
	busy map[dayRecipeKey]bool
}

// seed — хеш (дом, неделя, версия) в пределах int64.
func seed(org uint, week time.Time, version int) uint64 {
	h := fnv.New64a()
	fmt.Fprintf(h, "%d|%s|%d", org, week.Format(dateFormat), version)
	return h.Sum64() &^ (1 << 63)
}

// gather — вход ядра для недели week (понедельник). pins — закреплённое в плане, но ещё не показанное в днях;
// skipPrep — дни заготовки, которых нет (С5: не состоялся и его пересобирают).
func gather(db *gorm.DB, org uint, week time.Time, version int, pins map[weekplan.SlotKey]uint, skipPrep map[weekplan.Date]bool) (*gathered, error) {
	week = clock.Day(week)
	end := week.AddDate(0, 0, 6)
	rules := LoadRules(db, org)
	loc := clock.OrgLocation(db, org)
	g := &gathered{rules: rules, slots: map[weekplan.SlotKey]models.Routine{}, shown: map[weekplan.SlotKey]uint{},
		dbCooks: map[string]models.Cook{}, at: times{}, bases: map[uint]models.Recipe{}, busy: map[dayRecipeKey]bool{}}
	g.in = weekplan.Input{Week: wdate(week), Rules: rules.core(models.KidStockOn(db, org), features.PrepLink(org)), Now: clock.Now(), Location: loc,
		Seed: seed(org, week, version), PrepLink: features.PrepLink(org)}
	ds, err := loadDays(db, org, week, end)
	if err != nil {
		return nil, err
	}
	g.days = ds

	var list []models.Routine
	if err := db.Preload("Dishes", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).
		Where("organization_id = ? AND active = ? AND kind IN ? AND start_date <= ?", org, true,
			[]string{models.RoutineFood, models.RoutinePrep}, end).Order("id").Find(&list).Error; err != nil {
		return nil, err
	}
	var skips []models.RoutineSkip
	if len(list) > 0 {
		ids := make([]uint, len(list))
		for i, r := range list {
			ids[i] = r.ID
		}
		db.Where("routine_id IN ? AND date BETWEEN ? AND ?", ids, week, end).Find(&skips)
	}
	skipped := map[string]bool{}
	for _, s := range skips {
		skipped[fmt.Sprint(s.RoutineID, "|", s.Date.UTC().Format(dateFormat))] = true
	}
	typeNames := map[uint]string{}
	var types []models.DishType
	db.Where("organization_id = ?", org).Find(&types)
	for _, t := range types {
		typeNames[t.ID] = t.Name
	}
	working := map[string]bool{}
	isWorking := func(uid uint, d time.Time) bool {
		k := fmt.Sprint(uid, "|", d.Format(dateFormat))
		w, ok := working[k]
		if !ok {
			w = calendar.IsWorking(db, org, uid, d)
			working[k] = w
		}
		return w
	}
	for d := week; !d.After(end); d = d.AddDate(0, 0, 1) {
		wd := wdate(d)
		for _, r := range list {
			if r.Kind == models.RoutinePrep {
				// Готовка впрок — с переносами: ушла из этого дня, пришла в него или сменила время (решение на день).
				// NEW-07: в день с разовой постоянной нет (routines не заводит) — день готовки впрок даёт разовая.
				at, who, ok := routines.PrepOn(db, r, d)
				if ok && !skipPrep[wd] && !(g.in.PrepLink && hasOneOffPrep(ds.preps[wd])) {
					g.in.PrepDays = append(g.in.PrepDays, prepDay(r, d, at, who, ds.preps[wd], isWorking))
				}
				continue
			}
			if !routines.DueByRule(r, d) || skipped[fmt.Sprint(r.ID, "|", d.Format(dateFormat))] {
				continue
			}
			who, ok := routines.Assignee(db, r, d)
			if !ok {
				continue
			}
			day := r.DishesOn(r.Dishes, d)
			std := routines.StandardServings(day)
			for _, at := range mealTimes(r, d, wd, ds) {
				mk := mealKey{r.ID, wd, at}
				made := ds.meals[mk]
				cook := who
				if made != nil && made.task.AssignedToUserID != nil {
					cook = *made.task.AssignedToUserID
				}
				// Заведённый день без этой еды (её удалили, «Не делать») или еда без этого блюда (блюдо убрали, в том
				// числе все) — слота нет: план его не держит, а не просит пересобрать неделю. Так же решает сверка (diff):
				// иначе она убирала бы слот каждые 10 минут, а gather возвращал.
				if ds.made[wd] && made == nil {
					continue
				}
				for _, dish := range day {
					if made != nil && made.dishes[dish.Position] == nil {
						continue
					}
					s := g.slot(r, dish, std, mk, made, typeNames, cook)
					g.slots[s.Key] = r
					g.at[s.Key] = at
					if p, ok := pins[s.Key]; ok && (s.Pin == 0 || s.Pin == p) {
						s.Pin, s.Shown = p, false // закреплено человеком
					}
					g.in.Slots = append(g.in.Slots, s)
				}
			}
		}
	}
	if g.in.PrepLink { // NEW-07: разовые готовки впрок (задача без распорядка) — тоже дни готовки впрок
		g.oneOffPrepDays(week, end, ds, skipPrep, isWorking)
	}
	if g.in.PrepLink && !approvedWeek(db, org, week) {
		weekplan.SoftenShown(&g.in) // CR-02: неделя не утверждена — блюда «уже в дне» план может сменить
	}
	if g.in.PrepLink {
		// CR-16: готовка впрок в конце прошлой недели кормит пн–ср этой (окно до d+3); меню следующей утверждено?
		if err := g.prevPrepDays(db, org, week, list, skipPrep, isWorking); err != nil {
			return nil, err
		}
		g.busyPrepDays(db, org, week)
		g.in.NextApproved = approvedWeek(db, org, week.AddDate(0, 0, 7))
	}
	if err := g.recipes(db, org); err != nil {
		return nil, err
	}
	if g.linked {
		g.madeDishes()
		if err := g.noBase(db, org); err != nil {
			return nil, err
		}
	}
	if err := g.stockAndCooks(db, org, week, end, skipPrep); err != nil {
		return nil, err
	}
	g.history(db, org, week)
	g.onHand(db, org)
	if g.in.PrepLink {
		// CR-06, П-5: заготовки — сначала в дни, когда готовит не помощница.
		db.Model(&models.Membership{}).Where("organization_id = ? AND role = ? AND status = ?", org, models.RoleHelper,
			models.MembershipActive).Order("user_id").Pluck("user_id", &g.in.Helpers)
	}
	return g, nil
}

// prepDay — день готовки впрок распорядка r в день d (at — его время в этот день): время и длительность — из заведённой задачи, если она есть.
func prepDay(r models.Routine, d time.Time, at string, who uint, made []models.ScheduleTask, isWorking func(uint, time.Time) bool) weekplan.PrepDay {
	dur := r.DurationMin
	for _, t := range made {
		if t.RoutineID != nil && *t.RoutineID == r.ID {
			at, dur = t.Time, models.PrepDuration(t)
			if t.AssignedToUserID != nil {
				who = *t.AssignedToUserID
			}
		}
	}
	if dur <= 0 {
		dur = models.DefaultPrepMin
	}
	return weekplan.PrepDay{Date: wdate(d), Start: wclock(at), DurationMin: dur, PersonID: who, Working: isWorking(who, d)}
}

// hasOneOffPrep — среди задач готовки впрок дня есть разовая (без распорядка).
func hasOneOffPrep(ts []models.ScheduleTask) bool {
	for _, t := range ts {
		if t.RoutineID == nil {
			return true
		}
	}
	return false
}

// oneOffPrepDays — разовые готовки впрок недели (NEW-07): задача типа prep без распорядка. В день, где уже есть
// постоянная, вторую не добавляем (её и не заводят).
func (g *gathered) oneOffPrepDays(week, end time.Time, ds *days, skipPrep map[weekplan.Date]bool, isWorking func(uint, time.Time) bool) {
	have := map[weekplan.Date]bool{}
	for _, p := range g.in.PrepDays {
		have[p.Date] = true
	}
	for d := week; !d.After(end); d = d.AddDate(0, 0, 1) {
		wd := wdate(d)
		if have[wd] || skipPrep[wd] {
			continue
		}
		if p, ok := oneOffPrepDay(d, ds.preps[wd], isWorking); ok {
			g.in.PrepDays = append(g.in.PrepDays, p)
			have[wd] = true
		}
	}
}

// oneOffPrepDay — день готовки впрок из первой несделанной разовой задачи дня d: её время, длительность и исполнитель.
func oneOffPrepDay(d time.Time, preps []models.ScheduleTask, isWorking func(uint, time.Time) bool) (weekplan.PrepDay, bool) {
	for _, t := range preps {
		if t.RoutineID != nil || t.Completed {
			continue
		}
		who := uint(0)
		if t.AssignedToUserID != nil {
			who = *t.AssignedToUserID
		}
		return weekplan.PrepDay{Date: wdate(d), Start: wclock(t.Time), DurationMin: models.PrepDuration(t),
			PersonID: who, Working: who == 0 || isWorking(who, d)}, true
	}
	return weekplan.PrepDay{}, false
}

// prevPrepDays — дни готовки впрок за 3 дня до недели (CR-16): их окно доходит до её пн–ср. Зовётся только в домах
// пачки. День с разовой готовкой впрок (NEW-07) — по разовой: постоянной в нём нет, готовки сверка кладёт в разовую.
func (g *gathered) prevPrepDays(db *gorm.DB, org uint, week time.Time, list []models.Routine,
	skipPrep map[weekplan.Date]bool, isWorking func(uint, time.Time) bool) error {
	from := week.AddDate(0, 0, -3)
	ds, err := loadDays(db, org, from, week.AddDate(0, 0, -1))
	if err != nil {
		return err
	}
	for d := from; d.Before(week); d = d.AddDate(0, 0, 1) {
		wd := wdate(d)
		if hasOneOffPrep(ds.preps[wd]) {
			if p, ok := oneOffPrepDay(d, ds.preps[wd], isWorking); ok && !skipPrep[wd] {
				g.in.PrepDays = append(g.in.PrepDays, p)
			}
			continue
		}
		for _, r := range list {
			if r.Kind != models.RoutinePrep || skipPrep[wd] {
				continue
			}
			if at, who, ok := routines.PrepOn(db, r, d); ok {
				g.in.PrepDays = append(g.in.PrepDays, prepDay(r, d, at, who, ds.preps[wd], isWorking))
			}
		}
	}
	return nil
}

// busyPrepDays — готовки, которые в эти дни готовки впрок уже ставит план другой недели (утверждённый, иначе
// черновик): их минуты и число — из вместимости дня (H6), чтобы две недели не переполнили одну готовку впрок.
func (g *gathered) busyPrepDays(db *gorm.DB, org uint, week time.Time) {
	if len(g.in.PrepDays) == 0 {
		return
	}
	dates := make([]time.Time, 0, len(g.in.PrepDays))
	for _, p := range g.in.PrepDays {
		dates = append(dates, tdate(p.Date))
	}
	var rows []struct {
		Date      time.Time
		Start     string
		RecipeID  uint
		ActiveMin int
		Week      time.Time
		State     string
	}
	db.Raw(`SELECT c.date, c.start, c.recipe_id, c.active_min, w.week, w.state FROM week_plan_cooks c JOIN week_plans w ON w.id = c.week_plan_id
		WHERE w.organization_id = ? AND w.week <> ? AND w.state IN ? AND c.slot_routine_id IS NULL AND c.fixed = false AND c.date IN ?`,
		org, week, []string{models.PlanDraft, models.PlanApproved}, dates).Scan(&rows)
	approved := map[time.Time]bool{}
	for _, r := range rows {
		if r.State == models.PlanApproved {
			approved[r.Week] = true
		}
	}
	for _, r := range rows {
		if r.State == models.PlanDraft && approved[r.Week] {
			continue // у той недели есть утверждённый план: считаем его
		}
		for i := range g.in.PrepDays {
			if p := &g.in.PrepDays[i]; p.Date == wdate(r.Date.UTC()) && p.Start == wclock(r.Start) {
				p.Busy++
				g.busy[dayRecipeKey{p.Date, r.RecipeID}] = true
				p.DurationMin -= r.ActiveMin
			}
		}
	}
}

// approvedWeek — у недели есть утверждённый план: блюда «уже в дне» план не двигает, только правила замены (CR-02).
func approvedWeek(db *gorm.DB, org uint, week time.Time) bool {
	var n int64
	db.Model(&models.WeekPlan{}).Where("organization_id = ? AND week = ? AND state = ?", org, week, models.PlanApproved).Count(&n)
	return n > 0
}

// mealTimes — времена еды рутины в день: по правилам и заведённые в днях вне них (еду с ручной заменой смена
// времени не трогает, routines.ClearFuture): план знает обе, иначе вечное «нужно пересобрать».
func mealTimes(r models.Routine, d time.Time, wd weekplan.Date, ds *days) []string {
	out := routines.SlotTimes(r, d)
	has := map[string]bool{}
	for _, at := range out {
		has[at] = true
	}
	var extra []string
	for k := range ds.meals {
		if k.routine == r.ID && k.date == wd && !has[k.at] {
			has[k.at] = true
			extra = append(extra, k.at)
		}
	}
	sort.Strings(extra)
	return append(out, extra...)
}

func firstTime(ts []string) string {
	if len(ts) == 0 {
		return ""
	}
	return ts[0]
}

// slot — спрос одного блюда еды. Заведённое блюдо с рецептом — показанное: закреплено (RT-68); блюдо, которое кормит
// часть или пакет, — зафиксировано готовкой или резервом пакета (их во вход кладёт stockAndCooks).
func (g *gathered) slot(r models.Routine, dish models.RoutineDish, std models.Halves, mk mealKey, made *dayMeal,
	typeNames map[uint]string, cook uint) weekplan.Slot {
	sv := dish.Servings
	if sv == 0 {
		sv = std
	}
	k := mk.slot(dish.Position)
	s := weekplan.Slot{Key: k, Servings: weekplan.Halves(sv), ForKid: r.ForKid, DishTypes: dish.DishTypes(),
		Feed: weekplan.Feed(r.FeedMode), CookID: cook, Meal: mealOf(typeNames[dish.DishTypeID], r.Title)}
	if s.Feed == "" {
		s.Feed = weekplan.FeedCook
	}
	if r.FeedFromRoutineID != nil {
		s.FeedFrom = *r.FeedFromRoutineID
	}
	// Детские завтрак и перекус «из запаса» без пакета — без готовки (PRD 5); обед малыша готовим.
	s.FallbackNoCook = r.ForKid && s.Feed == weekplan.FeedStock && s.Meal != weekplan.Lunch
	if r.ForKid && g.rules.kidSimple(tdate(mk.date)) {
		s.Feed, s.FallbackNoCook = weekplan.FeedNoCook, true // «Малыш на простом» (С5)
	}
	if made != nil {
		s.Servings = weekplan.Halves(made.servings(dish.Position))
		if d := made.dishes[dish.Position]; d != nil && d.RecipeID != nil && made.eats[dish.Position] == nil && d.BatchID == nil {
			s.Pin, s.Shown = *d.RecipeID, true
			g.shown[k] = *d.RecipeID
		}
	}
	return s
}

// mealOf — приём пищи по типу блюда или названию еды (нужен правилу «свежих ужинов»).
func mealOf(names ...string) weekplan.Meal {
	for _, n := range names {
		switch models.StandardDishType(n) {
		case "breakfast":
			return weekplan.Breakfast
		case "lunch":
			return weekplan.Lunch
		case "dinner":
			return weekplan.Dinner
		case "snack":
			return weekplan.Snack
		}
	}
	return ""
}

// freshDays — продукт свежий не дольше стольких дней — скоропорт для подбора (грибы, зелень, рыба, мясо, молочное).
const freshDays = 5

// recipes — рецепты дома с полями 8.4 и ключами продуктов (6.8).
func (g *gathered) recipes(db *gorm.DB, org uint) error {
	var list []models.Recipe
	if err := db.Where("organization_id = ?", org).Order("id").Find(&list).Error; err != nil {
		return err
	}
	ware := models.LoadKitchen(db, org)
	if ware.Filled && ware.FreezerCapacity != nil {
		used, err := freezerUsed(db, org)
		if err != nil {
			return err
		}
		room := max(0, *ware.FreezerCapacity-used)
		g.in.FreezerRoom = &room
	}
	for _, r := range list {
		w := weekplan.Recipe{ID: r.ID, Active: r.IsActive, ActiveMin: r.ActiveMin, PrepMin: r.PrepTime, CookMin: r.CookTime,
			MakeAhead: r.MakeAhead, FreezerOK: r.FreezerOK, KidOK: r.FeedsKid(), Audience: weekplan.Audience(r.Audience),
			Rating: r.Rating, Protein: r.Protein, Base: r.Base, Format: r.Format, Cuisine: r.Cuisine, Heavy: r.Heavy}
		w.NoWare, w.IsBase = !ware.Cookable(r.Needs), r.IsBase()
		w.BaseWareOK = r.MadeFrom != nil && ware.Cookable(r.MadeFrom.Needs)
		if r.DishTypeID != nil {
			w.DishTypeID = *r.DishTypeID
		}
		// Срок не задан — как у пакета (models.PackLimit): общий предел холодильника. Ядро читает 0 как «не в
		// холодильник», а заготовка (models.PlaceFor) кладёт часть на завтра в холодильник: без этого план и день расходятся.
		w.FridgeDays = models.FridgeDays
		if r.FridgeDays != nil {
			w.FridgeDays = *r.FridgeDays
		}
		if r.KeepsDays != nil {
			w.KeepsDays = *r.KeepsDays
		}
		if g.in.PrepLink {
			// П-1 (CR-03): одно окно порции — меньшее из «безопасно» и «вкусно»; «к столу» — 0, в холодильник не идёт.
			w.FridgeDays = models.PortionWindow(r.FridgeDays, r.KeepsDays, false)
		}
		w.FreezerMonths = models.FreezerMonthsDefault // и морозилка — как у пакета
		if r.FreezerMonths != nil && *r.FreezerMonths > 0 {
			w.FreezerMonths = *r.FreezerMonths
		}
		for _, t := range strings.Split(r.Tags, ",") {
			if t = strings.ToLower(strings.TrimSpace(t)); t != "" {
				w.Tags = append(w.Tags, t)
			}
		}
		seen := map[string]bool{}
		for _, n := range menu.DishNeeds(r) {
			if k := menu.Key(n.Name); k != "" && !seen[k] {
				seen[k] = true
				w.Products = append(w.Products, k)
				// Скоропорт (до 5 дней после покупки): закупка раз в неделю — его в начало недели, пачку — на 2–3 блюда.
				if d := menu.ShelfDays(n.Name, ""); d > 0 && d <= freshDays && !n.Pantry {
					if w.Fresh == nil {
						w.Fresh = map[string]int{}
					}
					w.Fresh[k] = d
				}
			}
		}
		if g.in.PrepLink && r.Servings > 0 {
			w.Yield = weekplan.Halves(2 * r.Servings) // NEW-09: остаток большой кастрюли — заготовками
		}
		g.in.Recipes = append(g.in.Recipes, w)
	}
	if g.in.PrepLink {
		types := map[uint]string{}
		var dts []models.DishType
		db.Where("organization_id = ?", org).Find(&dts)
		for _, t := range dts {
			types[t.ID] = t.Name
		}
		// CR-16: соус, маринад, фарш — к блюду меню; сырое — не в холодильник. NEW-06: гарниры и роль заготовок.
		g.needsSide = prepTraits(list, types, g.in.Recipes)
		g.links(list, ware)
	}
	return nil
}

// freezerUsed — сколько заготовок занимает морозилку дома: лежат сейчас (и те, что уже отданы еде) и задуманы готовками с
// сегодняшнего дня.
func freezerUsed(db *gorm.DB, org uint) (int, error) {
	var n int64
	err := db.Raw(`SELECT COUNT(*) FROM batches b LEFT JOIN cooks c ON c.id = b.cook_id
		WHERE b.organization_id = ? AND b.place = ? AND (b.state IN ? OR b.state = ? AND b.eat_task_id IS NULL AND c.date >= ?)`,
		org, models.PlaceFreezer, []string{models.BatchInStock, models.BatchBase, models.BatchCooked}, models.BatchPlanned,
		clock.OrgToday(db, org)).Scan(&n).Error
	return int(n), err
}

// stockAndCooks — пакеты запаса (с резервом за едой) и готовки базы, которые касаются недели: приготовленные и уже
// разложенные по дням не меняются (H8), их части держат свои слоты.
func (g *gathered) stockAndCooks(db *gorm.DB, org uint, week, end time.Time, skipPrep map[weekplan.Date]bool) error {
	var packs []models.Batch
	// NEW-06 (дома пачки): покупное без рецепта, но с типом блюда (пельмени) план тоже ставит в еду.
	withRecipe := "recipe_id <> 0"
	if g.in.PrepLink {
		withRecipe = "(recipe_id <> 0 OR dish_type_id IS NOT NULL)"
	}
	if err := db.Where("organization_id = ? AND best_before IS NOT NULL AND "+withRecipe+" AND state IN ?", org,
		[]string{models.BatchInStock, models.BatchPlanned}).Order("id").Find(&packs).Error; err != nil {
		return err
	}
	typeOf := map[uint]uint{}
	for _, r := range g.in.Recipes {
		typeOf[r.ID] = r.DishTypeID
	}
	cookDate := map[uint]time.Time{}
	var cookIDs []uint
	for _, p := range packs {
		if p.CookID != 0 {
			cookIDs = append(cookIDs, p.CookID)
		}
	}
	if len(cookIDs) > 0 {
		var cs []models.Cook
		db.Select("id", "date").Where("id IN ?", cookIDs).Find(&cs)
		for _, c := range cs {
			cookDate[c.ID] = c.Date
		}
	}
	elsewhere := map[uint]bool{}
	if g.in.PrepLink {
		// П-5: одна заготовка не стоит в двух неделях сразу — пакет, который уже взял план другой недели, не наш.
		// Только еды, которые ещё впереди: прошлая неделя, где пакет когда-то стоял, его не держит (иначе он залежится).
		today := clock.OrgToday(db, org)
		var ids []uint
		db.Table("week_plan_slots s").Joins("JOIN week_plans w ON w.id = s.week_plan_id").
			Where("w.organization_id = ? AND w.state IN ? AND w.week <> ? AND w.week >= ? AND s.date >= ? AND s.pack_id IS NOT NULL", org,
				[]string{models.PlanDraft, models.PlanApproved}, week, Monday(today), today).Distinct("s.pack_id").Pluck("s.pack_id", &ids)
		for _, id := range ids {
			elsewhere[id] = true
		}
	}
	if g.linked {
		if err := g.basePacks(db, org, week, elsewhere, skipPrep); err != nil {
			return err
		}
	}
	for _, p := range packs {
		if p.State == models.BatchPlanned && p.EatTaskID == 0 {
			continue // пакет ещё не приготовлен: его готовка входит ниже
		}
		if elsewhere[p.ID] && p.EatTaskID == 0 {
			continue
		}
		pk := weekplan.Pack{ID: p.ID, RecipeID: p.RecipeID, DishTypeID: typeOf[p.RecipeID], Halves: weekplan.Halves(p.Servings),
			Place: weekplan.Place(p.Place), BestBefore: wdate(p.BestBefore.UTC()), BeforeSalt: p.BeforeSalt}
		if g.in.PrepLink {
			if p.RecipeID == 0 && p.DishTypeID != nil {
				pk.DishTypeID = *p.DishTypeID
			}
			// «Что это в еде» человека; не сказали — у заготовки из рецепта по рецепту (NEW-06).
			pk.NeedsSide = p.MealRole == batches.RoleNeedsSide || p.MealRole == "" && g.needsSide[p.RecipeID]
		}
		made := p.CreatedAt
		if d, ok := cookDate[p.CookID]; ok {
			made = d
		}
		pk.CookedOn = wdate(made.UTC())
		if p.ThawedAt != nil {
			pk.TakenOut = *p.ThawedAt
		}
		if p.EatTaskID != 0 {
			k, ok := g.days.keyOf(p.EatTaskID, g.days.byTask[p.EatTaskID].positionOf(&p))
			if !ok {
				continue // в еде вне распорядка или вне недели: занят
			}
			pk.ReservedFor = &k
		}
		g.in.Stock = append(g.in.Stock, pk)
	}

	// Готовки, чья готовка или часть — в днях недели.
	var cooks []models.Cook
	if err := db.Where("organization_id = ? AND state <> ? AND date BETWEEN ? AND ?", org, models.CookCancelled,
		week.AddDate(0, 0, -7), end).Order("id").Find(&cooks).Error; err != nil {
		return err
	}
	for _, c := range cooks {
		if !c.Prep && c.TaskID == 0 {
			// Пакет «положили руками» (Запас → + Пакет, batches.AddPack): готовки ни в еде, ни в дне заготовки нет,
			// пакет уже во входе — в запасе, с резервом за едой. Готовкой он не вход: без своего дня ядро её не
			// пропустит (H9, QA 12.12.2026: «нужно пересобрать» после любого удаления и 500 у «Обновить меню»).
			continue
		}
		wc, ok := g.dbCook(db, c)
		if !ok {
			continue
		}
		if c.Prep && !g.hasPrep(wc.Date) {
			// День заготовки прошлой недели: его части в этой неделе — готовое, как зарезервированный пакет.
			g.in.Stock = append(g.in.Stock, g.partsAsPacks(db, c, wc)...)
			continue
		}
		g.in.Cooks = append(g.in.Cooks, wc)
		g.dbCooks[wc.ID] = c
	}
	if g.linked {
		g.withHolds()
	}
	return nil
}

func (g *gathered) hasPrep(d weekplan.Date) bool {
	for _, p := range g.in.PrepDays {
		if p.Date == d {
			return true
		}
	}
	return false
}

// partsAsPacks — части готовки дня заготовки вне недели как пакеты, зарезервированные за своими слотами (H8).
func (g *gathered) partsAsPacks(db *gorm.DB, c models.Cook, wc weekplan.Cook) []weekplan.Pack {
	var parts []models.Batch
	db.Where("cook_id = ? AND state <> ? AND eat_task_id IS NOT NULL", c.ID, models.BatchCancelled).Order("id").Find(&parts)
	var out []weekplan.Pack
	for i := range parts {
		p := &parts[i]
		m := g.days.byTask[p.EatTaskID]
		if m == nil {
			continue
		}
		k, ok := g.days.keyOf(p.EatTaskID, m.positionOf(p))
		if !ok {
			continue
		}
		out = append(out, weekplan.Pack{ID: p.ID, RecipeID: p.RecipeID, Halves: weekplan.Halves(p.Servings), Place: weekplan.Place(p.Place),
			BestBefore: k.Date, CookedOn: wc.Date, BeforeSalt: p.BeforeSalt, ReservedFor: &k})
	}
	return out
}

// dbCookID — id готовки базы во входе ядра.
func dbCookID(id uint) string { return "db:" + strconv.FormatUint(uint64(id), 10) }

// cookOf — кто готовит еду слота в этот день.
func (g *gathered) cookOf(k weekplan.SlotKey) uint {
	for i := range g.in.Slots {
		if g.in.Slots[i].Key == k {
			return g.in.Slots[i].CookID
		}
	}
	return 0
}

// minutes — минуты руками рецепта дома (как у готовок, которые ставит план).
func (g *gathered) minutes(recipe uint) int {
	for _, r := range g.in.Recipes {
		if r.ID == recipe {
			return r.Minutes()
		}
	}
	return 0
}

// dbCook — готовка базы в виде ядра: своя еда и части в слотах недели, пакеты в запас. Не касается недели — false.
// Минуты и кто готовит — как у готовок плана: иначе общий обед взрослых и малыша не попадает в бюджет дня.
func (g *gathered) dbCook(db *gorm.DB, c models.Cook) (weekplan.Cook, bool) {
	var parts []models.Batch
	if db.Where("cook_id = ? AND state <> ?", c.ID, models.BatchCancelled).Order("id").Find(&parts).Error != nil {
		return weekplan.Cook{}, false
	}
	w := weekplan.Cook{ID: dbCookID(c.ID), RecipeID: c.RecipeID, Mode: weekplan.Regular, Date: wdate(c.Date.UTC()),
		ReadyBy: wclock(c.ReadyBy), Total: weekplan.Halves(c.Total), ActiveMin: g.minutes(c.RecipeID)}
	// Основа в готовке впрок — заготовки без еды: план знает о ней, иначе поставил бы вторую партию. Если её же ставит
	// план другой недели, минуты уже вычтены (busyPrepDays).
	_, base := g.bases[c.RecipeID]
	base = base && g.linked && c.Prep
	touches := base && g.hasPrep(w.Date) && !g.busy[dayRecipeKey{w.Date, c.RecipeID}]
	if c.Prep {
		w.Mode = weekplan.Ahead
		for _, p := range g.in.PrepDays {
			if p.Date == w.Date {
				w.Start = p.Start
				w.ReadyBy = p.Start + weekplan.Clock(p.DurationMin)
				w.PersonID = p.PersonID
			}
		}
	} else if m := g.days.byTask[c.TaskID]; m != nil {
		for pos, d := range m.dishes {
			if d.RecipeID != nil && *d.RecipeID == c.RecipeID {
				if k, ok := g.days.keyOf(c.TaskID, pos); ok {
					w.Slot = &k
					w.Parts = append(w.Parts, weekplan.Part{Slot: k, Halves: weekplan.Halves(m.servings(pos)), Place: weekplan.Now})
					if _, in := g.slots[k]; in {
						touches = true
						w.PersonID = g.cookOf(k)
					}
				}
				break
			}
		}
		if w.ReadyBy == 0 && w.Slot != nil {
			w.ReadyBy = w.Slot.Time
		}
	}
	var sum weekplan.Halves
	for i := range parts {
		p := &parts[i]
		if p.EatTaskID == 0 {
			best := p.BestBefore
			if base && best == nil {
				limit := models.PackLimitIn(true, p.Place, clock.Day(c.Date.UTC()), g.bases[c.RecipeID], p.BeforeSalt)
				best = &limit
			}
			if best != nil {
				w.Packs = append(w.Packs, weekplan.NewPack{Halves: weekplan.Halves(p.Servings), Place: weekplan.Place(p.Place),
					BestBefore: wdate(best.UTC()), BeforeSalt: p.BeforeSalt})
			}
			continue
		}
		m := g.days.byTask[p.EatTaskID]
		if m == nil {
			continue
		}
		k, ok := g.days.keyOf(p.EatTaskID, m.positionOf(p))
		if !ok {
			continue
		}
		if _, in := g.slots[k]; in {
			touches = true
		}
		w.Parts = append(w.Parts, weekplan.Part{Slot: k, Halves: weekplan.Halves(p.Servings), Place: weekplan.Place(p.Place), BeforeSalt: p.BeforeSalt})
		if w.Mode == weekplan.Regular && m.task.RoutineID != nil && !g.slots[k].ForKid {
			w.Mode = weekplan.Twice
		}
	}
	if !touches {
		return weekplan.Cook{}, false
	}
	sort.SliceStable(w.Parts, func(i, j int) bool { return w.Parts[i].Slot.String() < w.Parts[j].Slot.String() })
	for _, p := range w.Parts {
		sum += p.Halves
	}
	for _, p := range w.Packs {
		sum += p.Halves
	}
	w.Total = sum
	if c.Prep && g.in.PrepLink {
		for _, r := range g.in.Recipes {
			if r.ID == c.RecipeID {
				w.ActiveMin = r.AheadMin(w.Total)
			}
		}
	}
	return w, true
}

// history — что ели последние 4 недели и «Не ела» за срок правила.
func (g *gathered) history(db *gorm.DB, org uint, week time.Time) {
	var rows []struct {
		RecipeID uint
		Date     time.Time
		ForKid   bool
	}
	db.Raw(`SELECT td.recipe_id, ds.date, COALESCE(r.for_kid, false) AS for_kid FROM task_dishes td
		JOIN schedule_tasks st ON st.id = td.task_id
		JOIN daily_schedules ds ON ds.id = st.schedule_id
		LEFT JOIN routines r ON r.id = st.routine_id
		WHERE st.organization_id = ? AND td.recipe_id IS NOT NULL AND ds.date >= ? AND ds.date < ?
		ORDER BY ds.date, td.recipe_id`, org, week.AddDate(0, 0, -28), week).Scan(&rows)
	for _, r := range rows {
		g.in.History = append(g.in.History, weekplan.Served{RecipeID: r.RecipeID, Date: wdate(r.Date.UTC()), ForKid: r.ForKid})
	}
	var refs []models.KidRefusal
	weeks := g.rules.RefusalWeeks
	db.Where("organization_id = ? AND date >= ?", org, week.AddDate(0, 0, -7*weeks)).Order("date, recipe_id").Find(&refs)
	for _, r := range refs {
		g.in.Refusals = append(g.in.Refusals, weekplan.Refusal{RecipeID: r.RecipeID, Date: wdate(r.Date.UTC())})
	}
}

// onHand — открытые и не просроченные записи «Дома» (задача 13): ключ продукта как у Recipe.Products.
func (g *gathered) onHand(db *gorm.DB, org uint) {
	today := clock.OrgToday(db, org)
	var items []models.PantryItem
	db.Where("organization_id = ? AND closed_at IS NULL AND (use_by IS NULL OR use_by >= ?)", org, today).Order("id").Find(&items)
	for _, it := range items {
		h := weekplan.OnHand{Product: it.Key, Unit: it.Unit, UseSoon: it.UseSoon}
		if it.Amount != nil {
			h.Amount = *it.Amount
		}
		if it.BoughtOn != nil {
			h.Bought = wdate(it.BoughtOn.UTC())
		}
		if it.UseBy != nil {
			h.UseBy = wdate(it.UseBy.UTC())
		}
		g.in.OnHand = append(g.in.OnHand, h)
	}
}
