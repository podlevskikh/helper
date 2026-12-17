package routines

// Разовые задачи отдыхающего помощника (решение владелицы 01.12.2026: «на том, кто поставил»).
// План — docs/work/routines/PRD.md §4.4 фронта; холст — страница «Разовые задачи».

import (
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
)

// Ошибки решения по разовой — коды ответа API.
var (
	ErrNotFound      = errors.New("not_found")
	ErrNotInPlan     = errors.New("not_in_plan")
	ErrAssigneeWorks = errors.New("assignee_works")
	ErrAlreadyDone   = errors.New("already_done")
	ErrNoWorkday     = errors.New("no_workday")
	ErrCannotMove    = errors.New("cannot_move_meal") // «Достать из морозилки»: как и еду, на другой день не переносим
	ErrBadUser       = errors.New("bad_user")
	ErrBadAction     = errors.New("bad_action")
	ErrNoOwner       = errors.New("no_owner")
)

// TaskChange — сверка сменила исполнителя разовой (для пушей и «На вас N разовых задач»).
type TaskChange struct {
	Task  models.ScheduleTask
	Date  time.Time
	Was   uint // на ком была; 0 — её не было в дне («не делаем»)
	Now   uint
	Owner uint // кто поставил (или основной админ)
	Back  bool // вернулась помощнику: он снова работает
}

// people — состав дома и выходные, прочитанные один раз на проход.
type people struct {
	db    *gorm.DB
	orgID uint
	ms    map[uint]models.Membership
	rest  map[string]bool
	main  uint
}

func loadPeople(db *gorm.DB, orgID uint) (*people, error) {
	p := &people{db: db, orgID: orgID, ms: map[uint]models.Membership{}, rest: map[string]bool{}}
	var ms []models.Membership
	if err := db.Where("organization_id = ? AND status = ?", orgID, models.MembershipActive).Order("id").Find(&ms).Error; err != nil {
		return nil, err
	}
	for _, m := range ms {
		p.ms[m.UserID] = m
		if m.Role == models.RoleOwner && p.main == 0 {
			p.main = m.UserID
		}
	}
	return p, nil
}

// rests — активный помощник дома, который в этот день отдыхает. У остальных выходных нет.
func (p *people) rests(uid uint, date time.Time) bool {
	m, ok := p.ms[uid]
	if !ok || m.Role != models.RoleHelper {
		return false
	}
	k := date.Format("2006-01-02") + "|" + uintKey(uid)
	r, ok := p.rest[k]
	if !ok {
		r = !calendar.IsWorking(p.db, p.orgID, uid, date)
		p.rest[k] = r
	}
	return r
}

// owner — к кому переходит разовая: автор, если он в команде и не помощник, иначе основной админ (0 — никого).
func (p *people) owner(createdBy *uint) uint {
	if createdBy != nil {
		if m, ok := p.ms[*createdBy]; ok && m.Role != models.RoleHelper {
			return *createdBy
		}
	}
	return p.main
}

// canTake — человеку можно отдать задачу в этот день: он в доме и не отдыхает.
func (p *people) canTake(uid uint, date time.Time) bool {
	_, ok := p.ms[uid]
	return ok && !p.rests(uid, date)
}

// HelperRests — у помощника uid в этот день выходной (для «поставили намеренно»).
func HelperRests(db *gorm.DB, orgID, uid uint, date time.Time) bool {
	p, err := loadPeople(db, orgID)
	return err == nil && p.rests(uid, day(date))
}

func uintKey(n uint) string { b, _ := json.Marshal(n); return string(b) }

// oneOff — личная или перешедшая разовая (и старая повторяющаяся): регулярные «Ритма дома» — не здесь.
const oneOff = "schedule_tasks.task_type = 'custom' AND schedule_tasks.routine_id IS NULL"

