package batches

import (
	"cmp"
	"errors"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
)

// Основы (docs/заготовки/разработка-24-12/02-контракт.md, §6; только дома пачки). Соус из запаса не становится блюдом:
// «Паста» стоит в еде своим рецептом, а заготовки соуса отложены за ней полями BaseTaskID и BaseRecipeID. Отложенная
// лежит в состоянии base, задуманная остаётся planned до «Приготовлено», у отмеченной еды — done.
//
// Брони ставит и снимает одна функция, syncBases, — последний шаг SyncTx. Поэтому замене блюда, переносу, отмене
// готовки или удалению еды своего кода не нужно: достаточно позвать SyncTx.

// baseKey — блюдо, за которым отложена основа: еда и рецепт блюда.
type baseKey struct{ task, recipe uint }

func baseOf(b *models.Batch) (baseKey, bool) {
	if b.BaseTaskID == nil || b.BaseRecipeID == nil {
		return baseKey{}, false
	}
	return baseKey{*b.BaseTaskID, *b.BaseRecipeID}, true
}

// holdsBase — b может быть отложена за блюдом: своей еды у неё нет, и она задумана, лежит или съедена с этим блюдом.
// Остальное с BaseTaskID осталось от прежней версии сервера: про бронь она не знает и меняет состояние и еду мимо неё.
func holdsBase(b *models.Batch) bool {
	return b.EatTaskID == 0 && slices.Contains([]string{models.BatchPlanned, models.BatchInStock, models.BatchBase, models.BatchDone}, b.State)
}

// baseStep — что записать у заготовки: was — как прочли (пишем, только если с тех пор не изменилось).
type baseStep struct {
	was   models.Batch
	state string
	key   baseKey // пусто — свободна
}

// baseMeal — еда с блюдом из основы.
type baseMeal struct {
	*models.ScheduleTask
	day    time.Time
	passed bool // отмечена или её время прошло: брони не пересчитываем
	dishes []menu.Dish
}

// basePlan — расчёт броней дома. Только читает.
type basePlan struct {
	db       *gorm.DB
	org      uint
	today    time.Time
	loc      *time.Location
	kidStock bool
	recipes  map[uint]models.Recipe
	cooks    map[uint]*models.Cook
	ends     map[uint]time.Time // конец готовки впрок по задаче
	meals    map[uint]*baseMeal
}

// planBases — расхождения броней с меню и запасом. Дом без пачки: брони снимаются все.
func planBases(db *gorm.DB, org uint) ([]baseStep, error) {
	today := clock.OrgToday(db, org)
	var held []models.Batch
	q := db.Where("organization_id = ? AND base_task_id IS NOT NULL", org)
	if link(org) { // съеденное давно не трогаем: отметку еды снимают в тот же день или назавтра
		q = q.Where(`(state <> ? OR eat_task_id IS NOT NULL OR base_task_id IN (SELECT st.id FROM schedule_tasks st JOIN daily_schedules ds ON ds.id = st.schedule_id
			WHERE st.organization_id = ? AND st.completed = false AND ds.date >= ?)
			OR NOT EXISTS (SELECT 1 FROM schedule_tasks st WHERE st.id = base_task_id))`, models.BatchDone, org, today.AddDate(0, 0, -1))
	}
	if err := q.Order("id").Find(&held).Error; err != nil {
		return nil, err
	}
	var out []baseStep
	held = slices.DeleteFunc(held, func(b models.Batch) bool {
		if holdsBase(&b) {
			return false
		}
		out = append(out, baseStep{was: b, state: b.State}) // снять только бронь
		return true
	})
	if !link(org) {
		for _, b := range held {
			out = append(out, baseStep{was: b, state: freeState(b.State)})
		}
		return out, nil
	}
	p := &basePlan{db: db, org: org, today: today, loc: clock.OrgLocation(db, org), recipes: map[uint]models.Recipe{},
		cooks: map[uint]*models.Cook{}, ends: map[uint]time.Time{}, meals: map[uint]*baseMeal{}}
	dishes, err := p.loadLinks()
	if err != nil || len(held) == 0 && len(dishes) == 0 {
		return out, err
	}
	p.kidStock = models.KidStockOn(db, org)

	was := map[uint]models.Batch{}
	now := map[uint]*models.Batch{} // каким станет
	groups := map[baseKey][]*models.Batch{}
	var order []baseKey
	for _, b := range held {
		was[b.ID] = b
		c := b
		now[b.ID] = &c
		k, _ := baseOf(&b)
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], &c)
	}
	for _, k := range order {
		ok, err := p.keep(k, groups[k])
		if err != nil {
			return nil, err
		}
		if !ok {
			for _, b := range groups[k] {
				b.State, b.BaseTaskID, b.BaseRecipeID = freeState(b.State), nil, nil
			}
			delete(groups, k)
		}
	}
	if len(dishes) > 0 {
		if err := p.reserve(dishes, groups, was, now); err != nil {
			return nil, err
		}
	}
	for id, b := range now {
		k, _ := baseOf(b)
		old := was[id]
		if prev, _ := baseOf(&old); b.State != old.State || k != prev {
			out = append(out, baseStep{was: old, state: b.State, key: k})
		}
	}
	slices.SortFunc(out, func(a, b baseStep) int { return cmp.Compare(a.was.ID, b.was.ID) })
	return out, nil
}

