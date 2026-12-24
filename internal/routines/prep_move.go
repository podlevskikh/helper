package routines

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/models"
)

// «Перенести или отменить» готовку впрок (контракт §4.3): строка задачи и решение на день. Готовки, части и план
// недели — у plans.MovePrep и plans.CancelPrep: они собирают транзакцию и берут замки (покупки → партии → неделя → дни).

// PrepTask — задача готовки впрок, её день и распорядок.
type PrepTask struct {
	Task    models.ScheduleTask
	Date    time.Time
	Routine *models.Routine // nil — разовая
	// Origin — день по правилу, за который пишется решение; у непереносившейся и разовой — Date.
	Origin time.Time
	// dec — решение за Origin (nil — нет).
	dec *models.RoutineDayDecision
}

// LoadPrepTask — задача готовки впрок дома; нет, чужая или другого вида — gorm.ErrRecordNotFound. lock — строка
// задачи и решение под замком до конца транзакции.
func LoadPrepTask(db *gorm.DB, org, id uint, lock bool) (*PrepTask, error) {
	p := &PrepTask{}
	q := db.Where("organization_id = ? AND task_type = ?", org, models.TaskPrep)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := q.First(&p.Task, id).Error; err != nil {
		return nil, err
	}
	var s models.DailySchedule
	if err := db.Where("organization_id = ?", org).First(&s, p.Task.ScheduleID).Error; err != nil {
		return nil, err
	}
	p.Date = day(s.Date.UTC())
	p.Origin = p.Date
	if p.Task.RoutineID == nil {
		return p, nil
	}
	var r models.Routine
	if err := db.Where("organization_id = ?", org).First(&r, *p.Task.RoutineID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) { // распорядок удалили, задача осталась: дальше живёт как разовая
			return p, nil
		}
		return nil, err
	}
	p.Routine = &r
	var dec models.RoutineDayDecision
	if err := db.Where("routine_id = ? AND action = ? AND target_date = ?", r.ID, models.DecisionMove, p.Date).
		Order("id").Limit(1).Find(&dec).Error; err != nil {
		return nil, err
	}
	if dec.ID == 0 {
		if err := db.Where("routine_id = ? AND date = ?", r.ID, p.Date).Limit(1).Find(&dec).Error; err != nil {
			return nil, err
		}
	}
	if dec.ID != 0 {
		p.dec, p.Origin = &dec, day(dec.Date.UTC())
	}
	return p, nil
}

// usual — время готовки впрок по распорядку в день Origin ("" — «в течение дня»).
func (p *PrepTask) usual() string {
	if p.Routine == nil {
		return ""
	}
	return slots(*p.Routine, p.Origin)[0].from
}

// AnyTime — готовку можно поставить «в течение дня»: разовая, такая уже стоит или такая в распорядке. Иначе пустого
// времени у неё не бывает.
func (p *PrepTask) AnyTime() bool {
	return p.Routine == nil || p.Task.Time == "" || p.usual() == ""
}

// Executor — кто будет делать готовку в другом дне: кому её отдали руками, иначе исполнитель распорядка (или
// помощница, с которой разовая ушла на её выходной). 0 — никто не назначен.
func (p *PrepTask) Executor(db *gorm.DB) uint {
	now := uint(0)
	if p.Task.AssignedToUserID != nil {
		now = *p.Task.AssignedToUserID
	}
	switch {
	case p.Routine == nil:
		if p.Task.RestFromUserID != nil {
			return *p.Task.RestFromUserID
		}
		return now
	case p.dec != nil && p.dec.UserID != nil:
		return *p.dec.UserID
	case now == 0 || now == Owner(db, *p.Routine) && !calendar.IsWorking(db, p.Task.OrganizationID, p.Routine.AssignedToUserID, p.Date):
		return p.Routine.AssignedToUserID // была у владелицы только из-за выходного
	}
	return now
}