// oneOffLink — в доме пачки разовая готовка впрок (prep без распорядка, NEW-07) переходит так же. В других домах
// старые строки prep без распорядка (миграции) не трогаем, как раньше.
const oneOffLink = "schedule_tasks.task_type IN ('custom', 'prep') AND schedule_tasks.routine_id IS NULL"

func oneOffOf(orgID uint) string {
	if features.PrepLink(orgID) {
		return oneOffLink
	}
	return oneOff
}

type oneOffRow struct {
	models.ScheduleTask
	Date time.Time
}

func oneOffRows(db *gorm.DB, orgID uint, from, to time.Time, cond string, args ...any) ([]oneOffRow, error) {
	var rows []oneOffRow
	err := db.Table("schedule_tasks").Select("schedule_tasks.*, ds.date AS date").
		Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND ds.organization_id = ? AND ds.date >= ? AND ds.date <= ? AND "+oneOffOf(orgID), orgID, orgID, from, to).
		Where(cond, args...).Order("ds.date, schedule_tasks.id").Scan(&rows).Error
	return rows, err
}

// SyncTasks приводит разовые дома в днях [from, to] к нынешним выходным:
//   - исполнитель отдыхает (и поставили не намеренно) → тому, кто поставил;
//   - снова работает → назад ему; «не делаем» и перенесённая несделанная — в свой день;
//   - тот, кому передали, сам отдыхает → тому, кто поставил.
//
// Прошедшие дни и сделанное не трогаем. Возвращает все смены исполнителя.
func SyncTasks(db *gorm.DB, orgID uint, from, to time.Time) []TaskChange {
	from, to = day(from), day(to)
	if today := clock.OrgToday(db, orgID); from.Before(today) {
		from = today
	}
	if to.Before(from) {
		return nil
	}
	p, err := loadPeople(db, orgID)
	if err != nil {
		log.Printf("oneoff: org %d: %v", orgID, err)
		return nil
	}
	dates := map[time.Time]bool{}
	rows, err := oneOffRows(db, orgID, from, to, "schedule_tasks.completed = false AND schedule_tasks.assigned_to_user_id IS NOT NULL")
	if err != nil {
		log.Printf("oneoff: org %d: %v", orgID, err)
		return nil
	}
	for i := range rows {
		if p.needsChange(&rows[i].ScheduleTask, day(rows[i].Date)) {
			dates[day(rows[i].Date)] = true
		}
	}
	var decs []models.TaskDayDecision
	db.Where("organization_id = ? AND from_date >= ? AND from_date <= ?", orgID, from, to).Find(&decs)
	for _, d := range decs {
		if !p.rests(d.FromUserID, day(d.FromDate)) {
			dates[day(d.FromDate)] = true
		}
	}
	var moved []TaskChange
	for d := range dates {
		var now []TaskChange
		err := db.Transaction(func(tx *gorm.DB) error {
			now = nil
			return syncDay(tx, orgID, d, &now)
		})
		if err != nil {
			log.Printf("oneoff: org %d, %s: %v", orgID, d.Format("2006-01-02"), err)
			continue
		}
		moved = append(moved, now...)
		for _, ch := range now {
			prepMoved(db, orgID, ch.Task, d)
		}
	}
	return moved
}

// needsChange — задача в этот день не там, где должна быть.
func (p *people) needsChange(t *models.ScheduleTask, date time.Time) bool {
	to, from := p.place(t, date)
	return to != *t.AssignedToUserID || !sameID(from, t.RestFromUserID)
}

// place — на ком задача должна быть и от кого она перешла (nil — ни от кого).
func (p *people) place(t *models.ScheduleTask, date time.Time) (uint, *uint) {
	who := *t.AssignedToUserID
	if t.RestFromUserID != nil {
		src := *t.RestFromUserID
		if _, ok := p.ms[src]; !ok {
			return who, nil // помощник ушёл из команды: задача остаётся у нового исполнителя
		}
		if !p.rests(src, date) {
			return src, nil // снова работает
		}
		if o := p.owner(t.CreatedBy); o != 0 && !p.canTake(who, date) {
			return o, t.RestFromUserID // тот, кому отдали, сам отдыхает или ушёл
		}
		return who, t.RestFromUserID
	}
	if !t.RestKept && p.rests(who, date) {
		if o := p.owner(t.CreatedBy); o != 0 && o != who {
			return o, &who
		}
	}
	return who, nil
}