// freeState — состояние заготовки без брони.
func freeState(state string) string {
	if state == models.BatchBase {
		return models.BatchInStock
	}
	return state
}

// loadLinks — рецепты дома, у которых есть действующая связь с основой, и сами основы.
func (p *basePlan) loadLinks() ([]uint, error) {
	var list []models.Recipe
	if err := p.db.Where("organization_id = ? AND (made_from IS NOT NULL OR batch IS NOT NULL)", p.org).Find(&list).Error; err != nil {
		return nil, err
	}
	for _, r := range list {
		p.recipes[r.ID] = r
	}
	var out []uint
	for _, r := range list {
		if p.base(r.ID) != nil {
			out = append(out, r.ID)
		}
	}
	return out, nil
}

// base — основа блюда recipe; nil — связи нет или она не действует.
func (p *basePlan) base(recipe uint) *models.Recipe {
	r, ok := p.recipes[recipe]
	if !ok || r.MadeFrom == nil {
		return nil
	}
	b, ok := p.recipes[r.MadeFrom.BaseRecipeID]
	if !ok || !r.MadeOf(&b) {
		return nil
	}
	return &b
}

// meal — еда id (nil — убрали).
func (p *basePlan) meal(id uint) (*baseMeal, error) {
	if m, ok := p.meals[id]; ok {
		return m, nil
	}
	t, err := loadMeal(p.db, p.org, id)
	if err != nil || t == nil {
		p.meals[id] = nil
		return nil, err
	}
	return p.addMeal(t)
}

func (p *basePlan) addMeal(t *models.ScheduleTask) (*baseMeal, error) {
	day, err := dateOf(p.db, t.ScheduleID)
	if err != nil {
		return nil, err
	}
	m := &baseMeal{ScheduleTask: t, day: day, passed: t.Completed || day.Before(p.today) || passed(p.db, p.org, day, t.Time),
		dishes: menu.TaskDishes(p.db, *t)}
	p.meals[t.ID] = m
	return m, nil
}

// need — сколько основы нужно блюду recipe этой еды; 0 — его не собирают здесь из основы (другое блюдо, готовое из
// запаса, связи нет).
func (p *basePlan) need(m *baseMeal, recipe uint) models.Halves {
	if p.base(recipe) == nil {
		return 0
	}
	for _, d := range m.dishes {
		if d.Recipe.ID == recipe {
			r := p.recipes[recipe]
			return models.Halves(r.MadeFrom.Need(kitchen.Halves(d.Servings)))
		}
	}
	return 0
}

