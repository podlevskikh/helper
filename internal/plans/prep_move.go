package plans

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/shopping"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// «Перенести или отменить» готовку впрок (контракт §4.3, §14.18, §15 С5, С8, С10, С14). Вся правка — одна транзакция:
// решение и строка задачи (routines), готовки и части (batches), утверждённый план недели и следующей (готовка впрок
// конца недели кормит её начало, CR-16), покупки. План при этом не «нужно пересобрать»: меняем только то, что задето.

// Почему день закрыт — в порядке важности.
const (
	ClosedPassed    = "passed"
	ClosedDayOff    = "day_off"
	ClosedHasPrep   = "has_prep"
	ClosedAfterMeal = "after_meal"
)

// ErrDayClosed — в этот день и время готовку не поставить (или уже не отменить).
type ErrDayClosed struct{ Reason string }

func (e ErrDayClosed) Error() string { return "day_closed: " + e.Reason }

// ErrBadDate и ErrBadTime — не тот день (другая неделя) или время (пустое, где оно задано распорядком).
var (
	ErrBadDate = errors.New("bad_date")
	ErrBadTime = errors.New("bad_time")
)

var errPrepRetry = errors.New("prep moved meanwhile")

// PrepOption — день недели готовки: можно ли поставить её туда.
type PrepOption struct {
	Date   string `json:"date"`
	Open   bool   `json:"open"`
	Reason string `json:"reason,omitempty"`
}

// PrepMoved — итог переноса.
type PrepMoved struct {
	TaskID uint   `json:"task_id"`
	Date   string `json:"date"`
	Time   string `json:"time"`
	// CanUndo — прежний день и время ещё открыты: «Вернуть» — тот же перенос обратно.
	CanUndo bool `json:"can_undo"`
	// Changed — что поменяли: ChangedDay, ChangedTime или "" (уже стояла там: повтор запроса). Для события.
	Changed string `json:"-"`
}

// Значения PrepMoved.Changed: другой день (и если время тоже другое) или только время.
const (
	ChangedDay  = "day"
	ChangedTime = "time"
)

// ChangedMeal — еда, которую кормила отменённая готовка.
type ChangedMeal struct {
	TaskID uint   `json:"task_id"`
	Date   string `json:"date"`
}

// PrepCancelled — итог отмены.
type PrepCancelled struct {
	Date  string        `json:"date"`
	Meals []ChangedMeal `json:"meals_changed"`
	// Growth — продукты вернувшихся блюд ждут «Взять из меню»: сам список не растёт.
	Growth bool `json:"shopping_growth"`
	// Repeated — отменили раньше, этот запрос ничего не менял.
	Repeated bool `json:"-"`
}

// mealAt — еда, которую ждёт готовка: день и «ЧЧ:ММ».
type mealAt struct {
	date time.Time
	at   string
}

// prepMover — готовка впрок и всё, от чего зависит, открыт ли день.
type prepMover struct {
	db    *gorm.DB
	org   uint
	p     *routines.PrepTask
	loc   *time.Location
	now   time.Time
	today time.Time
	who   uint
	meals []mealAt
}

func newMover(db *gorm.DB, org uint, p *routines.PrepTask) (*prepMover, error) {
	m := &prepMover{db: db, org: org, p: p, loc: clock.OrgLocation(db, org), now: clock.Now(), today: clock.OrgToday(db, org),
		who: p.Executor(db)}
	var err error
	m.meals, err = m.prepMeals()
	return m, err
}

// upcoming — еда ещё впереди (прошедшая сегодня готовку не держит).
func (m *prepMover) upcoming(x mealAt) bool {
	d := time.Date(x.date.Year(), x.date.Month(), x.date.Day(), 0, 0, 0, 0, m.loc)
	t, err := time.Parse("15:04", x.at)
	if err != nil {
		return m.now.Before(d.AddDate(0, 0, 1))
	}
	return time.Date(d.Year(), d.Month(), d.Day(), t.Hour(), t.Minute(), 0, 0, m.loc).After(m.now)
}

