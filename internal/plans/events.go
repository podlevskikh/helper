package plans

import (
	"errors"
	"fmt"
	"log"
	"sort"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/shopping"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// События после утверждения (PRD 6.6) и сценарии срыва С5, которых нет в сверке дня.

// PrepWait — сколько ждём ответа владелицы, прежде чем решить самим (С5).
const PrepWait = 2 * time.Hour

func notifyRebuild(db *gorm.DB, org uint, week time.Time) { notify.PlanRebuild(db, org, week) }

// Active — день в неделе утверждённого плана при включённом автоплане.
func Active(db *gorm.DB, org uint, date time.Time) bool {
	if !LoadRules(db, org).Autoplan {
		return false
	}
	row, err := Covering(db, org, date)
	return err == nil && row != nil
}

// prepCooks — задуманные готовки дня заготовки рутины routineID в день date (задача могла уйти в слепок «Не делать»:
// готовки остаются за её номером).
func prepCooks(db *gorm.DB, org, routineID uint, date time.Time) ([]models.Cook, error) {
	var ids []uint
	var dec models.RoutineDayDecision
	if db.Where("routine_id = ? AND date = ?", routineID, date).Limit(1).Find(&dec); dec.ID != 0 && dec.Kept != "" {
		ids = routines.StashedTaskIDs(dec.Kept)
	}
	var live []uint
	db.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.routine_id = ? AND ds.date = ? AND schedule_tasks.task_type = ?", routineID, date, models.TaskPrep).
		Pluck("schedule_tasks.id", &live)
	ids = append(ids, live...)
	if len(ids) == 0 {
		return nil, nil
	}
	var out []models.Cook
	err := db.Where("organization_id = ? AND prep = ? AND state = ? AND task_id IN ?", org, true, models.CookPlanned, ids).
		Order("id").Find(&out).Error
	return out, err
}

// moveTarget — куда перенести день заготовки date (С5): завтра, если у исполнителя рабочий день, рутины в этот день нет
// и новая сессия кончится до первой еды, которая от неё зависит. "" — некуда.
func moveTarget(db *gorm.DB, org uint, r models.Routine, date time.Time, cooks []models.Cook) time.Time {
	next := date.AddDate(0, 0, 1)
	if routines.DueOn(db, r, next) || !calendar.IsWorking(db, org, r.AssignedToUserID, next) {
		return time.Time{}
	}
	var dec models.RoutineDayDecision // время, выбранное на этот день, переезжает с готовкой
	db.Where("routine_id = ? AND date = ?", r.ID, date).Limit(1).Find(&dec)
	at := dec.TargetTime
	if at == "" {
		at = firstTime(routines.SlotTimes(r, date))
	}
	dur := r.DurationMin
	if dur <= 0 {
		dur = models.DefaultPrepMin
	}
	loc := clock.OrgLocation(db, org)
	end := models.PrepEnd(next, at, dur, loc)
	ids := make([]uint, len(cooks))
	for i, c := range cooks {
		ids[i] = c.ID
	}
	if len(ids) == 0 {
		return next
	}
	var eats []struct {
		Date time.Time
		Time string
	}
	db.Raw(`SELECT ds.date, st.time FROM batches b JOIN schedule_tasks st ON st.id = b.eat_task_id
		JOIN daily_schedules ds ON ds.id = st.schedule_id
		WHERE b.cook_id IN ? AND b.state = ?`, ids, models.BatchPlanned).Scan(&eats)
	for _, e := range eats {
		t := wclock(e.Time)
		d := e.Date.UTC()
		meal := time.Date(d.Year(), d.Month(), d.Day(), int(t)/60, int(t)%60, 0, 0, loc)
		if meal.Before(end) {
			return time.Time{}
		}
	}
	return next
}

// PrepMissed — «Не делать» у дня заготовки в неделе утверждённого плана (С5): готовки остаются (их не отменяем — «Вернуть»
// вернёт день с ними), владелице — «Перенести на завтра» или «Пересобрать»; без ответа через 2 часа решаем сами.
// Зовётся внутри транзакции решения под batches.Lock и до замков дней (порядок 8.3); ok=false — плана нет, день
// отменяется по-старому. После коммита — NotifyPrepMissed.
func PrepMissed(tx *gorm.DB, org, routineID uint, date time.Time) (moveTo string, ok bool, err error) {
	date = clock.Day(date)
	if !Active(tx, org, date) {
		return "", false, nil
	}
	row, err := Covering(tx, org, date)
	if err != nil || row == nil {
		return "", false, err
	}
	var r models.Routine
	if err := tx.Where("organization_id = ?", org).First(&r, routineID).Error; err != nil {
		return "", false, err
	}
	cooks, err := prepCooks(tx, org, routineID, date)
	if err != nil {
		return "", false, err
	}
	if move := moveTarget(tx, org, r, date, cooks); !move.IsZero() {
		moveTo = move.Format(dateFormat)
	}
	if err := lockWeek(tx, org, Monday(date)); err != nil {
		return "", false, err
	}
	p, err := lockRow(tx, org, row.ID)
	if err != nil {
		return "", false, err
	}
	keep := p.Pending[:0]
	for _, x := range p.Pending {
		if !(x.Kind == PendingPrepMissed && x.Date == date.Format(dateFormat) && x.RoutineID == routineID) {
			keep = append(keep, x)
		}
	}
	p.Pending = append(keep, Pending{Kind: PendingPrepMissed, Date: date.Format(dateFormat), RoutineID: routineID,
		Deadline: clock.Now().Add(PrepWait), MoveTo: moveTo})
	return moveTo, true, p.write(tx, 0, p.atOf)
}

// NotifyPrepMissed — владелице: «День заготовки не состоялся» (после коммита решения).
func NotifyPrepMissed(db *gorm.DB, org uint, date time.Time, moveTo string) {
	notify.PrepMissed(db, org, clock.Day(date).Format(dateFormat), moveTo)
}

// heldPrep — готовка дня заготовки, ушедшего в «Не делать», ждёт ответа на «перенести или пересобрать».
func heldPrep(db *gorm.DB, org uint, c models.Cook) bool {
	row, err := Covering(db, org, c.Date)
	if err != nil || row == nil {
		return false
	}
	var pend []Pending
	if unjson(row.Pending, &pend) != nil {
		return false
	}
	day := c.Date.Format(dateFormat)
	for _, x := range pend {
		if x.Kind == PendingPrepMissed && x.Date == day {
			return true
		}
	}
	return false
}

// PrepReturned — «Вернуть» день заготовки: вопрос снят, готовки на месте (они не отменялись).
func PrepReturned(db *gorm.DB, org, routineID uint, date time.Time) error {
	return dropPending(db, org, routineID, clock.Day(date))
}

func dropPending(db *gorm.DB, org, routineID uint, date time.Time) error {
	row, err := Covering(db, org, date)
	if err != nil || row == nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := lockWeek(tx, org, Monday(date)); err != nil {
			return err
		}
		p, err := lockRow(tx, org, row.ID)
		if err != nil {
			return err
		}
		keep := p.Pending[:0]
		for _, x := range p.Pending {
			if !(x.Kind == PendingPrepMissed && x.Date == date.Format(dateFormat) && x.RoutineID == routineID) {
				keep = append(keep, x)
			}
		}
		if len(keep) == len(p.Pending) {
			return nil
		}
		p.Pending = keep
		return p.write(tx, 0, p.atOf)
	})
}