// keep — бронь блюда k остаётся; состояние заготовок приводим к отметке еды. false — снять всю.
func (p *basePlan) keep(k baseKey, packs []*models.Batch) (bool, error) {
	m, err := p.meal(k.task)
	if err != nil || m == nil {
		return false, err
	}
	for _, b := range packs {
		if b.State == models.BatchDone && !m.Completed { // отметку сняли: снова лежит, что бы ни стало с бронью
			b.State = models.BatchBase
		}
	}
	if !has(m.ScheduleTask, k.recipe) {
		return false, nil
	}
	// Еда прошла позавчера и раньше — съедена и без отметки, как готовое из запаса.
	eaten := m.Completed || m.day.Before(p.today.AddDate(0, 0, -1))
	for _, b := range packs {
		if b.State == models.BatchPlanned {
			c, err := p.cook(b.CookID)
			if err != nil {
				return false, err
			}
			// Соус ещё не отметили: у отмеченной еды бронь ждёт его, у неотмеченной — только пока день готовки не прошёл.
			if c == nil || c.State != models.CookPlanned || c.NotDoneAt != nil || !m.Completed && clock.Day(c.Date.UTC()).Before(p.today) {
				return false, nil
			}
			continue
		}
		if b.State = models.BatchBase; eaten {
			b.State = models.BatchDone
		}
	}
	if eaten || m.passed {
		return true, nil
	}
	need := p.need(m, k.recipe)
	if need == 0 || m.BaseOff {
		return false, nil
	}
	base, fits := p.base(k.recipe), p.fits(m, k.recipe)
	sum, least := models.Halves(0), models.Halves(0)
	for _, b := range packs {
		if b.RecipeID != base.ID {
			return false, nil
		}
		if ok, _, err := fits(b); err != nil || !ok {
			return false, err
		}
		sum += b.Servings
		if least == 0 || b.Servings < least {
			least = b.Servings
		}
	}
	return sum >= need && sum-need < least, nil
}

// cook — готовка заготовки (nil — её нет).
func (p *basePlan) cook(id uint) (*models.Cook, error) {
	if c, ok := p.cooks[id]; ok {
		return c, nil
	}
	var c models.Cook
	err := p.db.Limit(1).Find(&c, id).Error
	if err != nil || c.ID == 0 {
		p.cooks[id] = nil
		return nil, err
	}
	p.cooks[id] = &c
	return &c, nil
}

// prepEnd — когда закончится готовка впрок c.
func (p *basePlan) prepEnd(c *models.Cook) (time.Time, error) {
	if end, ok := p.ends[c.TaskID]; ok {
		return end, nil
	}
	day := clock.Day(c.Date.UTC())
	var t models.ScheduleTask
	if err := p.db.Limit(1).Find(&t, c.TaskID).Error; err != nil {
		return time.Time{}, err
	}
	end := models.PrepEnd(day, "", 0, p.loc) // день «Не делать» ждёт решения (HeldPrep): к еде этого дня не успеет
	if t.ID != 0 {
		end = prepEnd(p.db, p.org, &t, day)
	}
	p.ends[c.TaskID] = end
	return end, nil
}

// fits — годится ли заготовка блюду recipe еды m: срок, конец готовки впрок раньше еды, а если из этой готовки ест
// ребёнок — только до соли и в детском окне. Второе — «съесть до» (у задуманной — каким он будет).
func (p *basePlan) fits(m *baseMeal, recipe uint) func(b *models.Batch) (bool, time.Time, error) {
	meal := packMeal(p.db, p.org, m.ScheduleTask, m.day)
	late := m.day // последний день, когда блюдо ест ребёнок
	var kids []time.Time
	err := p.db.Raw(`SELECT b.eat_date FROM batches b JOIN cooks c ON c.id = b.cook_id
		LEFT JOIN schedule_tasks st ON st.id = b.eat_task_id LEFT JOIN routines r ON r.id = st.routine_id
		WHERE c.task_id = ? AND b.recipe_id = ? AND b.eat_task_id IS NOT NULL AND b.state <> ? AND (b.before_salt OR r.for_kid)`,
		m.ID, recipe, models.BatchCancelled).Scan(&kids).Error
	for _, d := range kids {
		meal.ForKid = true
		if d = clock.Day(d.UTC()); d.After(late) {
			late = d
		}
	}
	now := clock.Now()
	return func(b *models.Batch) (bool, time.Time, error) {
		if err != nil {
			return false, time.Time{}, err
		}
		pack := *b
		if b.State == models.BatchPlanned {
			c, err := p.cook(b.CookID)
			if err != nil || c == nil || !c.Prep || c.State != models.CookPlanned || c.NotDoneAt != nil {
				return false, time.Time{}, err
			}
			day := clock.Day(c.Date.UTC())
			end, err := p.prepEnd(c)
			if err != nil || day.Before(p.today) || !models.AfterPrep(end, m.day, m.Time, p.loc) {
				return false, time.Time{}, err
			}
			rec := forStock(p.db, p.org, p.recipes[b.RecipeID])
			best := models.PackLimitIn(true, b.Place, day, rec, b.BeforeSalt)
			pack.BestBefore = &best
			if meal.ForKid && !kidDayOK(day, late, p.kidStock && rec.FreezerOK) {
				return false, best, nil
			}
		}
		if pack.BestBefore == nil {
			return false, time.Time{}, nil
		}
		pack = asAdult(p.db, p.org, &pack, meal)
		if models.PackFits(pack, meal, now, p.kidStock) != nil {
			return false, *pack.BestBefore, nil
		}
		// Ребёнок ест это и позже дня готовки: из размороженного так нельзя, из холодильника — пока не вышел срок.
		if late.After(m.day) && (pack.Place == models.PlaceFreezer || pack.ThawedAt != nil || late.After(*pack.BestBefore)) {
			return false, *pack.BestBefore, nil
		}
		return true, *pack.BestBefore, nil
	}
}

