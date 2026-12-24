package plans

import (
	"cmp"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/shopping"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Основы в плане недели (docs/заготовки/разработка-24-12/02-контракт.md, §6), только дома с флагом пачки. Заготовки едам
// откладывает batches.syncBases; план видит уже отложенное, обещает остальное и ставит готовку впрок самой основы. После
// каждой сверки дней план приводят к тому, что вышло в базе (settleBases).

// links — партии и связи с основами в рецептах ядра. list — рецепты дома в том же порядке, что g.in.Recipes.
func (g *gathered) links(list []models.Recipe, ware kitchen.Kitchen) {
	byID := map[uint]*models.Recipe{}
	for i := range list {
		byID[list[i].ID] = &list[i]
	}
	for i := range list {
		r, w := &list[i], &g.in.Recipes[i]
		if b := r.Batch; b != nil && b.ActiveMin != nil {
			w.BatchMin, w.BatchHalves = *b.ActiveMin, weekplan.Halves(b.Default)
		}
		if r.IsBase() {
			w.BatchPack, w.BatchPacks = weekplan.Halves(r.Batch.Pack()), r.Batch.DefaultPacks()
			if r.Batch.Min != nil {
				w.BatchLeast = weekplan.Halves(*r.Batch.Min)
			}
			if r.KeepsDays == nil {
				w.KeepsDays = 1 // срок не записан — впрок её готовить можно (AddPrepCook)
			}
			if m := r.InVacuum(ware.HasVacuum()).FreezerMonths; m != nil && *m > 0 {
				w.FreezerMonths = *m
			}
			g.bases[r.ID] = r.InVacuum(ware.HasVacuum())
		}
		if r.MadeFrom == nil || !r.MadeOf(byID[r.MadeFrom.BaseRecipeID]) {
			continue
		}
		w.BaseRecipe, w.BasePer, w.BaseMin = r.MadeFrom.BaseRecipeID, weekplan.Halves(r.MadeFrom.Servings), r.MadeFrom.ActiveMin
		for _, n := range r.MadeFrom.Replaces {
			if k := menu.Key(n); k != "" {
				w.BaseReplaces = append(w.BaseReplaces, k)
			}
		}
		g.linked = true
	}
}

// madeDishes — в заведённых едах недели: какое блюдо из основы стоит и вернул ли человек её основу в запас.
func (g *gathered) madeDishes() {
	from := map[uint]bool{}
	for _, r := range g.in.Recipes {
		from[r.ID] = r.BaseRecipe != 0
	}
	for i := range g.in.Slots {
		s := &g.in.Slots[i]
		m := g.days.meals[mealKey{s.Key.RoutineID, s.Key.Date, g.at.of(s.Key)}]
		if m == nil {
			continue
		}
		if d := m.dishes[s.Key.Position]; d != nil && d.RecipeID != nil && from[*d.RecipeID] {
			s.BaseFor, s.BaseOff = *d.RecipeID, m.task.BaseOff
		}
	}
}

// basePacks — заготовки основ, которыми может распоряжаться эта неделя: свободные и отложенные её едам, лежат или
// задуманы. taken — заготовки, которые план другой недели ставит блюдом; skip — дни, где готовки впрок не будет.
func (g *gathered) basePacks(db *gorm.DB, org uint, week time.Time, taken map[uint]bool, skip map[weekplan.Date]bool) error {
	ids := make([]uint, 0, len(g.bases))
	for id := range g.bases {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var list []models.Batch
	if err := db.Where("organization_id = ? AND recipe_id IN ? AND eat_task_id IS NULL AND state IN ?", org, ids,
		[]string{models.BatchInStock, models.BatchBase, models.BatchPlanned}).Order("id").Find(&list).Error; err != nil {
		return err
	}
	var cookIDs []uint
	for _, b := range list {
		if b.State == models.BatchPlanned {
			cookIDs = append(cookIDs, b.CookID)
		}
	}
	cooks, ends := map[uint]models.Cook{}, map[uint]time.Time{} // задуманные готовки и конец их готовки впрок
	today, loc := clock.OrgToday(db, org), clock.OrgLocation(db, org)
	if len(cookIDs) > 0 {
		var cs []models.Cook
		if err := db.Where("id IN ? AND prep AND state = ? AND not_done_at IS NULL AND date >= ?", cookIDs, models.CookPlanned, today).
			Find(&cs).Error; err != nil {
			return err
		}
		for _, c := range cs {
			var t models.ScheduleTask
			if err := db.Limit(1).Find(&t, c.TaskID).Error; err != nil {
				return err
			}
			if t.ID == 0 || skip[wdate(c.Date.UTC())] {
				continue // «Не делать» ждёт решения: на эту готовку не рассчитываем
			}
			cooks[c.ID] = c
			ends[c.ID] = models.PrepEnd(clock.Day(c.Date.UTC()), t.Time, models.PrepDuration(t), loc)
		}
	}
	var free []weekplan.BasePack
	for _, b := range list {
		p := weekplan.BasePack{ID: b.ID, RecipeID: b.RecipeID, Halves: weekplan.Halves(b.Servings), Place: weekplan.Place(b.Place),
			BeforeSalt: b.BeforeSalt}
		best := b.BestBefore
		if b.State == models.BatchPlanned {
			c, ok := cooks[b.CookID]
			if !ok {
				continue
			}
			d := clock.Day(c.Date.UTC())
			limit := models.PackLimitIn(true, b.Place, d, g.bases[b.RecipeID], b.BeforeSalt)
			best = &limit
			end := ends[c.ID].In(loc)
			p.CookID, p.CookedOn = dbCookID(c.ID), wdate(d)
			p.ReadyOn, p.ReadyAt = wdate(end), weekplan.At(end.Hour(), end.Minute())
		}
		if best == nil {
			continue
		}
		p.BestBefore = wdate(best.UTC())
		if b.ThawedAt != nil {
			p.TakenOut = *b.ThawedAt
		}
		if b.BaseTaskID == nil {
			if !taken[b.ID] {
				free = append(free, p)
			}
			continue
		}
		m := g.days.byTask[*b.BaseTaskID]
		if m == nil || b.BaseRecipeID == nil {
			continue // отложена еде другой недели или вне распорядка
		}
		for pos, d := range m.dishes {
			if d.RecipeID != nil && *d.RecipeID == *b.BaseRecipeID {
				if k, ok := g.days.keyOf(*b.BaseTaskID, pos); ok {
					p.HeldFor, p.HeldBy = &k, *b.BaseRecipeID
				}
				break
			}
		}
		if p.HeldFor != nil {
			g.in.BasePacks = append(g.in.BasePacks, p)
		}
	}
	free, err := g.lessPromised(db, org, week, free)
	if err != nil {
		return err
	}
	g.in.BasePacks = append(g.in.BasePacks, free...)
	slices.SortFunc(g.in.BasePacks, func(a, b weekplan.BasePack) int { return cmp.Compare(a.ID, b.ID) })
	return nil
}

// lessPromised — свободные заготовки без тех, что уже обещаны планами других недель (утверждённым, иначе черновиком).
// Обещание еде заведённого дня — уже бронь в базе; соус, который другой план ещё сам сварит, из запаса не берут.
func (g *gathered) lessPromised(db *gorm.DB, org uint, week time.Time, free []weekplan.BasePack) ([]weekplan.BasePack, error) {
	if len(free) == 0 {
		return free, nil
	}
	today := clock.OrgToday(db, org)
	var rows []struct {
		Week     time.Time
		State    string
		RecipeID uint
		Date     time.Time
		Total    models.Halves `gorm:"column:total_half"`
		Base     string
		Key      string
		Made     bool
		Live     bool
	}
	err := db.Raw(`SELECT w.week, w.state, c.recipe_id, c.date, c.total_half, c.base, c.key,
			EXISTS (SELECT 1 FROM daily_schedules ds WHERE ds.organization_id = w.organization_id AND ds.date = c.date) AS made,
			EXISTS (SELECT 1 FROM cooks k WHERE k.organization_id = w.organization_id AND k.prep AND k.recipe_id = c.recipe_id
				AND k.date = c.date) AS live
		FROM week_plan_cooks c JOIN week_plans w ON w.id = c.week_plan_id
		WHERE w.organization_id = ? AND w.week <> ? AND w.state IN ? AND c.date >= ? AND (c.base <> ''
			OR c.slot_routine_id IS NULL AND NOT c.fixed AND c.recipe_id IN (SELECT id FROM recipes WHERE organization_id = ? AND batch IS NOT NULL))
		ORDER BY w.week, c.id`, org, week, []string{models.PlanDraft, models.PlanApproved}, today, org).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	approved := map[time.Time]bool{}
	for _, r := range rows {
		approved[r.Week] = approved[r.Week] || r.State == models.PlanApproved
	}
	type of struct {
		week time.Time
		base uint
	}
	owe := map[of]weekplan.Halves{}
	var order []of
	for _, r := range rows {
		if r.State == models.PlanDraft && approved[r.Week] {
			continue
		}
		k, n := of{r.Week, r.RecipeID}, -weekplan.Halves(r.Total)
		if r.Base != "" {
			var b weekplan.CookBase
			if err := json.Unmarshal([]byte(r.Base), &b); err != nil {
				return nil, err
			}
			if r.Made {
				continue
			}
			k.base, n = b.RecipeID, b.Halves
		} else if _, ok := g.bases[r.RecipeID]; !ok || r.Live {
			continue
		}
		if _, ok := owe[k]; !ok {
			order = append(order, k)
		}
		owe[k] += n
	}
	slices.SortStableFunc(free, func(a, b weekplan.BasePack) int {
		return cmp.Or(cmp.Compare(btoi(a.CookID != ""), btoi(b.CookID != "")), cmp.Compare(a.BestBefore, b.BestBefore), cmp.Compare(a.ID, b.ID))
	})
	for _, k := range order {
		if owe[k] <= 0 {
			continue
		}
		var at []int
		var sizes []weekplan.Halves
		sum := weekplan.Halves(0)
		for i, p := range free {
			if p.RecipeID == k.base {
				at, sizes, sum = append(at, i), append(sizes, p.Halves), sum+p.Halves
			}
		}
		gone := map[int]bool{}
		for _, i := range kitchen.PickPacks(sizes, min(owe[k], sum)) {
			gone[at[i]] = true
		}
		var left []weekplan.BasePack
		for i, p := range free {
			if !gone[i] {
				left = append(left, p)
			}
		}
		free = left
	}
	return free, nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// noBase — основы, которые план не ставит в свои дни готовки впрок: готовку плана оттуда убрали руками или её уже
// ставит план другой недели.
func (g *gathered) noBase(db *gorm.DB, org uint) error {
	if len(g.in.PrepDays) == 0 {
		return nil
	}
	var dates []time.Time
	for _, p := range g.in.PrepDays {
		dates = append(dates, tdate(p.Date))
	}
	var rows []models.Cook
	if err := db.Select("id", "recipe_id", "date").Where("organization_id = ? AND prep AND state = ? AND week_plan_id IS NOT NULL AND date IN ?",
		org, models.CookCancelled, dates).Order("id").Find(&rows).Error; err != nil {
		return err
	}
	for i := range g.in.PrepDays {
		p := &g.in.PrepDays[i]
		add := func(id uint) {
			if _, ok := g.bases[id]; ok && !slices.Contains(p.NoBase, id) {
				p.NoBase = append(p.NoBase, id)
			}
		}
		for _, c := range rows {
			if wdate(c.Date.UTC()) == p.Date {
				add(c.RecipeID)
			}
		}
		for k := range g.busy {
			if k.date == p.Date {
				add(k.recipe)
			}
		}
		slices.Sort(p.NoBase)
	}
	return nil
}

// dayRecipeKey — рецепт в готовке впрок дня.
type dayRecipeKey struct {
	date   weekplan.Date
	recipe uint
}

// withHolds — готовкам базы, которые вошли во вход, — отложенная их блюдам основа и минуты сборки.
func (g *gathered) withHolds() {
	for i := range g.in.Cooks {
		c := &g.in.Cooks[i]
		if c.Slot == nil {
			continue
		}
		var b weekplan.CookBase
		for _, p := range g.in.BasePacks {
			if p.HeldFor != nil && *p.HeldFor == *c.Slot && p.HeldBy == c.RecipeID {
				b.RecipeID = p.RecipeID
				b.Halves += p.Halves
				if p.CookID != "" {
					b.PrepCookID = p.CookID
				}
			}
		}
		if b.Halves == 0 {
			continue
		}
		c.Base = &b
		for _, r := range g.in.Recipes {
			if r.ID == c.RecipeID {
				c.ActiveMin = r.BaseMin
			}
		}
	}
}

// --- после сверки дней ---

// owedBases — готовки основ, которые план ставит в уже заведённую готовку впрок, а в днях их ещё нет, и её задачи.
func (p *Plan) owedBases(db *gorm.DB, org uint) (map[string]uint, error) {
	out := map[string]uint{}
	today := clock.OrgToday(db, org)
	for _, c := range p.Core.Cooks {
		if c.Slot != nil || c.Fixed || len(c.Parts) > 0 || len(c.Packs) == 0 || tdate(c.Date).Before(today) || !p.feedsBase(c.ID) {
			continue
		}
		var n int64 // любую: убранную человеком сверка не возвращает
		if err := db.Model(&models.Cook{}).Where("organization_id = ? AND prep AND recipe_id = ? AND date = ? AND (state <> ? OR week_plan_id IS NOT NULL)",
			org, c.RecipeID, tdate(c.Date), models.CookCancelled).Count(&n).Error; err != nil {
			return nil, err
		}
		if n > 0 {
			continue
		}
		var tasks []models.ScheduleTask
		if err := db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
			Where("ds.organization_id = ? AND ds.date = ? AND schedule_tasks.task_type = ? AND NOT schedule_tasks.completed", org,
				tdate(c.Date), models.TaskPrep).Order("schedule_tasks.id").Find(&tasks).Error; err != nil {
			return nil, err
		}
		for _, t := range tasks {
			if wclock(t.Time) == c.Start {
				out[c.ID] = t.ID
				break
			}
		}
	}
	return out, nil
}

// feedsBase — из заготовок готовки id собирают какое-то блюдо плана.
func (p *Plan) feedsBase(id string) bool {
	return slices.ContainsFunc(p.Core.Cooks, func(c weekplan.Cook) bool { return c.Base != nil && c.Base.PrepCookID == id })
}

// addBases — готовки основ из плана в свои готовки впрок. Не встала (день полон, рецепт изменился) — план её больше не
// ждёт: блюдо приготовят целиком.
func (p *Plan) addBases(tx *gorm.DB, org uint, owed map[string]uint) {
	p.Core.Cooks = slices.DeleteFunc(slices.Clone(p.Core.Cooks), func(c weekplan.Cook) bool {
		task, ok := owed[c.ID]
		if !ok {
			return false
		}
		in := batches.PrepCookIn{RecipeID: c.RecipeID, Packs: len(c.Packs), PackServings: models.Halves(c.Packs[0].Halves),
			Place: string(c.Packs[0].Place), BeforeSalt: c.Packs[0].BeforeSalt}
		err := tx.Transaction(func(sp *gorm.DB) error {
			made, err := batches.AddPrepCook(sp, org, task, in, nil)
			if err != nil {
				return err
			}
			return sp.Model(&models.Cook{}).Where("id = ?", made.ID).Update("week_plan_id", p.Row.ID).Error
		})
		if err != nil {
			log.Printf("plans: base %s of plan %d of org %d: %v", c.ID, p.Row.ID, org, err)
		}
		return err != nil
	})
}

// rebase — план по тому, что сейчас в базе: чьи основы отложены, какие готовки основ стоят в днях. true — изменился.
func (p *Plan) rebase(db *gorm.DB, org uint) (bool, error) {
	g, err := gather(db, org, p.Row.Week, p.Row.Version+1, pinsOf(p), nil)
	if err != nil {
		return false, err
	}
	core := weekplan.Rebase(p.Core, g.in)
	was := p.shape() + tojson(p.Core.Warnings)
	p.Core = core
	return p.shape()+tojson(p.Core.Warnings) != was, nil
}

// settleBases — утверждённые недели дней dates (и следующая: её основы варят и за три дня до неё) после сверки дней:
// готовки основ — в заведённые готовки впрок, брони — за едами, план — по броням. Нечего менять — без замков.
func settleBases(db *gorm.DB, org uint, dates ...time.Time) {
	if !features.PrepLink(org) || routines.InTx(db) || !LoadRules(db, org).Autoplan {
		return
	}
	var weeks []time.Time
	for _, d := range dates {
		for _, w := range []time.Time{Monday(d), Monday(d.AddDate(0, 0, 3))} {
			if !slices.ContainsFunc(weeks, w.Equal) && !w.AddDate(0, 0, 6).Before(clock.OrgToday(db, org)) {
				weeks = append(weeks, w)
			}
		}
	}
	if len(weeks) == 0 {
		return
	}
	// Ни связей с основами, ни обещаний в планах — обычный дом: один запрос.
	var rows []models.WeekPlan
	if err := db.Where(`organization_id = ? AND state = ? AND week IN ? AND (EXISTS (SELECT 1 FROM recipes r WHERE r.organization_id = week_plans.organization_id
		AND r.made_from IS NOT NULL) OR EXISTS (SELECT 1 FROM week_plan_cooks c WHERE c.week_plan_id = week_plans.id AND c.base <> ''))`,
		org, models.PlanApproved, weeks).Order("week").Find(&rows).Error; err != nil || len(rows) == 0 {
		return
	}
	batches.SyncNow(db, org) // блюда дней только что встали: сначала брони, потом план по ним
	for _, row := range rows {
		if err := settleWeek(db, org, row); err != nil {
			log.Printf("plans: bases of plan %d of org %d: %v", row.ID, org, err)
		}
	}
}

func settleWeek(db *gorm.DB, org uint, row models.WeekPlan) error {
	p, err := read(db, row)
	if err != nil {
		return err
	}
	owed, err := p.owedBases(db, org)
	if err != nil {
		return err
	}
	if len(owed) == 0 {
		if changed, err := p.rebase(db, org); err != nil || !changed {
			return err
		}
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := shopping.LockLive(tx, org); err != nil {
			return err
		}
		if err := batches.Lock(tx, org); err != nil {
			return err
		}
		if err := lockWeek(tx, org, row.Week.UTC()); err != nil {
			return err
		}
		p, err := lockRow(tx, org, row.ID)
		if err != nil || p.Row.State != models.PlanApproved {
			return err
		}
		if owed, err = p.owedBases(tx, org); err != nil {
			return err
		}
		if len(owed) > 0 {
			p.addBases(tx, org, owed)
			if err := batches.SyncTx(tx, org); err != nil {
				return err
			}
		}
		changed, err := p.rebase(tx, org)
		if err != nil {
			return err
		}
		if changed || len(owed) > 0 {
			if err := p.write(tx, 0, p.times(tx)); err != nil {
				return err
			}
		}
		return shopping.SyncTx(tx, org, nil)
	})
}

// strayBases — слоты, где план держит основу блюдом, хотя её туда не ставил человек (рецепт стал основой позже): место
// подбирается заново вместе с любой правкой плана.
func (p *Plan) strayBases(in weekplan.Input) []weekplan.SlotKey {
	base, chosen := map[uint]bool{}, map[weekplan.SlotKey]uint{}
	for _, r := range in.Recipes {
		base[r.ID] = r.IsBase
	}
	for _, s := range in.Slots {
		chosen[s.Key] = cmp.Or(s.Pin, s.Prefer)
	}
	var out []weekplan.SlotKey
	for _, sp := range p.Core.Slots {
		if !in.PrepLink || sp.Fixed || !base[sp.RecipeID] || chosen[sp.Key] == sp.RecipeID || strings.HasPrefix(sp.Source.CookID, "db:") ||
			sp.Source.Kind != weekplan.SourceCook && sp.Source.Kind != weekplan.SourcePart || passed(in, sp.Key) {
			continue
		}
		out = append(out, sp.Key)
	}
	return out
}