// prepMeals — еды впереди, которые кормит готовка: части в базе, блюда из её основы (BaseTaskID, B9) и части
// утверждённого плана в дни, которых ещё не завели.
func (m *prepMover) prepMeals() ([]mealAt, error) {
	var rows []struct {
		Date time.Time
		Time string
	}
	if err := m.db.Raw(`SELECT ds.date, st.time FROM batches b JOIN cooks c ON c.id = b.cook_id
		JOIN schedule_tasks st ON st.id = COALESCE(NULLIF(b.eat_task_id, 0), b.base_task_id)
		JOIN daily_schedules ds ON ds.id = st.schedule_id
		WHERE c.organization_id = ? AND c.task_id = ? AND c.prep AND b.state = ? AND NOT st.completed`,
		m.org, m.p.Task.ID, models.BatchPlanned).Scan(&rows).Error; err != nil {
		return nil, err
	}
	var out []mealAt
	for _, r := range rows {
		out = append(out, mealAt{clock.Day(r.Date.UTC()), r.Time})
	}
	if !LoadRules(m.db, m.org).Autoplan {
		return slices.DeleteFunc(out, func(x mealAt) bool { return !m.upcoming(x) }), nil
	}
	week := Monday(m.p.Date)
	ds, err := loadDays(m.db, m.org, week, week.AddDate(0, 0, 13))
	if err != nil {
		return nil, err
	}
	for _, w := range []time.Time{week, week.AddDate(0, 0, 7)} {
		p, err := find(m.db, m.org, w, models.PlanApproved)
		if err != nil {
			return nil, err
		}
		if p == nil {
			continue
		}
		for _, c := range p.Core.Cooks {
			if c.Slot != nil || c.Fixed || c.Date != wdate(m.p.Date) {
				continue
			}
			for _, part := range c.Parts {
				if !ds.made[part.Slot.Date] {
					out = append(out, mealAt{tdate(part.Slot.Date), p.at(part.Slot)})
				}
			}
		}
	}
	return slices.DeleteFunc(out, func(x mealAt) bool { return !m.upcoming(x) }), nil
}

// closed — почему готовку не поставить в день date на время at; "" — можно. Нынешние день и время открыты всегда.
func (m *prepMover) closed(date time.Time, at string) (string, error) {
	same := date.Equal(m.p.Date)
	if same && at == m.p.Task.Time {
		return "", nil
	}
	if date.Before(m.today) || at != "" && !m.upcoming(mealAt{date, at}) {
		return ClosedPassed, nil
	}
	if !same {
		if m.who != 0 && !calendar.IsWorking(m.db, m.org, m.who, date) {
			return ClosedDayOff, nil
		}
		busy, err := routines.PrepBusy(m.db, m.p, date)
		if err != nil {
			return "", err
		}
		if !busy {
			busy, err = plannedPrepOn(m.db, m.org, date)
		}
		if err != nil {
			return "", err
		}
		if busy {
			return ClosedHasPrep, nil
		}
	}
	end := models.PrepEnd(date, at, models.PrepDuration(m.p.Task), m.loc)
	for _, x := range m.meals {
		if !models.AfterPrep(end, x.date, x.at, m.loc) {
			return ClosedAfterMeal, nil
		}
	}
	return "", nil
}

// plannedPrepOn — утверждённый план готовит впрок в день date, а в дне этих готовок ещё нет (их ставит сверка, когда
// заведут дни еды): задача дня пока пустая и скрытая, но занята.
func plannedPrepOn(db *gorm.DB, org uint, date time.Time) (bool, error) {
	if !LoadRules(db, org).Autoplan {
		return false, nil
	}
	var n int64
	err := db.Table("week_plan_cooks c").Joins("JOIN week_plans w ON w.id = c.week_plan_id").
		Where("w.organization_id = ? AND w.state = ? AND c.slot_routine_id IS NULL AND c.fixed = false AND c.date = ?",
			org, models.PlanApproved, date).
		// Готовку из дня убрали — план её больше не ставит.
		Where(`NOT EXISTS (SELECT 1 FROM cooks k WHERE k.organization_id = w.organization_id AND k.week_plan_id = w.id AND k.prep
			AND k.recipe_id = c.recipe_id AND k.date = ? AND k.state = ?)`, date, models.CookCancelled).Count(&n).Error
	return n > 0, err
}

