package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/oauth"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/routines"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"
)

// Задачи дня: посмотреть, поставить, изменить, переназначить, убрать, решить, кто сделает в выходной.
// «Сделано» отмечает тот, кто сделал, — такого инструмента нет. Уход за ребёнком (childcare) не отдаём.

var (
	taskRights   = []string{oauth.RightTasks}
	peopleRights = []string{oauth.RightTasks, oauth.RightTeam}
)

const instructionsTasks = `Tasks: people are referred to by id (list_people). One-off tasks are created, edited and deleted here; tasks that repeat come from routines: for one day use decide_day_off or skip_routine_day, for all days update_routine.
If someone is off that day, the first call returns needs_confirmation: tell the user why, offer other people or days, and confirm only if the user insists. Only people mark tasks as done.`

const (
	maxTitle   = 120
	maxComment = 2000
	maxCreate  = 10
	askCreate  = 3
	kindOneOff = "one_off"
)

var hhmmRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

type taskView struct {
	ID        uint     `json:"id"`
	Kind      string   `json:"kind"` // one_off | routine | repeating | thaw | meal | cleaning
	Date      string   `json:"date"`
	Title     string   `json:"title"`
	Comment   string   `json:"comment,omitempty"`
	Time      string   `json:"time,omitempty"`
	EndTime   string   `json:"end_time,omitempty"`
	Person    *person  `json:"person"` // null — любой помощник
	Usually   *person  `json:"usually,omitempty"`
	Important bool     `json:"important"`
	Done      bool     `json:"done"`
	RoutineID *uint    `json:"routine_id,omitempty"`
	Includes  []string `json:"includes,omitempty"`
	// Только с правом на меню: блюда еды (с источником, как в get_menu) и готовки дня заготовки.
	Dishes      []dishView `json:"dishes,omitempty"`
	ReadyBy     string     `json:"ready_by,omitempty"`
	WaitingPlan bool       `json:"waiting_plan,omitempty"`
	Prep        *prepView  `json:"prep,omitempty"`
	// Готовки еды (дома пачки): cook_id и итог «Вышло N» (куда ушли части и лишние).
	Cooks   []models.CookView `json:"cooks,omitempty"`
	Version string            `json:"version"`
}

// prepView — день заготовки (задача 07): сколько длится, сколько активных минут готовок, не перебор ли, и что готовят
// (названия — только с правом на меню).
type prepView struct {
	DurationMin int           `json:"duration_min"`
	ActiveMin   int           `json:"active_min"`
	Over        bool          `json:"over_time,omitempty"`
	Cookings    int           `json:"cookings"`
	Cooks       []prepCookOut `json:"cooks,omitempty"`
}

type prepCookOut struct {
	CookID   uint          `json:"cook_id"` // для update_cook и update_prep
	Recipe   string        `json:"recipe"`
	Servings models.Halves `json:"servings"`
	Packs    int           `json:"packs_to_stock"`
	Meals    int           `json:"parts_to_meals"`
	State    string        `json:"state"`
	// Дома пачки: «Вышло N», куда лишние, можно ли «Вернуть» ответ, «Не сделано».
	Yield   *models.Halves `json:"yield,omitempty"`
	ExtraTo string         `json:"extra_to,omitempty"`
	CanUndo bool           `json:"can_undo,omitempty"`
	NotDone bool           `json:"not_done,omitempty"`
}

func prepOf(p *models.PrepView, names bool) *prepView {
	if p == nil {
		return nil
	}
	v := &prepView{DurationMin: p.DurationMin, ActiveMin: p.Minutes, Over: p.Over, Cookings: len(p.Cooks)}
	if !names {
		return v
	}
	for _, c := range p.Cooks {
		o := prepCookOut{CookID: c.ID, Recipe: c.RecipeName, Servings: c.Total, State: c.State, Yield: c.Yield, ExtraTo: c.ExtraTo,
			CanUndo: c.CanUndo, NotDone: c.NotDone}
		for _, x := range c.Parts {
			if x.Kind == "pack" {
				o.Packs++
			} else {
				o.Meals++
			}
		}
		v.Cooks = append(v.Cooks, o)
	}
	return v
}

func taskVersion(t models.ScheduleTask) string {
	who := uint(0)
	if t.AssignedToUserID != nil {
		who = *t.AssignedToUserID
	}
	return hashOf(t.ID, t.ScheduleID, t.Title, t.Description, t.Time, t.EndTime, who, t.Priority, t.Completed, t.Servings)[:12]
}

func taskKind(t models.ScheduleTask) string {
	switch {
	case t.ThawBatchID != nil:
		return "thaw" // «Достать из морозилки»: держит партия «на два раза»
	case t.RoutineID != nil:
		return "routine"
	case t.RecurringTaskID != nil:
		return "repeating"
	case t.TaskType == "custom", t.TaskType == models.TaskPrep && features.PrepLink(t.OrganizationID): // разовая готовка впрок (NEW-07)
		return kindOneOff
	}
	return t.TaskType
}