// PrepBusy — в день date уже есть другая готовка впрок (кроме p). Пустая скрытая постоянная (CR-17, дома пачки) день не
// закрывает: MovePrepTask её уберёт.
func PrepBusy(db *gorm.DB, p *PrepTask, date time.Time) (bool, error) {
	org := p.Task.OrganizationID
	date = day(date)
	var tasks []models.ScheduleTask
	if err := db.Model(&models.ScheduleTask{}).Select("schedule_tasks.*").
		Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND ds.date = ? AND schedule_tasks.task_type = ? AND schedule_tasks.id <> ?",
			org, date, models.TaskPrep, p.Task.ID).Find(&tasks).Error; err != nil {
		return false, err
	}
	if models.PrepLinkOn(org) {
		tasks = models.DropEmptyPrep(db, tasks)
		return len(tasks) > 0, nil
	}
	return len(tasks) > 0 || PrepDue(db, org, date), nil
}

// MovePrepTask ставит готовку p в день date на время at: переезжает сама строка задачи (номер и готовки прежние), за
// день по правилу пишется решение. Проверки — у вызывающего; замки дней p.Date, p.Origin и date уже взяты.
func MovePrepTask(tx *gorm.DB, p *PrepTask, date time.Time, at string, by uint) error {
	org := p.Task.OrganizationID
	date = day(date)
	from, usual, other := p.Date, p.usual(), !date.Equal(p.Date)
	fields := map[string]any{"time": at, "end_time": ""}
	if other {
		if ok, err := replaceEmptyPrep(tx, org, date, routineID(p)); err != nil || !ok {
			return errors.Join(err, errIf(!ok, ErrPrepThere))
		}
		s, err := models.EnsureDailySchedule(tx, org, date, false)
		if err != nil {
			return err
		}
		fields["schedule_id"] = s.ID
		if who := p.Executor(tx); who != 0 {
			fields["assigned_to_user_id"] = who
		}
	}
	if p.Routine == nil && other {
		// Человек сам выбрал день: решение про выходной помощницы («перенесли», «кому») больше ни о чём.
		if err := DropTaskDecision(tx, org, p.Task.ID); err != nil {
			return err
		}
		fields["rest_from_user_id"], fields["rest_kept"] = nil, false
	}
	res := tx.Model(&models.ScheduleTask{}).Where("id = ? AND completed = ?", p.Task.ID, false).Updates(fields)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrAlreadyDone
	}
	if p.Routine == nil {
		return nil
	}

	r := p.Routine
	dec := models.RoutineDayDecision{RoutineID: r.ID, Date: p.Origin, DecidedBy: by}
	if p.dec != nil {
		dec.UserID, dec.PrevAnchor = p.dec.UserID, p.dec.PrevAnchor
		if err := tx.Delete(p.dec).Error; err != nil {
			return err
		}
	}
	anchor := r.AnchorDate
	target := date
	switch {
	case !date.Equal(p.Origin):
		dec.Action, dec.TargetDate, dec.TargetTime = models.DecisionMove, &target, at
		if r.RepeatKind == models.RepeatEveryN && other { // следующий раз считается от нового дня, как в решении на выходной
			if dec.PrevAnchor == nil {
				prev := r.AnchorDate
				dec.PrevAnchor = &prev
			}
			anchor = date
		}
		if other {
			if err := unskipPrep(tx, *r, date, by); err != nil {
				return err
			}
		}
	default:
		if dec.PrevAnchor != nil {
			if day(r.AnchorDate).Equal(from) {
				anchor = *dec.PrevAnchor
			}
			dec.PrevAnchor = nil
		}
		if at != usual {
			dec.TargetDate, dec.TargetTime = &target, at
		}
		switch {
		case dec.UserID != nil:
			dec.Action, dec.TargetDate = models.DecisionUser, nil
		case at != usual:
			dec.Action = models.DecisionTime
		}
	}
	if dec.Action != "" {
		if err := tx.Create(&dec).Error; err != nil {
			return err
		}
	}
	if err := setAnchor(tx, r, anchor, p.Task.ID, p.Origin, from, date); err != nil {
		return err
	}
	p.dec, p.Date, p.Task.Time = nil, date, at
	if dec.Action != "" {
		p.dec = &dec
	}
	return tx.First(&p.Task, p.Task.ID).Error
}

// ErrPrepThere — в этот день уже есть готовка впрок.
var ErrPrepThere = errors.New("prep_exists")