// PrepDays — куда можно перенести готовку впрок id: дни её недели с сегодня. at — новое время (nil — нынешнее).
func PrepDays(db *gorm.DB, org, id uint, at *string) (date, tm string, days []PrepOption, err error) {
	p, err := routines.LoadPrepTask(db, org, id, false)
	if err != nil {
		return "", "", nil, err
	}
	tm = p.Task.Time
	if at != nil {
		tm = *at
	}
	if err := checkTime(p, tm); err != nil {
		return "", "", nil, err
	}
	m, err := newMover(db, org, p)
	if err != nil {
		return "", "", nil, err
	}
	days = []PrepOption{}
	week := Monday(p.Date)
	for d := week; d.Before(week.AddDate(0, 0, 7)); d = d.AddDate(0, 0, 1) {
		if d.Before(m.today) {
			continue
		}
		why, err := m.closed(d, tm)
		if err != nil {
			return "", "", nil, err
		}
		days = append(days, PrepOption{Date: d.Format(dateFormat), Open: why == "", Reason: why})
	}
	return p.Date.Format(dateFormat), p.Task.Time, days, nil
}

func checkTime(p *routines.PrepTask, at string) error {
	if at == "" {
		if p.AnyTime() {
			return nil
		}
		return ErrBadTime
	}
	if t, err := time.Parse("15:04", at); err != nil || t.Format("15:04") != at {
		return ErrBadTime
	}
	return nil
}

// prepTx — транзакция над готовкой впрок id: замки в общем порядке (покупки → партии → недели → дни), потом f. day —
// день переноса (nil — отмена). plans — утверждённые планы недели готовки и следующей.
func prepTx(db *gorm.DB, org, id uint, day *time.Time, f func(tx *gorm.DB, p *routines.PrepTask, plans []*Plan) error) error {
	var err error
	for try := 0; try < 3; try++ {
		err = db.Transaction(func(tx *gorm.DB) error {
			if err := batches.Lock(tx, org); err != nil { // сначала берёт живой список покупок
				return err
			}
			was, err := routines.LoadPrepTask(tx, org, id, false)
			if err != nil {
				return err
			}
			week := Monday(was.Date)
			var approved []*Plan
			for _, w := range []time.Time{week, week.AddDate(0, 0, 7)} {
				if err := lockWeek(tx, org, w); err != nil {
					return err
				}
				row, err := Covering(tx, org, w)
				if err != nil {
					return err
				}
				if row == nil || !LoadRules(tx, org).Autoplan { // автоплан выключили — дни живут сами
					continue
				}
				p, err := lockRow(tx, org, row.ID)
				if err != nil {
					return err
				}
				approved = append(approved, p)
			}
			dates := []time.Time{was.Date, was.Origin}
			if day != nil {
				dates = append(dates, *day)
			}
			slices.SortFunc(dates, time.Time.Compare)
			for _, d := range slices.CompactFunc(dates, time.Time.Equal) {
				if err := routines.LockDay(tx, org, d); err != nil {
					return err
				}
			}
			p, err := routines.LoadPrepTask(tx, org, id, true)
			if err != nil {
				return err
			}
			if !p.Date.Equal(was.Date) || !p.Origin.Equal(was.Origin) { // переехала, пока ждали замок
				return errPrepRetry
			}
			return f(tx, p, approved)
		})
		if !errors.Is(err, errPrepRetry) {
			return err
		}
	}
	return err
}

// touched — день отметили или что-то в нём уже сделали: ни перенести, ни отменить (§14.18).
func touched(tx *gorm.DB, org uint, t models.ScheduleTask) (bool, error) {
	if t.Completed {
		return true, nil
	}
	var n int64
	err := tx.Model(&models.Cook{}).Where("organization_id = ? AND task_id = ? AND prep = ?", org, t.ID, true).
		Where("state IN ? OR (state = ? AND not_done_at IS NOT NULL)", []string{models.CookCooked, models.CookPartial},
			models.CookPlanned).Count(&n).Error
	return n > 0, err
}