func sameID(a, b *uint) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func syncDay(tx *gorm.DB, orgID uint, date time.Time, moved *[]TaskChange) error {
	if err := LockDay(tx, orgID, date); err != nil {
		return err
	}
	p, err := loadPeople(tx, orgID)
	if err != nil {
		return err
	}
	// Решения: помощник снова работает — «не делаем» и несделанный перенос больше не нужны.
	var decs []models.TaskDayDecision
	if err := tx.Where("organization_id = ? AND from_date = ?", orgID, date).Order("id").Find(&decs).Error; err != nil {
		return err
	}
	for i := range decs {
		d := &decs[i]
		if p.rests(d.FromUserID, date) {
			continue
		}
		// Каждое решение — в своей точке возврата: одно испорченное не останавливает сверку дня для всех.
		var back *TaskChange
		err := tx.Transaction(func(sp *gorm.DB) error {
			back = nil
			t, err := bringBack(sp, d, date)
			if err != nil || t == nil {
				return err
			}
			if _, ok := p.ms[d.FromUserID]; !ok {
				return nil
			}
			if err := setPlace(sp, t.ID, d.FromUserID, nil, false); err != nil {
				return err
			}
			if d.Action == models.DecisionSkip { // перенесённая и так на нём
				t.AssignedToUserID = &d.FromUserID
				back = &TaskChange{Task: *t, Date: date, Now: d.FromUserID, Owner: p.owner(t.CreatedBy), Back: true}
			}
			return nil
		})
		if errors.Is(err, ErrAlreadyDone) {
			continue // перенесли и сделали
		}
		if err != nil {
			log.Printf("oneoff: decision %d, org %d, %s: %v", d.ID, orgID, date.Format("2006-01-02"), err)
			continue
		}
		if back != nil {
			*moved = append(*moved, *back)
		}
	}
	rows, err := oneOffRows(tx, orgID, date, date, "schedule_tasks.completed = false AND schedule_tasks.assigned_to_user_id IS NOT NULL")
	if err != nil {
		return err
	}
	for i := range rows {
		t := &rows[i].ScheduleTask
		to, from := p.place(t, date)
		was := *t.AssignedToUserID
		if to == was && sameID(from, t.RestFromUserID) {
			continue
		}
		if err := setPlace(tx, t.ID, to, from, false); err != nil {
			return err
		}
		if to != was {
			t.AssignedToUserID, t.RestFromUserID = &to, from
			*moved = append(*moved, TaskChange{Task: *t, Date: date, Was: was, Now: to, Owner: p.owner(t.CreatedBy), Back: from == nil})
		}
	}
	return nil
}

// setPlace — на ком задача и от кого перешла. Сделанную не трогает: её могли отметить в это же время.
func setPlace(tx *gorm.DB, taskID, to uint, from *uint, kept bool) error {
	return tx.Model(&models.ScheduleTask{}).Where("id = ? AND completed = false", taskID).
		Updates(map[string]any{"assigned_to_user_id": to, "rest_from_user_id": from, "rest_kept": kept}).Error
}