// reserve — откладываем основу будущим блюдам без брони: сначала ранней еде, сначала то, что уже лежит.
func (p *basePlan) reserve(dishes []uint, groups map[baseKey][]*models.Batch, was map[uint]models.Batch, now map[uint]*models.Batch) error {
	bases := []uint{}
	for _, d := range dishes {
		if id := p.base(d).ID; !slices.Contains(bases, id) {
			bases = append(bases, id)
		}
	}
	// Лежит в запасе или задумана готовкой впрок и никому не отдана. Пакет, который человек уже поставил блюдом в
	// утверждённую неделю, — тоже занят, хотя дня ещё нет.
	var free []models.Batch
	if err := p.db.Where(`organization_id = ? AND recipe_id IN ? AND eat_task_id IS NULL AND base_task_id IS NULL
		AND (state = ? AND best_before >= ? OR state = ?)
		AND id NOT IN (SELECT s.pack_id FROM week_plan_slots s JOIN week_plans w ON w.id = s.week_plan_id
			WHERE w.organization_id = ? AND w.state = ? AND s.date >= ? AND s.pack_id IS NOT NULL)`,
		p.org, bases, models.BatchInStock, p.today.AddDate(0, 0, -models.FridgeDays), models.BatchPlanned,
		p.org, models.PlanApproved, p.today).Order("id").Find(&free).Error; err != nil {
		return err
	}
	for _, b := range free {
		if _, ok := now[b.ID]; !ok {
			c := b
			was[b.ID], now[b.ID] = b, &c
		}
	}
	open := false
	for _, b := range now {
		open = open || b.BaseTaskID == nil
	}
	if !open {
		return nil
	}
	var tasks []models.ScheduleTask
	if err := p.db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where(`schedule_tasks.organization_id = ? AND schedule_tasks.task_type = 'meal' AND schedule_tasks.completed = false
			AND NOT schedule_tasks.base_off AND ds.date >= ? AND (schedule_tasks.recipe_id IN ? OR EXISTS (
				SELECT 1 FROM meal_recipes mr WHERE mr.schedule_task_id = schedule_tasks.id AND mr.recipe_id IN ?))`,
			p.org, p.today, dishes, dishes).
		Preload("Recipes").Preload("Recipe").Order("ds.date, NULLIF(schedule_tasks.time, '') NULLS LAST, schedule_tasks.id").
		Find(&tasks).Error; err != nil {
		return err
	}
	type candidate struct {
		b    *models.Batch
		best time.Time
	}
	for i := range tasks {
		m := p.meals[tasks[i].ID]
		if m == nil {
			var err error
			if m, err = p.addMeal(&tasks[i]); err != nil {
				return err
			}
		}
		if m.passed {
			continue
		}
		for _, d := range m.dishes {
			k := baseKey{m.ID, d.Recipe.ID}
			need := p.need(m, d.Recipe.ID)
			if need == 0 || groups[k] != nil {
				continue
			}
			base, fits := p.base(d.Recipe.ID), p.fits(m, d.Recipe.ID)
			var list []candidate
			for _, b := range now {
				if b.BaseTaskID != nil || b.RecipeID != base.ID || b.State != models.BatchInStock && b.State != models.BatchPlanned {
					continue
				}
				ok, best, err := fits(b)
				if err != nil {
					return err
				}
				if ok {
					list = append(list, candidate{b, best})
				}
			}
			slices.SortFunc(list, func(x, y candidate) int {
				if x.b.State != y.b.State { // приготовленное — раньше задуманного
					return cmp.Compare(x.b.State, y.b.State)
				}
				return cmp.Or(x.best.Compare(y.best), cmp.Compare(x.b.ID, y.b.ID))
			})
			sizes := make([]models.Halves, len(list))
			for i, c := range list {
				sizes[i] = c.b.Servings
			}
			for _, i := range kitchen.PickPacks(sizes, need) {
				b := list[i].b
				if b.State == models.BatchInStock {
					b.State = models.BatchBase
				}
				b.BaseTaskID, b.BaseRecipeID = &k.task, &k.recipe
				groups[k] = append(groups[k], b)
			}
		}
	}
	return nil
}