// MovePrep переставляет готовку впрок id на день date той же недели и время at (nil — нынешнее): тот же номер задачи,
// готовки и выбор посуды едут с ней. Повтор с тем же днём и временем ничего не меняет.
func MovePrep(db *gorm.DB, org, id uint, date time.Time, at *string, actor uint) (*PrepMoved, error) {
	date = clock.Day(date)
	var out *PrepMoved
	moved := false
	err := prepTx(db, org, id, &date, func(tx *gorm.DB, p *routines.PrepTask, approved []*Plan) error {
		tm := p.Task.Time
		if at != nil {
			tm = *at
		}
		if err := checkTime(p, tm); err != nil {
			return err
		}
		if !Monday(date).Equal(Monday(p.Date)) {
			return ErrBadDate
		}
		out = &PrepMoved{TaskID: id, Date: date.Format(dateFormat), Time: tm}
		if date.Equal(p.Date) && tm == p.Task.Time {
			return nil // уже там (повтор запроса)
		}
		if done, err := touched(tx, org, p.Task); err != nil || done {
			return errors.Join(err, errWhen(done, routines.ErrAlreadyDone))
		}
		m, err := newMover(tx, org, p)
		if err != nil {
			return err
		}
		if why, err := m.closed(date, tm); err != nil || why != "" {
			return errors.Join(err, errWhen(why != "", ErrDayClosed{why}))
		}
		from, fromAt, origin := p.Date, p.Task.Time, p.Origin
		if err := routines.MovePrepTask(tx, p, date, tm, actor); err != nil {
			if errors.Is(err, routines.ErrPrepThere) {
				return ErrDayClosed{ClosedHasPrep}
			}
			return err
		}
		if err := batches.MovedPrep(tx, org, id, date); err != nil {
			return err
		}
		if err := batches.SyncTx(tx, org); err != nil {
			return err
		}
		for _, pl := range approved {
			was := pl.stamp()
			pl.dropMissed(p.Task.RoutineID, origin, from)
			if err := pl.followPrep(tx, org, prepShift{task: p.Task, from: from, fromAt: fromAt, to: date}); err != nil {
				return err
			}
			if pl.stamp() == was {
				continue // этой недели готовка не касалась: версию не трогаем
			}
			if err := pl.write(tx, 0, pl.atOf); err != nil {
				return err
			}
		}
		if err := shopping.SyncTx(tx, org, &actor); err != nil {
			return err
		}
		moved, out.Changed = true, ChangedTime
		if !date.Equal(from) {
			out.Changed = ChangedDay
		}
		// «Вернуть» — тот же перенос обратно: предлагаем, только если прежний день и время ещё открыты (С8).
		if m, err = newMover(tx, org, p); err != nil {
			return err
		}
		why, err := m.closed(from, fromAt)
		out.CanUndo = why == "" && checkTime(p, fromAt) == nil
		return err
	})
	if err != nil {
		return nil, err
	}
	if moved {
		prepSettled(db, org)
	}
	return out, nil
}