// bringBack снимает решение «не делаем» или перенос и возвращает задачу в её день (nil — задачи больше нет или решение уже сняли).
// Перенесённая лежит в другом дне, и её могли поправить в это же время: сначала блокируем её строку, потом проверяем решение.
func bringBack(tx *gorm.DB, d *models.TaskDayDecision, date time.Time) (*models.ScheduleTask, error) {
	var t models.ScheduleTask
	if d.Action == models.DecisionMove {
		if _, err := found(tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND organization_id = ?", d.TaskID, d.OrganizationID), &t); err != nil {
			return nil, err
		}
		var still models.TaskDayDecision
		if ok, err := found(tx.Where("id = ?", d.ID), &still); err != nil || !ok {
			return nil, err
		}
		t = models.ScheduleTask{}
	}
	if d.Action == models.DecisionSkip {
		if err := unstashOwn(tx, d, date); err != nil {
			return nil, err
		}
	}
	if err := tx.Where("id = ? AND organization_id = ?", d.TaskID, d.OrganizationID).First(&t).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		return nil, tx.Delete(&models.TaskDayDecision{}, d.ID).Error // удалили — и решать нечего
	}
	if t.Completed {
		return nil, ErrAlreadyDone
	}
	if d.Action == models.DecisionMove {
		s, err := models.EnsureDailySchedule(tx, d.OrganizationID, date, false)
		if err != nil {
			return nil, err
		}
		res := tx.Model(&models.ScheduleTask{}).Where("id = ? AND completed = false", t.ID).Update("schedule_id", s.ID)
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected == 0 {
			return nil, ErrAlreadyDone
		}
		t.ScheduleID = s.ID
	}
	return &t, tx.Delete(&models.TaskDayDecision{}, d.ID).Error
}

// unstashOwn разворачивает слепок, только если в нём ровно эта задача этого дома. День берём заново (пустой могли удалить),
// исчезнувшие рецепт, зону, категорию и правило — без них. Задача уже в расписании — не разворачиваем: решение устарело.
func unstashOwn(tx *gorm.DB, d *models.TaskDayDecision, date time.Time) error {
	if _, err := keptTask(d); err != nil {
		return err
	}
	var n int64
	if err := tx.Model(&models.ScheduleTask{}).Where("id = ?", d.TaskID).Count(&n).Error; err != nil || n > 0 {
		return err
	}
	var kept map[string][]map[string]any
	dec := json.NewDecoder(strings.NewReader(d.Kept))
	dec.UseNumber()
	if err := dec.Decode(&kept); err != nil {
		return err
	}
	s, err := models.EnsureDailySchedule(tx, d.OrganizationID, date, false)
	if err != nil {
		return err
	}
	row := kept["schedule_tasks"][0]
	row["schedule_id"] = s.ID
	gone := func(table string, id any) (bool, error) {
		var n int64
		err := tx.Table(table).Where("id = ? AND organization_id = ?", id, d.OrganizationID).Count(&n).Error
		return n == 0, err
	}
	for field, table := range map[string]string{"recipe_id": "recipes", "zone_id": "cleaning_zones", "task_category_id": "task_categories", "recurring_task_id": "recurring_tasks"} {
		if row[field] == nil {
			continue
		}
		if no, err := gone(table, row[field]); err != nil {
			return err
		} else if no {
			row[field] = nil
		}
	}
	recipes := kept["meal_recipes"][:0]
	for _, r := range kept["meal_recipes"] {
		if no, err := gone("recipes", r["recipe_id"]); err != nil {
			return err
		} else if !no {
			recipes = append(recipes, r)
		}
	}
	kept["meal_recipes"] = recipes
	raw, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	return Unstash(tx, string(raw))
}