// Ответы на «День заготовки не состоялся».
const (
	PrepMove    = "move"
	PrepRebuild = "rebuild"
)

// ErrNoMove — перенести некуда (выходной, не успеваем до еды): только пересобрать.
var ErrNoMove = errors.New("no_move")

// ResolvePrep — ответ владелицы (или сам, через 2 часа) на «День заготовки не состоялся»: перенести на завтра — готовки
// едут с днём (batches.FollowPrep); пересобрать — готовки отменяются, их еды закрывает план по цепочке 6.4. Вопрос
// снимается в той же транзакции, под замком недели: два ответа (владелица и Tick) не сделают дело дважды.
func ResolvePrep(db *gorm.DB, org, routineID uint, date time.Time, action string) error {
	date = clock.Day(date)
	row, err := Covering(db, org, date)
	if err != nil {
		return err
	}
	if row == nil {
		return ErrNotFound
	}
	switch action {
	case PrepMove:
		err = movePrep(db, org, row.ID, routineID, date)
	case PrepRebuild:
		err = rebuildWithoutPrep(db, org, row.ID, routineID, date)
	default:
		return ErrState
	}
	if err != nil {
		return err
	}
	SyncFrom(db, org)
	return nil
}

// takePending — под замком недели и строки плана: вопрос «день заготовки не состоялся» ещё ждёт ответа — снять его
// (пишет вызывающий, в своей транзакции). Нет вопроса — ErrNotFound (уже ответили).
func takePending(tx *gorm.DB, org, planID, routineID uint, date time.Time) (*Plan, Pending, error) {
	if err := lockWeek(tx, org, Monday(date)); err != nil {
		return nil, Pending{}, err
	}
	p, err := lockRow(tx, org, planID)
	if err != nil {
		return nil, Pending{}, err
	}
	var got *Pending
	keep := make([]Pending, 0, len(p.Pending))
	for i, x := range p.Pending {
		if x.Kind == PendingPrepMissed && x.Date == date.Format(dateFormat) && x.RoutineID == routineID {
			got = &p.Pending[i]
			continue
		}
		keep = append(keep, x)
	}
	if got == nil || p.Row.State != models.PlanApproved {
		return nil, Pending{}, ErrNotFound
	}
	pend := *got
	p.Pending = keep
	return p, pend, nil
}