// CancelPrep отменяет готовку впрок id: в дне её нет, задуманные готовки отменены, еды, которые её ждали, получают своё
// или подбираются заново в той же транзакции. Вопрос «перенести или пересобрать» не задаём: человек уже ответил.
func CancelPrep(db *gorm.DB, org, id uint, actor uint) (*PrepCancelled, error) {
	var out *PrepCancelled
	var dates []string
	var before map[string]bool
	err := prepTx(db, org, id, nil, func(tx *gorm.DB, p *routines.PrepTask, approved []*Plan) error {
		out = &PrepCancelled{Date: p.Date.Format(dateFormat), Meals: []ChangedMeal{}}
		if done, err := touched(tx, org, p.Task); err != nil || done {
			return errors.Join(err, errWhen(done, routines.ErrAlreadyDone))
		}
		if p.Date.Before(clock.OrgToday(tx, org)) {
			return ErrDayClosed{ClosedPassed}
		}
		cooks, err := batches.PlannedPrep(tx, org, id)
		if err != nil {
			return err
		}
		fed := make([][]weekplan.SlotKey, len(approved))
		for i, pl := range approved {
			if fed[i], err = fedSlots(tx, org, pl.Row.Week, cooks); err != nil {
				return err
			}
		}
		var eats []uint
		for _, c := range cooks {
			var ids []uint
			if err := tx.Model(&models.Batch{}).Where("cook_id = ? AND state <> ? AND eat_task_id IS NOT NULL", c.ID,
				models.BatchCancelled).Pluck("eat_task_id", &ids).Error; err != nil {
				return err
			}
			eats = append(eats, ids...)
		}
		ids := make([]uint, len(cooks))
		for i, c := range cooks {
			ids[i] = c.ID
		}
		based, err := batches.BaseMeals(tx, org, ids) // блюда из основы этой готовки
		if err != nil {
			return err
		}
		for _, x := range based {
			eats = append(eats, x.TaskID)
		}
		if dates, err = datesOf(tx, eats); err != nil {
			return err
		}
		if before, err = shopping.Growing(tx, org, dates); err != nil {
			return err
		}
		lost, err := batches.CancelPrepCooks(tx, org, cooks)
		if err != nil {
			return err
		}
		seen := map[uint]bool{}
		for _, b := range lost {
			if !seen[b.EatTaskID] {
				seen[b.EatTaskID] = true
				out.Meals = append(out.Meals, ChangedMeal{b.EatTaskID, b.EatDate.UTC().Format(dateFormat)})
			}
		}
		date, origin := p.Date, p.Origin
		if err := routines.CancelPrepTask(tx, p, actor); err != nil {
			return err
		}
		for i, pl := range approved {
			was := pl.stamp()
			pl.dropMissed(p.Task.RoutineID, origin, date)
			if err := pl.cancelPrep(tx, org, date, fed[i]); err != nil {
				return err
			}
			if pl.stamp() == was {
				continue // этой недели готовка не касалась: версию не трогаем
			}
			if err := pl.write(tx, 0, pl.atOf); err != nil {
				return err
			}
		}
		if err := batches.SyncTx(tx, org); err != nil {
			return err
		}
		// Блюда, которым другой основы не нашлось: теперь их готовят целиком.
		still := models.BaseDishes(tx, eats)
		now := prepMover{loc: clock.OrgLocation(tx, org), now: clock.Now()}
		for _, x := range based {
			if !seen[x.TaskID] && !still[x.TaskID][x.RecipeID] && now.upcoming(mealAt{x.Date, x.Time}) {
				seen[x.TaskID] = true
				out.Meals = append(out.Meals, ChangedMeal{x.TaskID, x.Date.Format(dateFormat)})
			}
		}
		slices.SortFunc(out.Meals, func(a, b ChangedMeal) int {
			return cmp.Or(strings.Compare(a.Date, b.Date), cmp.Compare(a.TaskID, b.TaskID))
		})
		return shopping.SyncTx(tx, org, &actor)
	})
	if errors.Is(err, gorm.ErrRecordNotFound) { // повтор: уже отменили
		day, was, err2 := routines.PrepCancelled(db, org, id)
		if err2 != nil {
			return nil, err2
		}
		if was {
			return &PrepCancelled{Date: day.Format(dateFormat), Meals: []ChangedMeal{}, Repeated: true}, nil
		}
	}
	if err != nil {
		return nil, err
	}
	prepSettled(db, org) // еды без блюда получают его по плану здесь — рост списка виден только после
	after, err := shopping.Growing(db, org, dates)
	if err != nil {
		return nil, err
	}
	for k := range after {
		out.Growth = out.Growth || !before[k]
	}
	return out, nil
}