// keptTask — задача из слепка «не делаем».
func keptTask(d *models.TaskDayDecision) (*models.ScheduleTask, error) {
	var kept map[string]json.RawMessage
	if err := json.Unmarshal([]byte(d.Kept), &kept); err != nil {
		return nil, err
	}
	var raw []struct {
		ID               uint    `json:"id"`
		OrganizationID   uint    `json:"organization_id"`
		ScheduleID       uint    `json:"schedule_id"`
		Title            string  `json:"title"`
		Description      string  `json:"description"`
		Time             string  `json:"time"`
		EndTime          string  `json:"end_time"`
		Priority         string  `json:"priority"`
		TaskCategoryID   *uint   `json:"task_category_id"`
		AssignedToUserID *uint   `json:"assigned_to_user_id"`
		CreatedBy        *uint   `json:"created_by"`
		RestKept         *bool   `json:"rest_kept"`
		ThawBatchID      *uint   `json:"thaw_batch_id"`
		Lang             *string `json:"lang"`
		TaskType         string  `json:"task_type"`
	}
	if err := json.Unmarshal(kept["schedule_tasks"], &raw); err != nil {
		return nil, err
	}
	if len(raw) != 1 || raw[0].ID != d.TaskID || raw[0].OrganizationID != d.OrganizationID {
		return nil, ErrNotFound
	}
	r := raw[0]
	typ := "custom"
	if r.TaskType == models.TaskPrep { // разовая готовка впрок (NEW-07) возвращается собой
		typ = models.TaskPrep
	}
	return &models.ScheduleTask{ID: r.ID, OrganizationID: r.OrganizationID, ScheduleID: r.ScheduleID, TaskType: typ, Title: r.Title,
		Description: r.Description, Time: r.Time, EndTime: r.EndTime, Priority: r.Priority, TaskCategoryID: r.TaskCategoryID,
		AssignedToUserID: r.AssignedToUserID, CreatedBy: r.CreatedBy, RestKept: r.RestKept != nil && *r.RestKept, ThawBatchID: r.ThawBatchID,
		Lang: r.Lang}, nil
}

// PlanTask — разовая в плане выходного.
type PlanTask struct {
	Task       models.ScheduleTask
	From       uint // чей это выходной
	Owner      uint
	Action     string // me | user | move | skip
	UserID     *uint
	TargetDate *time.Time
	Kept       bool // поставили намеренно: на самом помощнике, в счёт не входит
}

// CanMove — можно ли перенести на другой день: «Достать из морозилки» после самой еды не нужна.
func (p PlanTask) CanMove() bool { return p.Task.ThawBatchID == nil }

// PlanTasks — разовые отдыхающих в этот день (сделанные не входят).
func PlanTasks(db *gorm.DB, orgID uint, date time.Time) ([]PlanTask, error) {
	date = day(date)
	p, err := loadPeople(db, orgID)
	if err != nil {
		return nil, err
	}
	rows, err := oneOffRows(db, orgID, date, date, "schedule_tasks.completed = false AND schedule_tasks.assigned_to_user_id IS NOT NULL")
	if err != nil {
		return nil, err
	}
	var out []PlanTask
	for i := range rows {
		t := rows[i].ScheduleTask
		who := *t.AssignedToUserID
		it := PlanTask{Task: t, Owner: p.owner(t.CreatedBy)}
		switch {
		case t.RestFromUserID != nil && p.rests(*t.RestFromUserID, date):
			it.From = *t.RestFromUserID
			it.Action = models.DecisionMe
			if who != it.Owner {
				it.Action, it.UserID = models.DecisionUser, &who
			}
		case t.RestFromUserID == nil && t.RestKept && p.rests(who, date):
			it.From, it.Kept, it.Action, it.UserID = who, true, models.DecisionUser, &who
		default:
			continue
		}
		out = append(out, it)
	}
	var decs []models.TaskDayDecision
	if err := db.Where("organization_id = ? AND from_date = ?", orgID, date).Order("id").Find(&decs).Error; err != nil {
		return nil, err
	}
	for i := range decs {
		d := &decs[i]
		if !p.rests(d.FromUserID, date) {
			continue
		}
		it := PlanTask{From: d.FromUserID, Action: d.Action, TargetDate: d.TargetDate}
		if d.Action == models.DecisionSkip {
			t, err := keptTask(d)
			if err != nil {
				continue
			}
			it.Task = *t
		} else {
			if db.Where("id = ? AND organization_id = ?", d.TaskID, orgID).First(&it.Task).Error != nil || it.Task.Completed {
				continue
			}
		}
		it.Owner = p.owner(it.Task.CreatedBy)
		out = append(out, it)
	}
	return out, nil
}