// movePrep — «Не делать» у дня заготовки становится «Перенести»: задача встаёт в новый день, готовки — за ней.
func movePrep(db *gorm.DB, org, planID, routineID uint, date time.Time) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := shopping.LockLive(tx, org); err != nil {
			return err
		}
		if err := batches.Lock(tx, org); err != nil {
			return err
		}
		p, pend, err := takePending(tx, org, planID, routineID, date)
		if err != nil {
			return err
		}
		if pend.MoveTo == "" {
			return ErrNoMove
		}
		to, err := time.Parse(dateFormat, pend.MoveTo)
		if err != nil {
			return ErrNoMove
		}
		for _, d := range []time.Time{date, to} {
			if err := routines.LockDay(tx, org, d); err != nil {
				return err
			}
		}
		var dec models.RoutineDayDecision
		if err := tx.Where("routine_id = ? AND date = ? AND action = ?", routineID, date, models.DecisionSkip).First(&dec).Error; err != nil {
			return err
		}
		moved := routines.StashedTaskIDs(dec.Kept)
		if err := tx.Model(&dec).Updates(map[string]any{"action": models.DecisionMove, "target_date": to}).Error; err != nil {
			return err
		}
		s, err := models.EnsureDailySchedule(tx, org, to, false)
		if err != nil {
			return err
		}
		routines.MaterializeDay(tx, org, &s, to)
		if err := batches.FollowPrep(tx, org, routineID, moved, to); err != nil {
			return err
		}
		if err := batches.SyncTx(tx, org); err != nil {
			return err
		}
		var now models.ScheduleTask // план — за готовкой: иначе её дни в нём остались бы прежними
		if err := tx.Model(&models.ScheduleTask{}).Select("schedule_tasks.*").Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
			Where("schedule_tasks.organization_id = ? AND schedule_tasks.routine_id = ? AND ds.date = ? AND schedule_tasks.completed = false", org, routineID, to).
			Limit(1).Find(&now).Error; err != nil {
			return err
		}
		if now.ID != 0 {
			if err := p.followPrep(tx, org, prepShift{task: now, from: date, to: to}); err != nil {
				return err
			}
		}
		if err := shopping.SyncTx(tx, org, nil); err != nil {
			return err
		}
		return p.write(tx, 0, p.atOf)
	})
}