// datesOf — дни еды tasks.
func datesOf(tx *gorm.DB, tasks []uint) ([]string, error) {
	if len(tasks) == 0 {
		return nil, nil
	}
	var ds []time.Time
	err := tx.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.id IN ?", tasks).Distinct("ds.date").Order("ds.date").Pluck("ds.date", &ds).Error
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.UTC().Format(dateFormat)
	}
	return out, err
}

// prepSettled — после коммита: дни заводятся и сверяются с планом, черновики узнают новый день готовки.
func prepSettled(db *gorm.DB, org uint) {
	shopping.EnsureDays(db, org)
	SyncFrom(db, org)
	SyncDrafts(db, org)
}

func errWhen(v bool, err error) error {
	if v {
		return err
	}
	return nil
}

// ── План недели ──────────────────────────────────────────────────────────────

// prepShift — готовка впрок task переехала из дня from (время fromAt) в день to; время новое — в задаче.
type prepShift struct {
	task     models.ScheduleTask
	from, to time.Time
	fromAt   string
}

// followPrep — готовки плана идут за готовкой впрок: день, время, исполнитель и место частей. Блюда недели те же;
// пересобираются только слоты, которым новый день не подходит (heal). Строка плана пишется вызывающим.
func (p *Plan) followPrep(tx *gorm.DB, org uint, s prepShift) error {
	moved := p.shiftPrep(tx, org, s)
	if len(moved) > 0 {
		if ok, _, err := p.heal(tx, org, moved); err != nil {
			return err
		} else if !ok {
			// Не сошлось: эти еды стоят со своими блюдами, сверка дня примет их в план или пометит.
			log.Printf("plans: prep moved %s → %s, plan %d of org %d: %d slots not healed", s.from.Format(dateFormat),
				s.to.Format(dateFormat), p.Row.ID, org, len(moved))
		}
	}
	if p.Row.PrepDays == "" {
		return nil
	}
	g, err := gather(tx, org, p.Row.Week, p.Row.Version+1, pinsOf(p), nil)
	if err != nil {
		return err
	}
	p.prepDaysNow(g.in, s.from, s.to)
	return nil
}

// shiftPrep — followPrep без пересборки; возвращает слоты, чья часть в новый день не подходит.
func (p *Plan) shiftPrep(tx *gorm.DB, org uint, s prepShift) []weekplan.SlotKey {
	from, to := wdate(s.from), wdate(s.to)
	start := wclock(s.task.Time)
	dur := models.PrepDuration(s.task)
	loc := clock.OrgLocation(tx, org)
	end := models.PrepEnd(s.to, s.task.Time, dur, loc)
	kidStock := models.KidStockOn(tx, org)
	now := weekplan.Input{Now: clock.Now(), Location: loc}
	// Две готовки впрок в дне (дома без пачки): едут готовки этой — по её времени.
	var others int64
	tx.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("ds.organization_id = ? AND ds.date = ? AND schedule_tasks.task_type = ? AND schedule_tasks.id <> ?", org, s.from,
			models.TaskPrep, s.task.ID).Count(&others)
	var lost []weekplan.SlotKey
	for i := range p.Core.Cooks {
		c := &p.Core.Cooks[i]
		if c.Slot != nil || c.Date != from || others > 0 && c.Start != wclock(s.fromAt) {
			continue
		}
		var rec models.Recipe
		tx.Where("organization_id = ?", org).Limit(1).Find(&rec, c.RecipeID)
		was := c.ID
		if strings.HasPrefix(c.ID, "p:") { // как weekplan.prepCookID: два дня с одним рецептом не сойдутся номером
			c.ID = fmt.Sprintf("p:%s/%s/%d", to, start, c.RecipeID)
		}
		c.Date, c.Start, c.ReadyBy = to, start, start+weekplan.Clock(dur)
		if s.task.AssignedToUserID != nil {
			c.PersonID = *s.task.AssignedToUserID
		}
		for j := range c.Packs {
			c.Packs[j].BestBefore += to - from
		}
		for j := range c.Parts {
			part := &c.Parts[j]
			sp := p.slotPlan(part.Slot)
			place, ok := batches.PrepPlace(org, rec, s.to, end, tdate(part.Slot.Date), p.at(part.Slot), part.BeforeSalt, kidStock, loc)
			if !ok {
				if !passed(now, part.Slot) {
					lost = append(lost, part.Slot)
				}
				continue
			}
			part.Place = weekplan.Place(place)
			if sp != nil && sp.Source.CookID == was {
				sp.Source.Place = part.Place
			}
		}
		for j := range p.Core.Slots {
			sp := &p.Core.Slots[j]
			if sp.Source.CookID != was {
				continue
			}
			sp.Source.CookID = c.ID
			for k, r := range sp.Reasons {
				if r.Params["cook_id"] != was {
					continue
				}
				params := maps.Clone(r.Params)
				params["cook_id"] = c.ID
				if _, ok := params["prep_date"]; ok {
					params["prep_date"] = to.String()
				}
				sp.Reasons[k].Params = params
			}
		}
	}
	return lost
}