// CancelPrepTask убирает готовку p из дня. Разовую удаляет; у постоянной — «не делать» за день по правилу, а строка
// уходит в слепок решения (по нему находят повтор «Отменить», PrepCancelled). Готовки в ней уже отменены.
func CancelPrepTask(tx *gorm.DB, p *PrepTask, by uint) error {
	org := p.Task.OrganizationID
	if p.Routine == nil {
		return deletePrep(tx, org, &p.Task)
	}
	r := p.Routine
	// В слепке — день и время по правилу: «Вернуть» ставит задачу туда же.
	s, err := models.EnsureDailySchedule(tx, org, p.Origin, false)
	if err != nil {
		return err
	}
	if err := tx.Model(&models.ScheduleTask{}).Where("id = ?", p.Task.ID).
		Updates(map[string]any{"schedule_id": s.ID, "time": p.usual(), "end_time": ""}).Error; err != nil {
		return err
	}
	kept, err := stashIDs(tx, []uint{p.Task.ID})
	if err != nil {
		return err
	}
	anchor := r.AnchorDate
	if p.dec != nil {
		if p.dec.PrevAnchor != nil && day(r.AnchorDate).Equal(p.Date) {
			anchor = *p.dec.PrevAnchor
		}
		if err := tx.Delete(p.dec).Error; err != nil {
			return err
		}
	}
	dec := models.RoutineDayDecision{RoutineID: r.ID, Date: p.Origin, Action: models.DecisionSkip, DecidedBy: by, Kept: kept}
	if err := tx.Create(&dec).Error; err != nil {
		return err
	}
	// «Убрать из этого дня» — и за день, где готовка стояла (распорядок может ставить туда свою), и за день по правилу:
	// по этой строке видно, что отменил человек, и рабочий день помощницы отмену не снимает (keepPrepDecision).
	for _, d := range []time.Time{p.Origin, p.Date} {
		skip := models.RoutineSkip{RoutineID: r.ID, Date: d}
		if err := tx.Where(skip).FirstOrCreate(&skip).Error; err != nil {
			return err
		}
	}
	return setAnchor(tx, r, anchor, 0, p.Origin, p.Date)
}

// PrepCancelled — постоянную готовку впрок id уже отменили (повтор запроса): день по правилу, где она стояла.
func PrepCancelled(db *gorm.DB, org, id uint) (time.Time, bool, error) {
	var decs []models.RoutineDayDecision
	if err := db.Select("routine_day_decisions.*").Joins("JOIN routines r ON r.id = routine_day_decisions.routine_id").
		Where("r.organization_id = ? AND r.kind = ? AND routine_day_decisions.action = ? AND routine_day_decisions.kept LIKE ?",
			org, models.RoutinePrep, models.DecisionSkip, fmt.Sprintf("%%%d%%", id)).
		Order("routine_day_decisions.id DESC").Find(&decs).Error; err != nil {
		return time.Time{}, false, err
	}
	for _, d := range decs {
		if slices.Contains(StashedTaskIDs(d.Kept), id) {
			return day(d.Date.UTC()), true, nil
		}
	}
	return time.Time{}, false, nil
}

func routineID(p *PrepTask) uint {
	if p.Routine == nil {
		return 0
	}
	return p.Routine.ID
}

func errIf(v bool, err error) error {
	if v {
		return err
	}
	return nil
}

// unskipPrep — в день date переносят готовку распорядка r, а свою в этом дне убирали («Убрать из этого дня»): пропуск
// закрыл бы и перенесённую. Становится решением «не делать»: его перенос сюда не слушает, а уедет — своя не вернётся.
func unskipPrep(tx *gorm.DB, r models.Routine, date time.Time, by uint) error {
	res := tx.Where("routine_id = ? AND date = ?", r.ID, date).Delete(&models.RoutineSkip{})
	if res.Error != nil || res.RowsAffected == 0 || !DueByRule(r, date) {
		return res.Error
	}
	// target_date = сам день — отметка «убрал человек» вместо снятого пропуска (keepPrepDecision).
	skip := models.RoutineDayDecision{RoutineID: r.ID, Date: date, Action: models.DecisionSkip, TargetDate: &date, DecidedBy: by}
	return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "routine_id"}, {Name: "date"}},
		DoUpdates: clause.AssignmentColumns([]string{"target_date"}),
		Where:     clause.Where{Exprs: []clause.Expression{clause.Eq{Column: "routine_day_decisions.action", Value: models.DecisionSkip}}},
	}).Create(&skip).Error
}