// rebuildWithoutPrep — день заготовки не состоялся и его не переносят: его готовки отменяются (еды получают своё
// обратно, пакеты не появятся), затронутые слоты план пересобирает без этого дня (цепочка 6.4).
func rebuildWithoutPrep(db *gorm.DB, org, planID, routineID uint, date time.Time) error {
	week := Monday(date)
	return db.Transaction(func(tx *gorm.DB) error {
		if err := shopping.LockLive(tx, org); err != nil {
			return err
		}
		if err := batches.Lock(tx, org); err != nil {
			return err
		}
		p, _, err := takePending(tx, org, planID, routineID, date)
		if err != nil {
			return err
		}
		cooks, err := prepCooks(tx, org, routineID, date)
		if err != nil {
			return err
		}
		changed, err := fedSlots(tx, org, week, cooks)
		if err != nil {
			return err
		}
		if _, err := batches.CancelPrepCooks(tx, org, cooks); err != nil {
			return err
		}
		if err := p.withoutPrep(tx, org, date, changed); err != nil {
			return err
		}
		if err := batches.SyncTx(tx, org); err != nil {
			return err
		}
		if err := shopping.SyncTx(tx, org, nil); err != nil { // отменённое уходит из списка (только уменьшает)
			return err
		}
		return p.write(tx, 0, p.atOf)
	})
}

// fedSlots — слоты недели week, которые кормят части готовок cooks (в базе). Звать до их отмены.
func fedSlots(tx *gorm.DB, org uint, week time.Time, cooks []models.Cook) ([]weekplan.SlotKey, error) {
	if len(cooks) == 0 {
		return nil, nil
	}
	ds, err := loadDays(tx, org, week, week.AddDate(0, 0, 6))
	if err != nil {
		return nil, err
	}
	ids := make([]uint, len(cooks))
	for i, c := range cooks {
		ids[i] = c.ID
	}
	var parts []models.Batch
	if err := tx.Where("cook_id IN ? AND state <> ? AND eat_task_id IS NOT NULL", ids, models.BatchCancelled).Order("id").
		Find(&parts).Error; err != nil {
		return nil, err
	}
	var out []weekplan.SlotKey
	for i := range parts {
		if m := ds.byTask[parts[i].EatTaskID]; m != nil {
			if k, ok := ds.keyOf(parts[i].EatTaskID, m.positionOf(&parts[i])); ok {
				out = append(out, k)
			}
		}
	}
	return out, nil
}

// withoutPrep — готовки впрок дня date нет: слоты changed и те, что она кормила по плану, пересобираются без неё
// (цепочка 6.4). «Нужно пересобрать» не ставится: это и есть пересборка. Не сошлось — ErrInvalid, план не меняется.
func (p *Plan) withoutPrep(tx *gorm.DB, org uint, date time.Time, changed []weekplan.SlotKey) error {
	wd := wdate(date)
	cooks := p.Core.Cooks[:0:0]
	for _, c := range p.Core.Cooks {
		if c.Slot == nil && c.Date == wd {
			for _, part := range c.Parts {
				changed = append(changed, part.Slot)
			}
			if len(c.Parts) == 0 {
				continue // одни заготовки в запас: готовить их больше негде
			}
		}
		cooks = append(cooks, c)
	}
	g, err := gather(tx, org, p.Row.Week, p.Row.Version+1, pinsOf(p), map[weekplan.Date]bool{wd: true})
	if err != nil {
		return err
	}
	was := p.Core.Cooks
	p.Core.Cooks = cooks
	core := prevFor(p, g)
	p.Core.Cooks = was
	sort.Slice(changed, func(i, j int) bool { return changed[i].String() < changed[j].String() })
	for _, k := range changed {
		core = weekplan.Replan(core, g.in, k)
	}
	if len(changed) == 0 {
		core = weekplan.Replan(core, g.in, weekplan.SlotKey{})
	}
	if err := weekplan.Validate(g.in, core); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	p.Core, p.atOf = core, g.at
	p.prepDaysNow(g.in, date)
	return nil
}

// prevFor — прошлый план без того, что уже в днях: заведённое входит в вход ядра само (показанное закреплено, готовки
// базы зафиксированы), и копия из плана его бы задвоила.
func prevFor(p *Plan, g *gathered) weekplan.Plan {
	made := map[weekplan.SlotKey]bool{}
	for k := range g.slots {
		mk := mealKey{k.RoutineID, k.Date, g.at.of(k)}
		if m := g.days.meals[mk]; m != nil && m.dishes[k.Position] != nil {
			d := m.dishes[k.Position]
			if d.RecipeID != nil || d.BatchID != nil || m.eats[k.Position] != nil {
				made[k] = true
			}
		}
	}
	out := weekplan.Plan{Week: p.Core.Week, Seed: g.in.Seed}
	for _, sp := range p.Core.Slots {
		if !made[sp.Key] {
			out.Slots = append(out.Slots, sp)
		}
	}
	for _, c := range p.Core.Cooks {
		touched := false
		for _, part := range c.Parts {
			touched = touched || made[part.Slot]
		}
		if !touched {
			out.Cooks = append(out.Cooks, c)
		}
	}
	return out
}