// errBaseTaken — заготовку в этот момент берут («В еду», заведение дня).
var errBaseTaken = errors.New("base_taken")

// syncBases приводит брони основ к меню и запасу (под Lock). Записываем всё или ничего: заготовку, которую в этот
// момент берёт другой, не ждём — попробуем при следующей сверке.
func syncBases(tx *gorm.DB, org uint) error {
	steps, err := planBases(tx, org)
	if err != nil || len(steps) == 0 {
		return err
	}
	err = tx.Transaction(func(tx *gorm.DB) error {
		ids := make([]uint, len(steps))
		for i, s := range steps {
			ids[i] = s.was.ID
		}
		var got []models.Batch
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Select("id").Where("id IN ?", ids).Find(&got).Error; err != nil {
			return err
		}
		if len(got) != len(ids) {
			return errBaseTaken
		}
		for _, s := range steps {
			q := tx.Model(&models.Batch{}).Where("id = ? AND state = ? AND COALESCE(eat_task_id, 0) = ?", s.was.ID, s.was.State, s.was.EatTaskID)
			if s.was.BaseTaskID == nil {
				q = q.Where("base_task_id IS NULL")
			} else {
				q = q.Where("base_task_id = ?", *s.was.BaseTaskID)
			}
			res := q.Updates(map[string]any{"state": s.state, "base_task_id": ptr(s.key.task), "base_recipe_id": ptr(s.key.recipe)})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return errBaseTaken
			}
		}
		return nil
	})
	if errors.Is(err, errBaseTaken) {
		return nil
	}
	return err
}

// freeBase снимает бронь со всех заготовок блюда, за которым отложена b (одной части блюду не хватит). Блюдо остаётся:
// его приготовят целиком, если сверка не найдёт другие заготовки. Бронь у b только в строке (holdsBase) — стираем её у
// одной b. Не отложена — ничего.
func freeBase(tx *gorm.DB, b *models.Batch) error {
	k, ok := baseOf(b)
	if !ok || !holdsBase(b) {
		if b.BaseTaskID == nil && b.BaseRecipeID == nil {
			return nil
		}
		b.BaseTaskID, b.BaseRecipeID = nil, nil
		return tx.Model(&models.Batch{}).Where("id = ?", b.ID).Updates(map[string]any{"base_task_id": nil, "base_recipe_id": nil}).Error
	}
	if err := tx.Model(&models.Batch{}).Where("organization_id = ? AND base_task_id = ? AND base_recipe_id = ? AND state IN ?",
		b.OrganizationID, k.task, k.recipe, []string{models.BatchBase, models.BatchInStock, models.BatchPlanned}).
		Updates(map[string]any{"base_task_id": nil, "base_recipe_id": nil,
			"state": gorm.Expr("CASE WHEN state = ? THEN ? ELSE state END", models.BatchBase, models.BatchInStock)}).Error; err != nil {
		return err
	}
	b.State, b.BaseTaskID, b.BaseRecipeID = freeState(b.State), nil, nil
	return nil
}