// NextWorkday — ближайший рабочий день человека после date (в пределах двух недель).
func NextWorkday(db *gorm.DB, orgID, userID uint, date time.Time) (time.Time, bool) {
	for i := 1; i <= 14; i++ {
		d := day(date).AddDate(0, 0, i)
		if calendar.IsWorking(db, orgID, userID, d) {
			return d, true
		}
	}
	return time.Time{}, false
}

// TaskDecision — итог решения по разовой: для ответа и пушей.
type TaskDecision struct {
	Task       models.ScheduleTask // строка после решения; при «не делаем» — какой была
	From       uint
	Was        uint // на ком была до решения
	Now        uint // на ком теперь; 0 — не делаем
	Action     string
	UserID     *uint
	TargetDate *time.Time
}

// DecideTask — кто сделает разовую отдыхающего в этот день. Всё — в пределах дома orgID и под блокировкой дня.
func DecideTask(db *gorm.DB, orgID, taskID uint, date time.Time, action string, userID *uint, actor uint) (TaskDecision, error) {
	date = day(date)
	var out TaskDecision
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := LockDay(tx, orgID, date); err != nil {
			return err
		}
		p, err := loadPeople(tx, orgID)
		if err != nil {
			return err
		}
		var dec models.TaskDayDecision
		hasDec, err := found(tx.Where("task_id = ? AND organization_id = ?", taskID, orgID), &dec)
		if err != nil {
			return err
		}
		decHere := hasDec && day(dec.FromDate).Equal(date)
		var t models.ScheduleTask
		hasTask, err := found(tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND organization_id = ?", taskID, orgID), &t)
		if err != nil {
			return err
		}
		if !hasTask && !decHere {
			return ErrNotFound
		}
		oneOffPrep := t.TaskType == models.TaskPrep && features.PrepLink(orgID)
		if hasTask && (t.TaskType != "custom" && !oneOffPrep || t.RoutineID != nil) {
			return ErrNotInPlan
		}
		if hasTask && t.Completed {
			return ErrAlreadyDone
		}
		kept := false
		switch {
		case decHere:
			out.From = dec.FromUserID
		case hasTask && t.AssignedToUserID != nil:
			var s models.DailySchedule
			if tx.First(&s, t.ScheduleID).Error != nil || !day(s.Date).Equal(date) {
				return ErrNotInPlan
			}
			if t.RestFromUserID != nil {
				out.From = *t.RestFromUserID
			} else if p.rests(*t.AssignedToUserID, date) {
				out.From = *t.AssignedToUserID
			} else {
				return ErrNotInPlan
			}
		default:
			return ErrNotInPlan
		}
		if !p.rests(out.From, date) {
			return ErrAssigneeWorks
		}
		kept = hasTask && !decHere && t.RestKept
		thaw := hasTask && t.ThawBatchID != nil
		if decHere && dec.Action == models.DecisionSkip {
			if k, err := keptTask(&dec); err == nil {
				kept, thaw = k.RestKept, k.ThawBatchID != nil
			}
		}
		if hasTask && t.AssignedToUserID != nil && !(decHere && dec.Action == models.DecisionSkip) {
			out.Was = *t.AssignedToUserID
		}

		// Куда: проверяем до того, как что-то менять.
		owner := p.owner(createdByOf(&t, &dec, hasTask))
		out.Action = action
		var to uint
		restFrom := &out.From
		switch action {
		case models.DecisionMe:
			to = owner
		case models.DecisionUser:
			if userID == nil {
				return ErrBadUser
			}
			to, out.UserID = *userID, userID
			switch {
			case to == owner:
				out.Action, out.UserID = models.DecisionMe, nil
			case to == out.From && kept: // «всё-таки он»: так и поставили
				restFrom = nil
			case !p.canTake(to, date):
				return ErrBadUser
			}
		case models.DecisionMove:
			if thaw {
				return ErrCannotMove
			}
			d, ok := NextWorkday(tx, orgID, out.From, date)
			if !ok {
				return ErrNoWorkday
			}
			if hasTask && t.TaskType == models.TaskPrep && (models.HasPrepOn(tx, orgID, d) || PrepDue(tx, orgID, d)) {
				return ErrCannotMove // в тот день уже есть готовка впрок: двух в один день не ставим
			}
			to, restFrom, out.TargetDate = out.From, nil, &d
		case models.DecisionSkip:
		default:
			return ErrBadAction
		}
		if action != models.DecisionSkip && to == 0 {
			return ErrNoOwner
		}

		// Прежнее решение снимаем: задача снова в своём дне.
		if decHere {
			back, err := bringBack(tx, &dec, date)
			if err != nil {
				return err
			}
			if back == nil {
				return ErrNotFound
			}
			t = *back
		} else if hasDec { // решение другого дня (перенесли сюда, а здесь тоже выходной) — его место занимает новое
			if err := DropTaskDecision(tx, orgID, taskID); err != nil {
				return err
			}
		}
		next := models.TaskDayDecision{OrganizationID: orgID, TaskID: t.ID, RecurringTaskID: t.RecurringTaskID, FromUserID: out.From,
			FromDate: date, Action: action, TargetDate: out.TargetDate, DecidedBy: actor}
		switch action {
		case models.DecisionSkip:
			// В слепке задача лежит «от отдыхающего»: вернётся тому, кого выберут, или самому помощнику.
			if err := setPlace(tx, t.ID, out.From, nil, kept); err != nil {
				return err
			}
			if next.Kept, err = stashIDs(tx, []uint{t.ID}); err != nil {
				return err
			}
			out.Task = t
			return tx.Create(&next).Error
		case models.DecisionMove:
			s, err := models.EnsureDailySchedule(tx, orgID, *out.TargetDate, false)
			if err != nil {
				return err
			}
			if err := tx.Model(&models.ScheduleTask{}).Where("id = ?", t.ID).Update("schedule_id", s.ID).Error; err != nil {
				return err
			}
			if err := setPlace(tx, t.ID, to, nil, false); err != nil {
				return err
			}
			if err := tx.Create(&next).Error; err != nil {
				return err
			}
		default:
			if err := setPlace(tx, t.ID, to, restFrom, kept); err != nil {
				return err
			}
		}
		out.Now = to
		return tx.First(&out.Task, t.ID).Error
	})
	if err == nil {
		dates := []time.Time{date}
		if out.TargetDate != nil {
			dates = append(dates, *out.TargetDate)
		}
		prepMoved(db, orgID, out.Task, dates...)
	}
	return out, err
}