// setAnchor — отсчёт «каждые N дней» от anchor; дни после самого раннего из dates собираются заново (кроме задачи keep
// и тех, что держат готовки).
func setAnchor(tx *gorm.DB, r *models.Routine, anchor time.Time, keep uint, dates ...time.Time) error {
	if r.RepeatKind != models.RepeatEveryN || day(anchor).Equal(day(r.AnchorDate)) {
		return nil
	}
	if err := tx.Model(&models.Routine{}).Where("id = ?", r.ID).Update("anchor_date", anchor).Error; err != nil {
		return err
	}
	r.AnchorDate = anchor
	return clearAfterBut(tx, r.ID, slices.MinFunc(dates, time.Time.Compare), keep)
}

// keepPrepDecision — решение про готовку впрок, которое выбрал сам человек («Перенести или отменить»): рабочий день
// исполнителя его не снимает (voidDecisions). Передачу другому снимает, а выбранное время оставляет.
func keepPrepDecision(db *gorm.DB, r models.Routine, dec models.RoutineDayDecision) (bool, error) {
	if r.Kind != models.RoutinePrep {
		return false, nil
	}
	switch dec.Action {
	case models.DecisionTime:
		return true, nil
	case models.DecisionUser:
		if dec.TargetTime == "" {
			return false, nil
		}
		return true, db.Model(&models.RoutineDayDecision{}).Where("id = ?", dec.ID).
			Updates(map[string]any{"action": models.DecisionTime, "user_id": nil, "target_date": day(dec.Date)}).Error
	case models.DecisionMove: // у переноса на выходной — слепок задачи; у своего строка переехала сама
		return dec.Kept == "" && (dec.TargetTime != "" || slots(r, day(dec.Date))[0].from == ""), nil
	case models.DecisionSkip:
		if dec.TargetDate != nil && day(*dec.TargetDate).Equal(day(dec.Date)) {
			return true, nil // пропуск сняли ради перенесённой сюда (unskipPrep)
		}
		var n int64
		err := db.Model(&models.RoutineSkip{}).Where("routine_id = ? AND date = ?", r.ID, day(dec.Date)).Count(&n).Error
		return n > 0, err
	}
	return false, nil
}

// dayTime — время, выбранное для регулярной r на день date: у перенесённой сюда — время переноса ("" — по распорядку).
func dayTime(db *gorm.DB, r models.Routine, date time.Time) string {
	if at, here := movedHere(db, r.OrganizationID, date)[r.ID]; here {
		return at
	}
	var dec models.RoutineDayDecision
	if db.Where("routine_id = ? AND date = ?", r.ID, date).Limit(1).Find(&dec); dec.ID == 0 {
		return ""
	}
	return chosenTime(&dec)
}

// PrepOn — стоит ли готовка впрок распорядка r в день date (по правилу, перенесли сюда, не убрали и не перенесли
// отсюда), в какое время ("" — «в течение дня») и на ком.
func PrepOn(db *gorm.DB, r models.Routine, date time.Time) (at string, who uint, ok bool) {
	date = day(date)
	if !DueOn(db, r, date) {
		return "", 0, false
	}
	var n int64
	if db.Model(&models.RoutineSkip{}).Where("routine_id = ? AND date = ?", r.ID, date).Count(&n); n > 0 {
		return "", 0, false
	}
	if who, ok = assignee(db, r, date); !ok {
		return "", 0, false
	}
	return slotsAt(r, date, dayTime(db, r, date))[0].from, who, true
}

// FixPrepTime — несделанной готовке впрок распорядка r в день date — её время на этот день.
func FixPrepTime(tx *gorm.DB, r models.Routine, date time.Time) error {
	ids := dayTaskIDs(tx, r.ID, date)
	if len(ids) == 0 {
		return nil
	}
	return tx.Model(&models.ScheduleTask{}).Where("id IN ?", ids).
		Updates(map[string]any{"time": slotsAt(r, date, dayTime(tx, r, day(date)))[0].from, "end_time": ""}).Error
}