// baseEnough — если у отложенной b останется n порций, блюду всё ещё хватит.
func baseEnough(tx *gorm.DB, b *models.Batch, n models.Halves) (bool, error) {
	k, _ := baseOf(b)
	t, err := loadMeal(tx, b.OrganizationID, k.task)
	if err != nil || t == nil || n == 0 {
		return false, err
	}
	var sum models.Halves
	if err := tx.Model(&models.Batch{}).Select("COALESCE(SUM(servings_half), 0)::int").
		Where("base_task_id = ? AND base_recipe_id = ? AND state <> ?", k.task, k.recipe, models.BatchCancelled).Scan(&sum).Error; err != nil {
		return false, err
	}
	for _, d := range menu.TaskDishes(tx, *t) {
		if d.Recipe.ID == k.recipe {
			return sum-b.Servings+n >= models.Halves(d.Recipe.MadeFrom.Need(kitchen.Halves(d.Servings))), nil
		}
	}
	return false, nil
}

// returnBase — «Вернуть в запас» руками: бронь снята, и сверка этой еде основу больше не откладывает, пока в ней не
// сменят блюдо (NewDish).
func returnBase(tx *gorm.DB, b *models.Batch) error {
	task := *b.BaseTaskID
	if err := freeBase(tx, b); err != nil {
		return err
	}
	return tx.Model(&models.ScheduleTask{}).Where("id = ? AND organization_id = ?", task, b.OrganizationID).Update("base_off", true).Error
}

// NewDish — в еде новое блюдо: «Вернуть в запас» к нему уже не относится.
func NewDish(tx *gorm.DB, taskID uint) error {
	return tx.Model(&models.ScheduleTask{}).Where("id = ? AND base_off", taskID).Update("base_off", false).Error
}

// BaseMeal — блюдо, которое собирают из заготовок готовки впрок.
type BaseMeal struct {
	TaskID, RecipeID uint
	Date             time.Time // день еды
	Time             string
}

// BaseMeals — неотмеченные еды, за блюдами которых отложены заготовки готовок впрок cookIDs, по времени: перенос не
// может закончиться позже первой, а отмена оставит их без основы.
func BaseMeals(db *gorm.DB, org uint, cookIDs []uint) ([]BaseMeal, error) {
	out := []BaseMeal{}
	if len(cookIDs) == 0 {
		return out, nil
	}
	err := db.Raw(`SELECT DISTINCT b.base_task_id AS task_id, b.base_recipe_id AS recipe_id, ds.date, st.time FROM batches b
		JOIN schedule_tasks st ON st.id = b.base_task_id AND st.organization_id = b.organization_id
		JOIN daily_schedules ds ON ds.id = st.schedule_id
		WHERE b.organization_id = ? AND b.cook_id IN ? AND b.state IN ? AND st.completed = false
		ORDER BY ds.date, st.time, b.base_task_id, b.base_recipe_id`, org, cookIDs,
		[]string{models.BatchPlanned, models.BatchInStock, models.BatchBase}).Scan(&out).Error
	for i := range out {
		out[i].Date = clock.Day(out[i].Date.UTC())
	}
	return out, err
}

// ReleaseCooks снимает брони со всех ещё не съеденных заготовок готовок cookIDs (под Lock): блюда теряют их группой.
// SyncTx после этого отложит им другие, если есть. Перед SyncTx звать не обязательно: лишние брони он снимет сам.
func ReleaseCooks(tx *gorm.DB, org uint, cookIDs []uint) error {
	if len(cookIDs) == 0 {
		return nil
	}
	var list []models.Batch
	if err := tx.Where("organization_id = ? AND cook_id IN ? AND base_task_id IS NOT NULL AND state <> ?", org, cookIDs, models.BatchDone).
		Order("id").Find(&list).Error; err != nil {
		return err
	}
	for i := range list {
		if err := freeBase(tx, &list[i]); err != nil {
			return err
		}
	}
	return nil
}