// found — строка есть; ошибка базы — не «нет».
func found(q *gorm.DB, dst any) (bool, error) {
	err := q.First(dst).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return err == nil, err
}

func createdByOf(t *models.ScheduleTask, dec *models.TaskDayDecision, hasTask bool) *uint {
	if hasTask {
		return t.CreatedBy
	}
	if k, err := keptTask(dec); err == nil {
		return k.CreatedBy
	}
	return nil
}

// OneOffExists — задача этого дома есть (или лежит в решении «не делаем»).
func OneOffExists(db *gorm.DB, orgID, taskID uint) bool {
	var n int64
	db.Model(&models.ScheduleTask{}).Where("id = ? AND organization_id = ?", taskID, orgID).Count(&n)
	if n == 0 {
		db.Model(&models.TaskDayDecision{}).Where("task_id = ? AND organization_id = ?", taskID, orgID).Count(&n)
	}
	return n > 0
}

// LockOneOff — задача этого дома под блокировкой её дня: правка и удаление не расходятся с решением и сверкой.
func LockOneOff(tx *gorm.DB, orgID, taskID uint) (*models.ScheduleTask, error) {
	var t models.ScheduleTask
	if err := tx.Where("id = ? AND organization_id = ?", taskID, orgID).First(&t).Error; err != nil {
		return nil, err
	}
	var s models.DailySchedule
	if err := tx.First(&s, t.ScheduleID).Error; err != nil {
		return nil, err
	}
	if err := LockDay(tx, orgID, s.Date); err != nil {
		return nil, err
	}
	var cur models.ScheduleTask
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND organization_id = ?", taskID, orgID).First(&cur).Error
	return &cur, err
}