// cancelPrep — готовки впрок дня date не будет: план без неё (withoutPrep). Не сошлось целиком — пересобираем только
// задетые слоты (heal); отмену человека план не отменяет.
func (p *Plan) cancelPrep(tx *gorm.DB, org uint, date time.Time, fed []weekplan.SlotKey) error {
	if !p.usesPrep(date) && len(fed) == 0 {
		if p.Row.PrepDays == "" {
			return nil
		}
		g, err := gather(tx, org, p.Row.Week, p.Row.Version+1, pinsOf(p), nil)
		if err == nil {
			p.prepDaysNow(g.in, date)
		}
		return err
	}
	err := p.withoutPrep(tx, org, date, slices.Clone(fed))
	if !errors.Is(err, ErrInvalid) {
		return err
	}
	log.Printf("plans: prep %s cancelled, plan %d of org %d: %v", date.Format(dateFormat), p.Row.ID, org, err)
	wd := wdate(date)
	for _, c := range p.Core.Cooks {
		if c.Slot == nil && c.Date == wd {
			for _, part := range c.Parts {
				fed = append(fed, part.Slot)
			}
		}
	}
	_, _, err = p.heal(tx, org, fed)
	return err
}

// usesPrep — в плане есть готовки впрок дня date.
func (p *Plan) usesPrep(date time.Time) bool {
	return slices.ContainsFunc(p.Core.Cooks, func(c weekplan.Cook) bool { return c.Slot == nil && c.Date == wdate(date) })
}

// stamp — всё, что меняют перенос и отмена.
func (p *Plan) stamp() string { return p.shape() + "|" + p.Row.PrepDays + "|" + tojson(p.Pending) }

// dropMissed — вопрос «день заготовки не состоялся» про эти дни распорядка снят: решил человек.
func (p *Plan) dropMissed(routine *uint, dates ...time.Time) {
	p.Pending = slices.DeleteFunc(p.Pending, func(x Pending) bool {
		return x.Kind == PendingPrepMissed && routine != nil && x.RoutineID == *routine &&
			slices.ContainsFunc(dates, func(d time.Time) bool { return x.Date == d.Format(dateFormat) })
	})
}

// prepDaysNow — дни готовки впрок, с которыми собран план (Row.PrepDays): dates — как стоят сейчас, остальные — как
// были (их перемену пометит CheckPrepDays). Старый план (пусто) не трогаем.
func (p *Plan) prepDaysNow(in weekplan.Input, dates ...time.Time) {
	if p.Row.PrepDays == "" {
		return
	}
	mine := func(e string) bool {
		return slices.ContainsFunc(dates, func(d time.Time) bool { return strings.HasPrefix(e, d.Format(dateFormat)+" ") })
	}
	var out []string
	for _, e := range strings.Split(p.Row.PrepDays, ";") {
		if e != "" && !mine(e) {
			out = append(out, e)
		}
	}
	for _, e := range strings.Split(prepSig(in), ";") {
		if e != "" && mine(e) {
			out = append(out, e)
		}
	}
	slices.Sort(out)
	p.Row.PrepDays = strings.Join(out, ";")
}