// hiddenTask — чего право «Задачи» не показывает: старые записи об уходе за ребёнком.
// Регулярные задачи вида «ребёнок» — обычные задачи «Распорядка», их видно.
func hiddenTask(t models.ScheduleTask) bool { return t.TaskType == "childcare" && t.RoutineID == nil }

func (s *srv) taskView(w *who, t models.ScheduleTask, date string) taskView {
	v := taskView{ID: t.ID, Kind: taskKind(t), Date: date, Title: t.Title, Comment: t.Description, Time: t.Time, EndTime: t.EndTime,
		Important: notify.EffectivePriority(s.db, &t) == "high", Done: t.Completed, RoutineID: t.RoutineID, Version: taskVersion(t)}
	if (t.TaskType == "meal" || t.ThawBatchID != nil) && !w.seesMenu() {
		v.Comment = "" // у еды и «Достать из морозилки» здесь названия блюд
	}
	if t.TaskType == "meal" && w.seesMenu() {
		m := viewMeal(t, date)
		v.Dishes, v.ReadyBy, v.Cooks = m.Dishes, m.ReadyBy, t.Cooks
	}
	v.Prep = prepOf(t.Prep, w.seesMenu())
	if t.AssignedToUserID != nil {
		p := s.person(w, *t.AssignedToUserID)
		v.Person = &p
	}
	if t.UsualUserID != 0 {
		p := s.person(w, t.UsualUserID)
		v.Usually = &p
	}
	if t.Checklist != "" {
		var items []models.ChecklistEntry
		_ = json.Unmarshal([]byte(t.Checklist), &items)
		for _, x := range items {
			mark := ""
			if x.Done {
				mark = " ✓"
			}
			v.Includes = append(v.Includes, x.Text+mark)
		}
	}
	return v
}

// dayTasks — день так, как его видит приложение (с регулярными задачами).
// Прошедшие дни и дни дальше недели — только то, что уже есть: читая, ИИ не собирает дни задним числом и на месяцы вперёд.
func (s *srv) dayTasks(w *who, d time.Time) ([]models.ScheduleTask, *toolError) {
	if d.Before(s.today(w)) || d.After(s.lastBuilt(w)) {
		var out []models.ScheduleTask
		if s.db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
			Where("schedule_tasks.organization_id = ? AND ds.organization_id = ? AND ds.date = ?", w.orgID, w.orgID, d).
			Where("(schedule_tasks.task_type <> 'childcare' OR schedule_tasks.routine_id IS NOT NULL)").
			Preload("Recipes").Preload("Recipe").Order("schedule_tasks.id").Find(&out).Error != nil {
			return nil, &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
		}
		out = models.DropEmptyPrep(s.db, out)
		models.FillMealInfo(s.db, out)
		return out, nil
	}
	return s.builtDay(w, d)
}

// lastBuilt — последний день, который приложение держит собранным.
func (s *srv) lastBuilt(w *who) time.Time { return s.today(w).AddDate(0, 0, routines.Days-1) }

// expected — что по правилам «Распорядка» будет в ещё не собранный день.
func (s *srv) expected(w *who, d time.Time) []map[string]any {
	var list []models.Routine
	s.db.Where("organization_id = ? AND active = ? AND start_date <= ?", w.orgID, true, d).Order("id").Find(&list)
	out := []map[string]any{}
	for _, r := range list {
		if routines.DueByRule(r, d) {
			out = append(out, map[string]any{"routine_id": r.ID, "title": r.Title, "person": s.person(w, r.AssignedToUserID)})
		}
	}
	return out
}

// builtDay — день, собранный приложением.
func (s *srv) builtDay(w *who, d time.Time) ([]models.ScheduleTask, *toolError) {
	var day struct {
		Tasks []models.ScheduleTask `json:"tasks"`
	}
	if e := s.call(w, "GET", "/helper/api/schedule/date/"+d.Format(dateFmt), nil, &day); e != nil {
		return nil, e
	}
	out := day.Tasks[:0]
	for _, t := range day.Tasks {
		if !hiddenTask(t) {
			out = append(out, t)
		}
	}
	return out, nil
}