// MovedFrom — с какого дня разовую перенесли (nil — не переносили).
func MovedFrom(db *gorm.DB, orgID, taskID uint) *time.Time {
	var d models.TaskDayDecision
	if db.Where("organization_id = ? AND task_id = ? AND action = ?", orgID, taskID, models.DecisionMove).First(&d).Error != nil {
		return nil
	}
	return &d.FromDate
}

// DropTaskDecision — задачу удалили или сами назначили человека: решение по выходному больше не действует.
// Старую повторяющуюся, перенесённую из своего дня, в нём больше не ставим: иначе появилась бы вторая.
func DropTaskDecision(db *gorm.DB, orgID, taskID uint) error {
	var d models.TaskDayDecision
	ok, err := found(db.Where("organization_id = ? AND task_id = ?", orgID, taskID), &d)
	if err != nil {
		return err
	}
	if ok && d.Action == models.DecisionMove && d.RecurringTaskID != nil {
		skip := models.RecurringTaskSkip{RecurringTaskID: *d.RecurringTaskID, Date: day(d.FromDate)}
		if err := db.Where(skip).FirstOrCreate(&skip).Error; err != nil {
			return err
		}
	}
	return db.Where("organization_id = ? AND task_id = ?", orgID, taskID).Delete(&models.TaskDayDecision{}).Error
}

// DecidedRecurring — старая повторяющаяся в этот день уже решена («не делаем», перенесли): второй раз не ставим.
func DecidedRecurring(db *gorm.DB, orgID, recurringID uint, date time.Time) bool {
	var n int64
	db.Model(&models.TaskDayDecision{}).Where("organization_id = ? AND recurring_task_id = ? AND from_date = ?", orgID, recurringID, day(date)).Count(&n)
	return n > 0
}

// RestPlace — кому ставить старую повторяющуюся, если её исполнитель отдыхает (0 — некому).
func RestPlace(db *gorm.DB, orgID uint) uint {
	p, err := loadPeople(db, orgID)
	if err != nil {
		return 0
	}
	return p.owner(nil)
}

// ReleaseOneOffs — человек покинул команду: перешедшее к нему — основному админу, а не «любому»; его выходных больше нет.
// Зовут, когда его членство уже выключено. days — дни, чьи задачи ещё можно менять.
func ReleaseOneOffs(tx *gorm.DB, orgID, userID uint, days *gorm.DB) error {
	p, err := loadPeople(tx, orgID)
	if err != nil {
		return err
	}
	if p.main != 0 && p.main != userID {
		if err := tx.Model(&models.ScheduleTask{}).
			Where("organization_id = ? AND assigned_to_user_id = ? AND completed = false AND rest_from_user_id IS NOT NULL AND schedule_id IN (?)", orgID, userID, days).
			Update("assigned_to_user_id", p.main).Error; err != nil {
			return err
		}
	}
	if err := tx.Model(&models.ScheduleTask{}).Where("organization_id = ? AND rest_from_user_id = ?", orgID, userID).
		Update("rest_from_user_id", nil).Error; err != nil {
		return err
	}
	return tx.Where("organization_id = ? AND from_user_id = ?", orgID, userID).Delete(&models.TaskDayDecision{}).Error
}