// Tick — часовой (и десятиминутный) обход: «День заготовки не состоялся» без ответа 2 часа — решаем сами (перенос, если
// можно, иначе пересборка); утверждённые недели досверяются с днями (день, заведённый внутри чужой транзакции).
func Tick(db *gorm.DB) {
	var rows []models.WeekPlan
	now := clock.Now()
	db.Where("state = ? AND week BETWEEN ? AND ?", models.PlanApproved, Monday(now.AddDate(0, 0, -7)), Horizon(now)).
		Order("id").Find(&rows)
	for _, row := range rows {
		// Паника на данных одного дома не роняет сервер (фоновая работа вне gin.Recovery) и не мешает остальным домам:
		// иначе после перезапуска тот же план снова уронил бы его через 10 минут.
		safely(fmt.Sprintf("tick org %d week %s", row.OrganizationID, row.Week.Format(dateFormat)), func() { tickPlan(db, row) })
	}
}

// safely выполняет f и пишет в лог панику вместо того, чтобы отдать её наверх.
func safely(what string, f func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("plans: %s: panic: %v", what, r)
		}
	}()
	f()
}

// tickPlan — обход одной утверждённой недели (Tick).
func tickPlan(db *gorm.DB, row models.WeekPlan) {
	var pend []Pending
	if unjson(row.Pending, &pend) != nil {
		return
	}
	for _, x := range pend {
		if x.Kind != PendingPrepMissed || clock.Now().Before(x.Deadline) {
			continue
		}
		d, err := time.Parse(dateFormat, x.Date)
		if err != nil {
			continue
		}
		action := PrepRebuild
		if x.MoveTo != "" {
			action = PrepMove
		}
		if err := ResolvePrep(db, row.OrganizationID, x.RoutineID, d, action); err != nil {
			log.Printf("plans: auto %s prep %s for org %d: %v", action, x.Date, row.OrganizationID, err)
			if errors.Is(err, ErrNoMove) {
				_ = ResolvePrep(db, row.OrganizationID, x.RoutineID, d, PrepRebuild)
			}
		}
	}
	if err := SyncWeek(db, row.OrganizationID, row.Week); err != nil {
		log.Printf("plans: sync week %s for org %d: %v", row.Week.Format(dateFormat), row.OrganizationID, err)
	}
}

// ErrNotKidMeal — «Не ела» — только у детской еды и её блюда.
var ErrNotKidMeal = errors.New("not_kid_meal")

// Refuse — «Не ела» у блюда детской еды (С5): рецепт уходит из детских слотов на «Не ела убирает на» недель.
// Повтор у той же еды не считается дважды. Возвращает, сколько раз рецепт «не ела» за этот срок.
func Refuse(db *gorm.DB, org, taskID, recipeID uint, actor *uint) (int64, error) {
	var t models.ScheduleTask
	if err := db.Where("organization_id = ?", org).First(&t, taskID).Error; err != nil {
		return 0, err
	}
	var r models.Routine
	if t.RoutineID == nil || db.First(&r, *t.RoutineID).Error != nil || !r.ForKid {
		return 0, ErrNotKidMeal
	}
	var n int64
	db.Model(&models.TaskDish{}).Where("task_id = ? AND recipe_id = ?", taskID, recipeID).Count(&n)
	if n == 0 {
		db.Model(&models.Batch{}).Where("eat_task_id = ? AND recipe_id = ? AND state <> ?", taskID, recipeID, models.BatchCancelled).Count(&n)
	}
	if n == 0 {
		return 0, ErrNotKidMeal
	}
	var s models.DailySchedule
	if err := db.First(&s, t.ScheduleID).Error; err != nil {
		return 0, err
	}
	ref := models.KidRefusal{OrganizationID: org, RecipeID: recipeID, TaskID: taskID, Date: s.Date, ByUserID: actor}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&ref).Error; err != nil {
		return 0, err
	}
	return Refusals(db, org, recipeID), nil
}