// task — задача этого дома и её день.
func (s *srv) task(w *who, id uint) (*models.ScheduleTask, time.Time, *toolError) {
	var t models.ScheduleTask
	err := s.db.Where("organization_id = ?", w.orgID).First(&t, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && hiddenTask(t) {
		return nil, time.Time{}, &toolError{Code: "not_found", Message: fmt.Sprintf("There is no task %d in this home.", id)}
	}
	var d models.DailySchedule
	if err != nil || s.db.Where("organization_id = ?", w.orgID).First(&d, t.ScheduleID).Error != nil {
		return nil, time.Time{}, &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
	}
	return &t, clock.Day(d.Date), nil
}

// changeable — задачу ещё можно менять: день не прошёл, не сделана, прочитана такой, какая есть.
func (s *srv) changeable(w *who, t *models.ScheduleTask, d time.Time, version string) *toolError {
	switch {
	case d.Before(s.today(w)):
		return &toolError{Code: "past_date", Message: "This day has passed, its tasks can't be changed."}
	case t.Completed:
		return &toolError{Code: "already_done", Message: "The task is already done. It can be reopened only in the app."}
	case taskVersion(*t) != version:
		return &toolError{Code: "stale", Message: "The task has changed since you read it. Look at it again.",
			Details: map[string]any{"now": s.taskView(w, *t, d.Format(dateFmt))}}
	}
	return nil
}

func notOneOff(t *models.ScheduleTask) *toolError {
	switch taskKind(*t) {
	case kindOneOff:
		return nil
	case "thaw":
		return &toolError{Code: "is_thaw", Message: "This reminder belongs to a dish cooked for several meals; it changes together with the menu. Only the person can be changed."}
	}
	return &toolError{Code: "is_routine", Message: "This task repeats. For this day use decide_day_off or skip_routine_day; for all days — update_routine.",
		Details: map[string]any{"routine_id": t.RoutineID}}
}

// ── Кто отдыхает ────────────────────────────────────────────────────────────

// rests — почему человек отдыхает в этот день ("" — работает). Выходные есть только у помощников, как в приложении.
func (s *srv) rests(w *who, m *models.Membership, d time.Time) (reason, holiday string) {
	if m.Role != models.RoleHelper {
		return "", ""
	}
	st, err := calendar.StatusOn(s.db, w.orgID, m.UserID, d)
	if err != nil || st.Working {
		return "", ""
	}
	return st.Reason, st.Holiday
}

func (s *srv) availableOn(w *who, d time.Time) []person {
	out := []person{}
	for _, m := range s.members(w) {
		if r, _ := s.rests(w, &m, d); r == "" {
			out = append(out, s.person(w, m.UserID))
		}
	}
	return out
}

func (s *srv) nextWorkday(w *who, m *models.Membership, d time.Time) string {
	for i := 1; i <= 14; i++ {
		x := d.AddDate(0, 0, i)
		if r, _ := s.rests(w, m, x); r == "" {
			return x.Format(dateFmt)
		}
	}
	return ""
}

// restWarning — предупреждение о выходном: причина и что можно вместо. nil — не отдыхает.
func (s *srv) restWarning(w *who, personID *uint, d time.Time) map[string]any {
	date := d.Format(dateFmt)
	if personID == nil {
		if calendar.AnyoneWorks(s.db, w.orgID, d) {
			return nil
		}
		return map[string]any{"code": "nobody_works", "date": date, "message": "No helper works on this day.", "available": s.availableOn(w, d)}
	}
	m, e := s.member(w, *personID)
	if e != nil {
		return nil
	}
	reason, holiday := s.rests(w, m, d)
	if reason == "" {
		return nil
	}
	p := s.person(w, m.UserID)
	v := map[string]any{"code": "day_off_" + reason, "date": date, "person": p, "message": p.Name + " is off on this day.", "available": s.availableOn(w, d)}
	if holiday != "" {
		v["holiday"] = holiday
	}
	if x := s.nextWorkday(w, m, d); x != "" {
		v["next_workday"] = x
	}
	return v
}

// ── Входы ───────────────────────────────────────────────────────────────────

type dateInput struct {
	Date string `json:"date" jsonschema:"YYYY-MM-DD in the home (see get_home for today)"`
}

type peopleInput struct {
	Date string `json:"date,omitempty" jsonschema:"YYYY-MM-DD: who works on this day; empty — today"`
}

type findTasksInput struct {
	From     string `json:"from" jsonschema:"YYYY-MM-DD"`
	To       string `json:"to" jsonschema:"YYYY-MM-DD, up to 31 days after from"`
	Query    string `json:"query,omitempty" jsonschema:"part of the title or comment"`
	PersonID uint   `json:"person_id,omitempty" jsonschema:"only this person's tasks"`
	Done     *bool  `json:"done,omitempty"`
}

type newTask struct {
	Title     string `json:"title,omitempty" jsonschema:"up to 120 characters; required, except for type prep (then the app's own title)"`
	Date      string `json:"date" jsonschema:"YYYY-MM-DD, today or later"`
	Time      string `json:"time,omitempty" jsonschema:"HH:MM; empty — any time"`
	EndTime   string `json:"end_time,omitempty" jsonschema:"HH:MM, after time"`
	PersonID  uint   `json:"person_id,omitempty" jsonschema:"who does it (list_people); 0 — any helper"`
	Comment   string `json:"comment,omitempty"`
	Important bool   `json:"important,omitempty"`
	// Разовая готовка впрок (NEW-07): type prep и длительность; заголовок можно не давать.
	Type        string `json:"type,omitempty" jsonschema:"custom (default) or prep: a one-off cooking-ahead session (homes with the food-without-waste batch); one per day"`
	DurationMin int    `json:"duration_min,omitempty" jsonschema:"for prep: minutes, 0 — the default"`
}

type createTasksInput struct {
	Tasks        []newTask `json:"tasks" jsonschema:"1 to 10 one-off tasks"`
	RequestID    string    `json:"request_id" jsonschema:"a new random id for every new request; repeat the same id only when repeating the same request"`
	ConfirmToken string    `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

type updateTaskInput struct {
	ID           uint    `json:"id"`
	Version      string  `json:"version"`
	Title        *string `json:"title,omitempty"`
	Comment      *string `json:"comment,omitempty"`
	Date         *string `json:"date,omitempty" jsonschema:"YYYY-MM-DD: move to another day"`
	Time         *string `json:"time,omitempty" jsonschema:"HH:MM; empty — any time"`
	EndTime      *string `json:"end_time,omitempty" jsonschema:"HH:MM; empty — no end"`
	PersonID     *uint   `json:"person_id,omitempty" jsonschema:"reassign (list_people); 0 — any helper"`
	Important    *bool   `json:"important,omitempty"`
	ConfirmToken string  `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

type taskRefInput struct {
	ID      uint   `json:"id"`
	Version string `json:"version"`
}

type decideInput struct {
	RoutineID uint   `json:"routine_id,omitempty" jsonschema:"a routine from get_day_off"`
	TaskID    uint   `json:"task_id,omitempty" jsonschema:"a one-off task from get_day_off"`
	Date      string `json:"date"`
	Action    string `json:"action" jsonschema:"me (whoever set it up), user (another person), move (the next working day, not meals), skip (not doing it)"`
	PersonID  uint   `json:"person_id,omitempty" jsonschema:"for action user"`

	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

func checkTimes(from, to string) *toolError {
	if from != "" && !hhmmRe.MatchString(from) || to != "" && !hhmmRe.MatchString(to) {
		return &toolError{Code: "bad_time", Message: "time: HH:MM"}
	}
	if to != "" && (from == "" || to <= from) {
		return &toolError{Code: "bad_time", Message: "end_time must be after time"}
	}
	return nil
}

func checkTexts(title, comment string) *toolError {
	if n := utf8.RuneCountInString(strings.TrimSpace(title)); n < 1 || n > maxTitle {
		return &toolError{Code: "bad_title", Message: "title: 1 to 120 characters"}
	}
	if utf8.RuneCountInString(comment) > maxComment {
		return &toolError{Code: "too_long", Message: "the comment is too long (2000 characters at most)"}
	}
	return nil
}

func optPerson(id uint) *uint {
	if id == 0 {
		return nil
	}
	return &id
}

func samePerson(a, b *uint) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

// importantUsed — сколько важных в этот день у человека (и у «любого»), как считает форма; except — кроме этой задачи.
func (s *srv) importantUsed(tasks []models.ScheduleTask, personID *uint, except uint) int {
	n := 0
	for _, t := range tasks {
		if t.ID != except && notify.EffectivePriority(s.db, &t) == "high" &&
			(personID == nil || t.AssignedToUserID == nil || *t.AssignedToUserID == *personID) {
			n++
		}
	}
	return n
}

func (s *srv) importantLimit(w *who) int {
	var org models.Organization
	s.db.Select("id", "high_priority_limit").First(&org, w.orgID)
	if org.HighPriorityLimit <= 0 {
		return 3
	}
	return org.HighPriorityLimit
}

func importantFull(used, limit int, date string) *toolError {
	return &toolError{Code: "important_limit", Message: fmt.Sprintf("There are already %d important tasks on %s, the limit in this home is %d. Create it as a normal task or make another one normal.", used, date, limit),
		Details: map[string]any{"used": used, "limit": limit}}
}

// duplicates — такая же несделанная задача в этот день у того же человека.
func duplicateOf(tasks []models.ScheduleTask, title string, personID *uint, except uint) *models.ScheduleTask {
	for i, t := range tasks {
		if t.ID != except && !t.Completed && strings.EqualFold(strings.TrimSpace(t.Title), strings.TrimSpace(title)) && samePerson(t.AssignedToUserID, personID) {
			return &tasks[i]
		}
	}
	return nil
}

func (s *srv) addTaskTools(reg *registry) {
	tool(reg, peopleRights, &mcp.Tool{Name: "list_people", Annotations: readOnly("People of the home"),
		Description: "People of the home: id, name, role and whether they work on the given day (and why not)."},
		func(w *who, in peopleInput) *mcp.CallToolResult {
			d := s.today(w)
			if in.Date != "" {
				var e *toolError
				if d, e = s.day(w, in.Date, true); e != nil {
					return ref(e)
				}
			}
			out := []map[string]any{}
			for _, m := range s.members(w) {
				reason, holiday := s.rests(w, &m, d)
				v := map[string]any{"id": m.UserID, "name": s.person(w, m.UserID).Name, "role": m.Role, "works": reason == "", "me": m.UserID == w.userID}
				if reason != "" {
					v["off_because"] = reason
				}
				if holiday != "" {
					v["holiday"] = holiday
				}
				out = append(out, v)
			}
			return jsonResult(map[string]any{"date": d.Format(dateFmt), "people": out})
		})

	tool(reg, taskRights, &mcp.Tool{Name: "get_day", Annotations: readOnly("Tasks of a day"),
		Description: "All tasks of one day: what, when, who, important, done. With the recipes and menu right also a meal's dishes (with source) and a prep day's cooking; cooking_minutes per person from the approved week plan. For days more than a week ahead — one-off tasks and the routines expected by their rules. Use ids and versions from here to change tasks."},
		func(w *who, in dateInput) *mcp.CallToolResult {
			d, e := s.day(w, in.Date, true)
			if e != nil {
				return ref(e)
			}
			tasks, e := s.dayTasks(w, d)
			if e != nil {
				return ref(e)
			}
			out := make([]taskView, 0, len(tasks))
			waiting := plans.Waiting(s.db, w.orgID, d)
			for _, t := range tasks {
				v := s.taskView(w, t, d.Format(dateFmt))
				v.WaitingPlan = waiting && t.TaskType == "meal" && len(menu.TaskRecipes(t)) == 0
				out = append(out, v)
			}
			sort.SliceStable(out, func(i, j int) bool { return out[i].Time < out[j].Time })
			res := map[string]any{"date": d.Format(dateFmt), "tasks": out}
			if m := s.dayMinutes(w, d, true); len(m) > 0 {
				res["cooking_minutes"] = m // по утверждённому плану недели: минуты готовки людей против бюджета
			}
			if d.After(s.lastBuilt(w)) {
				res["note"] = "Days more than a week ahead are not built yet: these routines are expected by their rules."
				res["expected_routines"] = s.expected(w, d)
			}
			return jsonResult(res)
		})

	tool(reg, taskRights, &mcp.Tool{Name: "find_tasks", Annotations: readOnly("Find tasks"),
		Description: "Find tasks by words, person or state over up to 31 days (up to 200 tasks)."},
		func(w *who, in findTasksInput) *mcp.CallToolResult {
			from, e := s.day(w, in.From, true)
			if e != nil {
				return ref(e)
			}
			to, e := s.day(w, in.To, true)
			if e != nil {
				return ref(e)
			}
			if to.Before(from) || to.Sub(from) > 31*24*time.Hour {
				return bad("from … to: up to 31 days")
			}
			q := s.db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
				Where("schedule_tasks.organization_id = ? AND ds.organization_id = ? AND ds.date >= ? AND ds.date <= ? AND (schedule_tasks.task_type <> 'childcare' OR schedule_tasks.routine_id IS NOT NULL)", w.orgID, w.orgID, from, to)
			if t := strings.ToLower(strings.TrimSpace(in.Query)); t != "" {
				like := "%" + likeEscape(t) + "%"
				if w.seesMenu() {
					q = q.Where(`(LOWER(schedule_tasks.title) LIKE ? ESCAPE '\' OR LOWER(schedule_tasks.description) LIKE ? ESCAPE '\')`, like, like)
				} else { // у еды в комментарии названия блюд
					q = q.Where(`(LOWER(schedule_tasks.title) LIKE ? ESCAPE '\' OR schedule_tasks.task_type <> 'meal' AND schedule_tasks.thaw_batch_id IS NULL AND LOWER(schedule_tasks.description) LIKE ? ESCAPE '\')`, like, like)
				}
			}
			if in.PersonID != 0 {
				q = q.Where("schedule_tasks.assigned_to_user_id = ?", in.PersonID)
			}
			if in.Done != nil {
				q = q.Where("schedule_tasks.completed = ?", *in.Done)
			}
			var tasks []models.ScheduleTask
			if q.Order("ds.date, schedule_tasks.time, schedule_tasks.id").Limit(200).Find(&tasks).Error != nil {
				return dbError()
			}
			ids := []uint{}
			for _, t := range tasks {
				ids = append(ids, t.ScheduleID)
			}
			dates := map[uint]string{}
			var days []models.DailySchedule
			if len(ids) > 0 && s.db.Select("id", "date").Where("organization_id = ? AND id IN ?", w.orgID, ids).Find(&days).Error != nil {
				return dbError()
			}
			for _, d := range days {
				dates[d.ID] = d.Date.Format(dateFmt)
			}
			out := make([]taskView, 0, len(tasks))
			for _, t := range tasks {
				out = append(out, s.taskView(w, t, dates[t.ScheduleID]))
			}
			return jsonResult(map[string]any{"tasks": out, "note": "Repeating tasks appear here only for days that are already built (about a week ahead); use get_day for a day."})
		})

	tool(reg, taskRights, &mcp.Tool{Name: "get_day_off", Annotations: readOnly("Who is off and what is left"),
		Description: "What is left on a day because someone is off, the current decision for each task and who can take it."},
		func(w *who, in dateInput) *mcp.CallToolResult {
			d, e := s.day(w, in.Date, true)
			if e != nil {
				return ref(e)
			}
			var out map[string]any
			if e := s.call(w, "GET", "/admin/api/routines/day-off?date="+d.Format(dateFmt), nil, &out); e != nil {
				return ref(e)
			}
			delete(out, "working") // то же, что people, для прежних сборок
			s.renamePeople(w, out)
			s.hideThaw(w, out)
			return jsonResult(out)
		})

	tool(reg, taskRights, &mcp.Tool{Name: "create_tasks", Annotations: writes("Create tasks", false),
		Description: "Create 1 to 10 one-off tasks; each person is notified as if the user did it in the app. If a check fails, none is created. More than 3 tasks, a day off, a possible duplicate — the first call returns needs_confirmation."},
		func(w *who, in createTasksInput) *mcp.CallToolResult { return s.createTasks(w, in) })

	tool(reg, taskRights, &mcp.Tool{Name: "update_task", Annotations: writes("Edit a task", true),
		Description: "Edit, reassign or move one one-off task. Only the fields you pass change."},
		func(w *who, in updateTaskInput) *mcp.CallToolResult { return s.updateTask(w, in) })

	tool(reg, taskRights, &mcp.Tool{Name: "delete_task", Annotations: writes("Delete a task", true),
		Description: "Delete one one-off task. It can't be restored. Tell the user which one first."},
		func(w *who, in taskRefInput) *mcp.CallToolResult {
			t, d, e := s.task(w, in.ID)
			if e == nil {
				e = notOneOff(t)
			}
			if e == nil {
				e = s.changeable(w, t, d, in.Version)
			}
			if e != nil {
				return ref(e)
			}
			if b := s.limited(w, limitTasksGone); b != nil {
				return b
			}
			if e = s.call(w, "DELETE", fmt.Sprintf("/admin/api/custom-tasks/%d", t.ID), nil, nil); e != nil {
				return ref(e)
			}
			return jsonResult(map[string]any{"deleted": s.taskView(w, *t, d.Format(dateFmt))})
		})

	tool(reg, taskRights, &mcp.Tool{Name: "decide_day_off", Annotations: writes("Decide for a day off", true),
		Description: "What to do with a task of someone who is off on that day (see get_day_off): whoever set it up, another person, the next working day, or not doing it. Can be changed until the day passes."},
		func(w *who, in decideInput) *mcp.CallToolResult {
			d, e := s.day(w, in.Date, false)
			if e != nil {
				return ref(e)
			}
			if (in.RoutineID == 0) == (in.TaskID == 0) {
				return bad("Pass routine_id or task_id.")
			}
			body := map[string]any{"date": d.Format(dateFmt), "action": in.Action}
			if in.Action == models.DecisionUser {
				body["user_id"] = in.PersonID
			}
			path := fmt.Sprintf("/admin/api/routines/%d/day-decision", in.RoutineID)
			if in.TaskID != 0 {
				// Достать накануне: перенести на другой день — значит, после еды. Не делать и передать — можно.
				thaw, e := s.isThaw(w, in.TaskID)
				if e != nil {
					return ref(e)
				}
				if thaw && in.Action == models.DecisionMove {
					return errResult(toolError{Code: "is_thaw", Message: "It must be taken out of the freezer the evening before the meal, it can't be moved to another day."})
				}
				path = fmt.Sprintf("/admin/api/tasks/%d/day-decision", in.TaskID)
			}
			if in.RoutineID != 0 && in.Action == models.DecisionSkip { // «не делать» отменит и вторую часть
				r, e := s.routine(w, in.RoutineID)
				if e != nil {
					return ref(e)
				}
				ids, e := s.routineDayTasks(w, in.RoutineID, d)
				if e != nil {
					return ref(e)
				}
				args := []any{in.RoutineID, in.Date, in.Action}
				var ask *mcp.CallToolResult
				if plan := s.planDayWarning(w, d, true); r.Kind == models.RoutinePrep && plan != nil {
					// День заготовки в неделе утверждённого плана готовки не отменяет: они ждут ответа владелицы (С5).
					ask = s.askOnly(w, "decide_day_off", args, in.ConfirmToken, plan)
				} else {
					ask = s.askBatches(w, "decide_day_off", args, ids, in.ConfirmToken, s.mealPlanWarning(w, r, d))
				}
				if ask != nil {
					return ask
				}
			}
			if e := s.call(w, "PUT", path, body, nil); e != nil {
				return ref(e)
			}
			return jsonResult(map[string]any{"done": true, "date": d.Format(dateFmt), "action": in.Action})
		})
}

// isThaw — «Достать из морозилки» этого дома; и убранная решением «не делать» (тогда она лежит в слепке).
func (s *srv) isThaw(w *who, id uint) (bool, *toolError) {
	t, _, e := s.task(w, id)
	if e == nil {
		return t.ThawBatchID != nil, nil
	}
	if e.Code != "not_found" {
		return false, e
	}
	var decs []models.TaskDayDecision
	if s.db.Where("organization_id = ? AND task_id = ?", w.orgID, id).Find(&decs).Error != nil {
		return false, &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
	}
	for _, d := range decs {
		var kept map[string][]map[string]any
		if json.Unmarshal([]byte(d.Kept), &kept) != nil {
			continue
		}
		for _, row := range kept["schedule_tasks"] {
			if row["thaw_batch_id"] != nil {
				return true, nil
			}
		}
	}
	return false, nil
}

// hideThaw — план выходного без права на меню: у «Достать из морозилки» в комментарии название блюда.
func (s *srv) hideThaw(w *who, out map[string]any) {
	if w.seesMenu() {
		return
	}
	list, _ := out["tasks"].([]any)
	for _, x := range list {
		m, _ := x.(map[string]any)
		id, _ := m["task_id"].(float64)
		if thaw, e := s.isThaw(w, uint(id)); thaw || e != nil {
			delete(m, "description")
		}
	}
}

func likeEscape(t string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(t)
}

func (s *srv) createTasks(w *who, in createTasksInput) *mcp.CallToolResult {
	if b := badRequestID(in.RequestID); b != nil {
		return b
	}
	if len(in.Tasks) < 1 || len(in.Tasks) > maxCreate {
		return bad("tasks: 1 to 10")
	}
	for i := range in.Tasks { // до проверок: от этого зависит, тот же ли это запрос
		in.Tasks[i].Title, in.Tasks[i].Comment = strings.TrimSpace(in.Tasks[i].Title), strings.TrimSpace(in.Tasks[i].Comment)
		in.Tasks[i].Date = strings.TrimSpace(in.Tasks[i].Date)
	}
	if r, ok := s.done(w, in.RequestID, "create_tasks", in.Tasks); ok {
		return r
	}
	warnings := []map[string]any{}
	limit := s.importantLimit(w)
	days := map[string][]models.ScheduleTask{} // что уже стоит в этих днях; поставленное этим же запросом — следом
	for i := range in.Tasks {
		x := &in.Tasks[i]
		if x.Type == models.TaskPrep && strings.TrimSpace(x.Title) == "" {
			x.Title = models.PrepTitle(models.LangStr(models.AuthorLang(s.db, w.userID)))
		}
		d, e := s.day(w, x.Date, false)
		if e == nil {
			e = checkTexts(x.Title, x.Comment)
		}
		if e == nil {
			e = checkTimes(x.Time, x.EndTime)
		}
		who := optPerson(x.PersonID)
		if e == nil && who != nil {
			_, e = s.member(w, *who)
		}
		date := d.Format(dateFmt)
		if _, ok := days[date]; e == nil && !ok {
			days[date], e = s.dayTasks(w, d)
		}
		if e == nil && x.Important {
			if used := s.importantUsed(days[date], who, 0); used >= limit {
				e = importantFull(used, limit, date)
			}
		}
		if e != nil {
			e.Message = fmt.Sprintf("Task %d (“%s”): %s Nothing was created.", i+1, x.Title, e.Message)
			return ref(e)
		}
		if v := s.restWarning(w, who, d); v != nil {
			v["task"] = x.Title
			warnings = append(warnings, v)
		}
		if t := duplicateOf(days[date], x.Title, who, 0); t != nil {
			warnings = append(warnings, map[string]any{"code": "possible_duplicate", "task": x.Title, "date": date, "message": "The same task is already there."})
		}
		p := ""
		if x.Important {
			p = "high"
		}
		days[date] = append(days[date], models.ScheduleTask{Title: x.Title, AssignedToUserID: who, Priority: p, TaskType: "custom"})
	}
	if len(warnings) > 0 || len(in.Tasks) > askCreate {
		args := []any{in.Tasks, in.RequestID, warnings} // обстоятельства сменились (дали отгул) — покажем заново
		if in.ConfirmToken == "" {
			return s.needsConfirmation(w, "create_tasks", args, map[string]any{"warnings": warnings, "will_create": len(in.Tasks)},
				"Check this with the user.")
		}
		if !s.confirms.take(in.ConfirmToken, w.grantID, "create_tasks", args, time.Now()) {
			return errResult(confirmationExpired)
		}
	}
	return s.once(w, in.RequestID, "create_tasks", in.Tasks, func() *mcp.CallToolResult {
		out := []map[string]any{}
		failed := 0
		for _, x := range in.Tasks {
			body := map[string]any{"date": x.Date, "time": x.Time, "end_time": x.EndTime, "title": x.Title, "description": x.Comment,
				"task_type": x.Type, "duration_min": x.DurationMin}
			if x.Important {
				body["priority"] = "high"
			}
			if x.PersonID != 0 {
				body["assigned_to_user_id"] = x.PersonID
			}
			var t models.ScheduleTask
			if e := s.call(w, "POST", "/admin/api/custom-tasks", body, &t); e != nil {
				failed++
				out = append(out, map[string]any{"status": "failed", "title": x.Title, "error": e})
				continue
			}
			out = append(out, map[string]any{"status": "created", "task": s.taskView(w, t, x.Date)})
		}
		if failed == len(in.Tasks) {
			return errResult(toolError{Code: "server_error", Message: "Nothing was created, try later.", Retry: true})
		}
		return jsonResult(map[string]any{"tasks": out})
	})
}

func (s *srv) updateTask(w *who, in updateTaskInput) *mcp.CallToolResult {
	t, d, e := s.task(w, in.ID)
	if e == nil {
		// «Достать из морозилки» — только передать другому: время, день и слова держит партия.
		onlyPerson := in.PersonID != nil && in.Title == nil && in.Comment == nil && in.Date == nil && in.Time == nil && in.EndTime == nil && in.Important == nil
		if t.ThawBatchID == nil || !onlyPerson {
			e = notOneOff(t)
		}
	}
	if e == nil {
		e = s.changeable(w, t, d, in.Version)
	}
	if e != nil {
		return ref(e)
	}
	next := *t
	day := d
	if in.Title != nil {
		next.Title = strings.TrimSpace(*in.Title)
	}
	if in.Comment != nil {
		next.Description = strings.TrimSpace(*in.Comment)
	}
	if in.Time != nil {
		next.Time = *in.Time
		if *in.Time == "" {
			next.EndTime = ""
		}
	}
	if in.EndTime != nil {
		next.EndTime = *in.EndTime
	}
	if in.Date != nil {
		if day, e = s.day(w, *in.Date, false); e != nil {
			return ref(e)
		}
	}
	if in.PersonID != nil {
		next.AssignedToUserID = optPerson(*in.PersonID)
		if next.AssignedToUserID != nil {
			if _, e := s.member(w, *next.AssignedToUserID); e != nil {
				return ref(e)
			}
		}
	}
	if in.Title != nil || in.Comment != nil {
		if e := checkTexts(next.Title, next.Description); e != nil {
			return ref(e)
		}
	}
	if in.Time != nil || in.EndTime != nil {
		if e := checkTimes(next.Time, next.EndTime); e != nil {
			return ref(e)
		}
	}
	moved, reassigned := !day.Equal(d), !samePerson(t.AssignedToUserID, next.AssignedToUserID)
	important := notify.EffectivePriority(s.db, t) == "high"
	if in.Important != nil {
		important = *in.Important
	}
	if important && (moved || reassigned || in.Important != nil) {
		tasks, e := s.dayTasks(w, day)
		if e != nil {
			return ref(e)
		}
		limit := s.importantLimit(w)
		if used := s.importantUsed(tasks, next.AssignedToUserID, t.ID); used >= limit {
			return ref(importantFull(used, limit, day.Format(dateFmt)))
		}
	}
	if moved || reassigned {
		if v := s.restWarning(w, next.AssignedToUserID, day); v != nil {
			plain := in
			plain.ConfirmToken = ""
			args := []any{plain, v}
			if in.ConfirmToken == "" {
				return s.needsConfirmation(w, "update_task", args, map[string]any{"warnings": []any{v}}, "Check this with the user.")
			}
			if !s.confirms.take(in.ConfirmToken, w.grantID, "update_task", args, time.Now()) {
				return errResult(confirmationExpired)
			}
		}
	}
	// Проверки выше могли ждать сборку дня: берём задачу заново. Изменилась — чужую правку не затираем.
	fresh, fd, e := s.task(w, t.ID)
	if e == nil {
		e = s.changeable(w, fresh, fd, in.Version)
	}
	if e != nil {
		return ref(e)
	}
	if next.AssignedToUserID != nil && !reassigned {
		if _, gone := s.member(w, *next.AssignedToUserID); gone != nil {
			return errResult(toolError{Code: "not_in_home", Message: "The person of this task is no longer in the home: pass person_id of someone else too."})
		}
	}
	body := map[string]any{"time": next.Time, "end_time": next.EndTime, "title": next.Title, "description": next.Description,
		"task_category_id": fresh.TaskCategoryID, "assigned_to_user_id": next.AssignedToUserID, "assignee_set": reassigned}
	if in.Important != nil {
		body["priority"] = map[bool]string{true: "high", false: "normal"}[*in.Important]
	}
	if moved {
		body["date"] = day.Format(dateFmt)
	}
	if e := s.call(w, "PUT", fmt.Sprintf("/admin/api/tasks/%d", t.ID), body, nil); e != nil {
		return ref(e)
	}
	saved, sd, e := s.task(w, t.ID)
	if e != nil {
		return ref(e)
	}
	return jsonResult(s.taskView(w, *saved, sd.Format(dateFmt)))
}