// Unrefuse — сняли «Не ела» (нажали по ошибке).
func Unrefuse(db *gorm.DB, org, taskID, recipeID uint) (int64, error) {
	var t models.ScheduleTask
	if err := db.Select("id").Where("organization_id = ?", org).First(&t, taskID).Error; err != nil {
		return 0, err
	}
	if err := db.Where("organization_id = ? AND task_id = ? AND recipe_id = ?", org, taskID, recipeID).Delete(&models.KidRefusal{}).Error; err != nil {
		return 0, err
	}
	return Refusals(db, org, recipeID), nil
}

// Refusals — сколько раз рецепт «не ела» за срок правила (счётчик в рецепте).
func Refusals(db *gorm.DB, org, recipeID uint) int64 {
	weeks := LoadRules(db, org).RefusalWeeks
	var n int64
	db.Model(&models.KidRefusal{}).Where("organization_id = ? AND recipe_id = ? AND date >= ?", org, recipeID,
		clock.OrgToday(db, org).AddDate(0, 0, -7*weeks)).Count(&n)
	return n
}

// KidSimple — «Малыш на простом N дней» (С5): детские слоты по этот день — без готовки. Пакеты, отданные детским едам
// этих дней, возвращаются в запас (не в мусор); не заведённые дни утверждённого плана пересобираются.
func KidSimple(db *gorm.DB, org uint, days int) (Rules, error) {
	r := LoadRules(db, org)
	today := clock.OrgToday(db, org)
	r.KidSimpleUntil = ""
	if days > 0 {
		r.KidSimpleUntil = today.AddDate(0, 0, days-1).Format(dateFormat)
	}
	if err := SaveRules(db, org, r); err != nil {
		return r, err
	}
	if days <= 0 {
		return r, nil
	}
	until := today.AddDate(0, 0, days-1)
	// Пакеты в детских едах этих дней — назад в запас.
	var packs []uint
	db.Raw(`SELECT b.id FROM batches b JOIN schedule_tasks st ON st.id = b.eat_task_id
		JOIN daily_schedules ds ON ds.id = st.schedule_id JOIN routines r ON r.id = st.routine_id
		WHERE b.organization_id = ? AND b.best_before IS NOT NULL AND b.state = ? AND r.for_kid AND st.completed = false
		AND ds.date BETWEEN ? AND ?`, org, models.BatchPlanned, today, until).Scan(&packs)
	if len(packs) > 0 {
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := shopping.LockLive(tx, org); err != nil {
				return err
			}
			if err := batches.Lock(tx, org); err != nil {
				return err
			}
			for _, id := range packs {
				if _, err := batches.Cancel(tx, org, id); err != nil {
					return err
				}
			}
			return shopping.SyncTx(tx, org, nil)
		})
		if err != nil {
			return r, err
		}
	}
	for w := Monday(today); !w.After(until); w = w.AddDate(0, 0, 7) {
		if err := replanKids(db, org, w, today, until); err != nil {
			return r, err
		}
	}
	return r, nil
}

// replanKids — детские слоты [from, to] утверждённого плана недели week заново (во входе они уже «без готовки»).
func replanKids(db *gorm.DB, org uint, week, from, to time.Time) error {
	row, err := Covering(db, org, week)
	if err != nil || row == nil {
		return err
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := lockWeek(tx, org, week); err != nil {
			return err
		}
		p, err := lockRow(tx, org, row.ID)
		if err != nil {
			return err
		}
		g, err := gather(tx, org, week, p.Row.Version+1, pinsOf(p), nil)
		if err != nil {
			return err
		}
		core := prevFor(p, g)
		for _, sp := range p.Core.Slots {
			if d := tdate(sp.Key.Date); sp.ForKid && !d.Before(from) && !d.After(to) {
				core = weekplan.Replan(core, g.in, sp.Key)
			}
		}
		if err := weekplan.Validate(g.in, core); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		p.Core = core
		return p.write(tx, 0, g.at)
	})
	if err != nil {
		return err
	}
	return SyncWeek(db, org, week)
}
