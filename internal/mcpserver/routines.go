package mcpserver

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/routines"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"
)

// «Распорядок» (право «Задачи»): регулярные задачи. Правила — у приложения (handlers/routines.go), здесь — два шага,
// версия и повтор запроса.

type routineDish struct {
	DishTypeID uint    `json:"dish_type_id" jsonschema:"list_dish_types in recipes, or dishes of an existing meal"`
	DishType   string  `json:"dish_type,omitempty" jsonschema:"read only"`
	Servings   float64 `json:"servings,omitempty" jsonschema:"0.5 to 20, in halves (0.5 — a child's serving, half of an adult one); 0 or omitted for a meal for_kid — 0.5"`
	DishTypes  []uint  `json:"dish_types,omitempty" jsonschema:"compatible dish types, dish_type_id first: a recipe of any of them can be picked (a child's breakfast: Breakfast or Snack); omitted — kept"`
}

type routineView struct {
	ID        uint          `json:"id"`
	Kind      string        `json:"kind"`
	Title     string        `json:"title"`
	Comment   string        `json:"comment,omitempty"`
	Important bool          `json:"important"`
	Active    bool          `json:"active"`
	Weekdays  []int         `json:"weekdays,omitempty"`
	EveryN    int           `json:"every_n_days,omitempty"`
	StartDate string        `json:"start_date"`
	TimeMode  string        `json:"time_mode"`
	Times     []string      `json:"times"`
	Person    person        `json:"person"`
	Dishes    []routineDish `json:"dishes,omitempty"`
	Includes  []string      `json:"includes,omitempty"`
	// Дни недели, где у задачи своё время и свои порции блюд (по номерам блюд). Меняются только в приложении,
	// правка задачи здесь их сохраняет.
	OtherDays []models.DayGroup `json:"other_days,omitempty"`
	// Только у еды: «для малыша» и «как кормим».
	ForKid   bool   `json:"for_kid,omitempty"`
	FeedMode string `json:"feed_mode,omitempty"`
	FeedFrom *uint  `json:"feed_from_routine_id,omitempty"`
	// Только у дня заготовки: сколько длится, минут.
	DurationMin int    `json:"duration_min,omitempty"`
	Version     string `json:"version"`
}

type routineFields struct {
	Title     *string        `json:"title,omitempty"`
	Comment   *string        `json:"comment,omitempty"`
	Important *bool          `json:"important,omitempty"`
	Weekdays  *[]int         `json:"weekdays,omitempty" jsonschema:"1 = Mon … 7 = Sun; weekdays or every_n_days"`
	EveryN    *int           `json:"every_n_days,omitempty" jsonschema:"1 to 60"`
	StartDate *string        `json:"start_date,omitempty" jsonschema:"YYYY-MM-DD, today or later"`
	TimeMode  *string        `json:"time_mode,omitempty" jsonschema:"exact (1 to 6 times), span (from and to), any"`
	Times     *[]string      `json:"times,omitempty" jsonschema:"HH:MM"`
	PersonID  *uint          `json:"person_id,omitempty" jsonschema:"who does it (list_people)"`
	Dishes    *[]routineDish `json:"dishes,omitempty" jsonschema:"meals only: 1 to 5 dishes"`
	Includes  *[]string      `json:"includes,omitempty" jsonschema:"not for meals: what it includes, up to 15 short items"`
	ForKid    *bool          `json:"for_kid,omitempty" jsonschema:"meals only: a child's meal (servings 0.5 by default)"`
	FeedMode  *string        `json:"feed_mode,omitempty" jsonschema:"meals only, how it is fed: cook (default), stock (from the freezer or fridge stock), from_meal (a part of another meal: feed_from_routine_id), nocook (no cooking, no shopping)"`
	FeedFrom  *uint          `json:"feed_from_routine_id,omitempty" jsonschema:"the routine id of the meal it is a part of (sets feed_mode from_meal); that meal can't be from_meal itself"`
	Duration  *int           `json:"duration_min,omitempty" jsonschema:"prep days only: how long the session is, 15 to 300 minutes (default 60)"`
}

type createRoutineInput struct {
	Kind string `json:"kind" jsonschema:"food, clean, kid, pet, other or prep (a prep day: cooking ahead for the stock and other meals; one time, no dishes; what to cook is set in the app)"`
	routineFields
	RequestID    string `json:"request_id" jsonschema:"a new random id for every new request; repeat the same id only when repeating the same request"`
	ConfirmToken string `json:"confirm_token,omitempty"`
}

type updateRoutineInput struct {
	ID      uint   `json:"id"`
	Version string `json:"version"`
	routineFields
	Active       *bool  `json:"active,omitempty" jsonschema:"false — pause, true — resume"`
	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

type deleteRoutineInput struct {
	ID           uint   `json:"id"`
	Version      string `json:"version"`
	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

type routineDayInput struct {
	RoutineID uint   `json:"routine_id"`
	Date      string `json:"date" jsonschema:"YYYY-MM-DD"`

	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

func weekdayList(s string) []int {
	out := []int{}
	set := routines.ParseWeekdays(s)
	for d := 1; d <= 7; d++ {
		if set[d] {
			out = append(out, d)
		}
	}
	return out
}

func (s *srv) routineView(w *who, r models.Routine, types map[uint]string) routineView {
	v := routineView{ID: r.ID, Kind: r.Kind, Title: r.Title, Comment: r.Description, Important: r.Priority == "high", Active: r.Active,
		StartDate: r.StartDate.Format(dateFmt), TimeMode: r.TimeMode, Times: r.TimeList(), Person: s.person(w, r.AssignedToUserID)}
	if v.Times == nil {
		v.Times = []string{}
	}
	if r.RepeatKind == models.RepeatWeekdays {
		v.Weekdays = weekdayList(r.Weekdays)
	} else {
		v.EveryN = r.EveryN
	}
	for _, d := range r.Dishes {
		v.Dishes = append(v.Dishes, routineDish{DishTypeID: d.DishTypeID, DishType: types[d.DishTypeID], Servings: d.Servings.Servings(), DishTypes: d.DishTypes()})
	}
	if r.Kind == models.RoutineFood {
		v.ForKid, v.FeedMode, v.FeedFrom = r.ForKid, r.FeedMode, r.FeedFromRoutineID
	}
	if r.Kind == models.RoutinePrep {
		v.DurationMin = r.DurationMin
	}
	for _, c := range r.Checklist {
		v.Includes = append(v.Includes, c.Text)
	}
	if r.RepeatKind == models.RepeatWeekdays {
		v.OtherDays = r.DayGroups
	}
	v.Version = hashOf(v)[:12]
	return v
}

// routine — регулярная задача этого дома.
func (s *srv) routine(w *who, id uint) (*models.Routine, *toolError) {
	var r models.Routine
	err := s.db.Where("organization_id = ?", w.orgID).Preload("Dishes", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).
		Preload("Checklist", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).First(&r, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, &toolError{Code: "not_found", Message: fmt.Sprintf("There is no routine %d in this home.", id)}
	}
	if err != nil {
		return nil, &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
	}
	return &r, nil
}

// futureDays — сколько уже собранных несделанных дней пересоберётся или уйдёт.
func (s *srv) futureDays(w *who, routineID uint) int64 {
	var n int64
	s.db.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND schedule_tasks.routine_id = ? AND schedule_tasks.completed = ? AND ds.date >= ?", w.orgID, routineID, false, s.today(w)).Count(&n)
	return n
}

// routineBody — тело запроса приложения: то, что есть, и поверх — названные поля.
func routineBody(v routineView, f routineFields) map[string]any {
	if f.Title != nil {
		v.Title = *f.Title
	}
	if f.Comment != nil {
		v.Comment = *f.Comment
	}
	if f.Important != nil {
		v.Important = *f.Important
	}
	if f.Weekdays != nil {
		v.Weekdays, v.EveryN = *f.Weekdays, 0
	}
	if f.EveryN != nil {
		v.Weekdays, v.EveryN = nil, *f.EveryN
	}
	if f.StartDate != nil {
		v.StartDate = *f.StartDate
	}
	if f.TimeMode != nil {
		v.TimeMode = *f.TimeMode
	}
	if f.Times != nil {
		v.Times = *f.Times
	}
	if f.PersonID != nil {
		v.Person.ID = *f.PersonID
	}
	if f.Dishes != nil {
		v.Dishes = *f.Dishes
	}
	if f.Includes != nil {
		v.Includes = *f.Includes
	}
	if f.ForKid != nil {
		v.ForKid = *f.ForKid
	}
	if f.FeedMode != nil {
		v.FeedMode = *f.FeedMode
	}
	if f.FeedFrom != nil {
		v.FeedFrom = f.FeedFrom
		if f.FeedMode == nil { // назвали, частью какой еды кормим, — значит, «часть другой еды»
			v.FeedMode = models.FeedFromMeal
		}
	}
	if f.Duration != nil {
		v.DurationMin = *f.Duration
	}
	repeat := models.RepeatWeekdays
	if v.EveryN != 0 {
		repeat = models.RepeatEveryN
	}
	prio := ""
	if v.Important {
		prio = "high"
	}
	body := map[string]any{"kind": v.Kind, "title": v.Title, "description": v.Comment, "priority": prio, "repeat_kind": repeat, "weekdays": v.Weekdays,
		"every_n": v.EveryN, "start_date": v.StartDate, "time_mode": v.TimeMode, "times": v.Times, "assigned_to_user_id": v.Person.ID,
		"dishes": dishesBody(v.Dishes), "checklist": v.Includes, "for_kid": v.ForKid, "feed_mode": v.FeedMode, "feed_from_routine_id": v.FeedFrom}
	if v.Kind == models.RoutinePrep {
		body["duration_min"] = v.DurationMin // 0 — по умолчанию час
	}
	return body
}

// dishesBody — блюда для обработчика приложения: порции в servings_half, чтобы 3 вместо 2½ было правкой,
// а не «округлённым старым приложением» (models.ServingsIn).
func dishesBody(ds []routineDish) []map[string]any {
	out := make([]map[string]any, 0, len(ds))
	for _, d := range ds {
		m := map[string]any{"dish_type_id": d.DishTypeID}
		if d.Servings != 0 { // нет — у детской еды ½, у остальной ошибка обработчика
			m["servings_half"] = int(models.HalvesOf(d.Servings))
		}
		if d.DishTypes != nil {
			m["dish_types"] = d.DishTypes
		}
		out = append(out, m)
	}
	return out
}

// checkFields — чего обработчик приложения не проверяет: оба повтора сразу, начало в прошлом, лишняя длина списка.
func (s *srv) checkFields(w *who, f routineFields) *toolError {
	if f.Weekdays != nil && f.EveryN != nil {
		return &toolError{Code: "bad_repeat", Message: "Pass weekdays or every_n_days, not both."}
	}
	if f.StartDate != nil {
		d, e := s.day(w, *f.StartDate, false)
		if e != nil {
			return e
		}
		*f.StartDate = d.Format(dateFmt)
	}
	if f.Weekdays != nil && len(*f.Weekdays) > 7 || f.Times != nil && len(*f.Times) > 6 || f.Dishes != nil && len(*f.Dishes) > 5 || f.Includes != nil && len(*f.Includes) > 15 {
		return &toolError{Code: "bad_input", Message: "Too many values in a list."}
	}
	if f.PersonID != nil {
		if _, e := s.member(w, *f.PersonID); e != nil {
			return e
		}
	}
	return nil
}

func (s *srv) addRoutineTools(reg *registry) {
	tool(reg, taskRights, &mcp.Tool{Name: "list_routines", Annotations: readOnly("Routines"),
		Description: "The home's routines (tasks that repeat): what, how often, when, who, dishes by type, what is included. Use ids and versions from here."},
		func(w *who, _ noInput) *mcp.CallToolResult {
			var list []models.Routine
			if s.db.Where("organization_id = ?", w.orgID).Preload("Dishes", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).
				Preload("Checklist", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).Order("id").Find(&list).Error != nil {
				return dbError()
			}
			types := s.typeNames(w.orgID)
			out := make([]routineView, 0, len(list))
			for _, r := range list {
				out = append(out, s.routineView(w, r, types))
			}
			return jsonResult(map[string]any{"routines": out})
		})

	tool(reg, taskRights, &mcp.Tool{Name: "create_routine", Annotations: writes("Create a routine", true),
		Description: "Create a task that repeats: by weekdays or every N days, for one person. Tell the user what you'll create first."},
		func(w *who, in createRoutineInput) *mcp.CallToolResult {
			if b := badRequestID(in.RequestID); b != nil {
				return b
			}
			if in.StartDate != nil { // до проверок: от этого зависит, тот же ли это запрос
				*in.StartDate = strings.TrimSpace(*in.StartDate)
			}
			args := []any{in.Kind, in.routineFields}
			if r, ok := s.done(w, in.RequestID, "create_routine", args); ok {
				return r
			}
			if e := s.checkFields(w, in.routineFields); e != nil {
				return ref(e)
			}
			if in.PersonID == nil {
				return bad("person_id is required (list_people)")
			}
			v := routineView{Kind: in.Kind, TimeMode: models.TimeAny}
			body := routineBody(v, in.routineFields)
			title, _ := body["title"].(string)
			var same int64
			s.db.Model(&models.Routine{}).Where("organization_id = ? AND LOWER(title) = LOWER(?)", w.orgID, strings.TrimSpace(title)).Count(&same)
			if same > 0 {
				if in.ConfirmToken == "" {
					return s.needsConfirmation(w, "create_routine", append(args, in.RequestID), map[string]any{"warnings": []any{
						map[string]any{"code": "possible_duplicate", "message": "A routine with this name already exists."}}}, "Check this with the user.")
				}
				if !s.confirms.take(in.ConfirmToken, w.grantID, "create_routine", append(args, in.RequestID), time.Now()) {
					return errResult(confirmationExpired)
				}
			}
			return s.once(w, in.RequestID, "create_routine", args, func() *mcp.CallToolResult {
				var r models.Routine
				if e := s.call(w, "POST", "/admin/api/routines", body, &r); e != nil {
					return ref(e)
				}
				return jsonResult(s.routineView(w, r, s.typeNames(w.orgID)))
			})
		})

	tool(reg, taskRights, &mcp.Tool{Name: "update_routine", Annotations: writes("Edit a routine", true),
		Description: "Change a routine for all coming days, pause or resume it. Only the fields you pass change. The first call returns needs_confirmation: what changes and how many days will be rebuilt; edits made for single days may be lost, except meals set by hand."},
		func(w *who, in updateRoutineInput) *mcp.CallToolResult {
			r, e := s.routine(w, in.ID)
			if e == nil {
				e = s.checkFields(w, in.routineFields)
			}
			if e != nil {
				return ref(e)
			}
			types := s.typeNames(w.orgID)
			v := s.routineView(w, *r, types)
			if v.Version != in.Version {
				return errResult(toolError{Code: "stale", Message: "The routine has changed since you read it. Look at it again.", Details: map[string]any{"now": v}})
			}
			onlyActive := in.routineFields == (routineFields{})
			if onlyActive && in.Active == nil {
				return bad("Nothing to change.")
			}
			parties := s.routineBatches(w, r.ID)
			plain := in
			plain.ConfirmToken = ""
			args := []any{plain, parties}
			if in.ConfirmToken == "" {
				return s.needsConfirmation(w, "update_routine", args, map[string]any{"now": v, "will_change": in.routineFields, "active": in.Active, "days_to_rebuild": s.futureDays(w, r.ID), "cooked_for_two_times": len(parties)},
					"The routine will change for all coming days.")
			}
			if !s.confirms.take(in.ConfirmToken, w.grantID, "update_routine", args, time.Now()) {
				return errResult(confirmationExpired)
			}
			// Первый шаг был раньше: правила могли поменять — чужую правку не затираем.
			if r, e = s.routine(w, in.ID); e != nil {
				return ref(e)
			}
			if v = s.routineView(w, *r, types); v.Version != in.Version {
				return errResult(toolError{Code: "stale", Message: "The routine has changed since you read it. Look at it again.", Details: map[string]any{"now": v}})
			}
			if !onlyActive {
				body := routineBody(v, in.routineFields)
				body["task_category_id"] = r.TaskCategoryID
				if in.Active != nil {
					body["active"] = *in.Active
				}
				e = s.call(w, "PUT", fmt.Sprintf("/admin/api/routines/%d", r.ID), body, nil)
			} else {
				e = s.call(w, "PATCH", fmt.Sprintf("/admin/api/routines/%d/active", r.ID), map[string]any{"active": *in.Active}, nil)
			}
			if e != nil {
				return ref(e)
			}
			if in.Active != nil && !*in.Active && routines.ClearAll(s.rdb(w, recipelog.CauseRoutinePause), w.orgID, r.ID) != nil { // пауза: и поправленные дни
				return dbError()
			}
			if r, e = s.routine(w, in.ID); e != nil {
				return ref(e)
			}
			return jsonResult(s.routineView(w, *r, types))
		})

	tool(reg, taskRights, &mcp.Tool{Name: "delete_routine", Annotations: writes("Delete a routine", true),
		Description: "Delete a routine and its coming days; past and done tasks stay. Can't be restored. The first call returns needs_confirmation."},
		func(w *who, in deleteRoutineInput) *mcp.CallToolResult {
			r, e := s.routine(w, in.ID)
			if e != nil {
				return ref(e)
			}
			v := s.routineView(w, *r, s.typeNames(w.orgID))
			if v.Version != in.Version {
				return errResult(toolError{Code: "stale", Message: "The routine has changed since you read it. Look at it again.", Details: map[string]any{"now": v}})
			}
			parties := s.routineBatches(w, r.ID)
			args := []any{in.ID, in.Version, parties}
			if in.ConfirmToken == "" {
				return s.needsConfirmation(w, "delete_routine", args, map[string]any{"routine": v, "days_to_remove": s.futureDays(w, r.ID), "cooked_for_two_times": len(parties)},
					"The routine and its coming days will be deleted; this can't be undone.")
			}
			if !s.confirms.take(in.ConfirmToken, w.grantID, "delete_routine", args, time.Now()) {
				return errResult(confirmationExpired)
			}
			if b := s.limited(w, limitDeletes); b != nil {
				return b
			}
			if e := s.call(w, "DELETE", fmt.Sprintf("/admin/api/routines/%d", r.ID), nil, nil); e != nil {
				return ref(e)
			}
			if routines.ClearAll(s.rdb(w, recipelog.CauseRoutineDelete), w.orgID, r.ID) != nil { // обещали убрать все будущие дни
				return dbError()
			}
			return jsonResult(map[string]any{"deleted": v.Title})
		})

	tool(reg, taskRights, &mcp.Tool{Name: "skip_routine_day", Annotations: writes("Remove a routine for one day", true),
		Description: "Remove a routine's tasks on one day; other days stay. Tell the user first."},
		func(w *who, in routineDayInput) *mcp.CallToolResult {
			d, e := s.day(w, in.Date, false)
			if e != nil {
				return ref(e)
			}
			r, e := s.routine(w, in.RoutineID)
			if e != nil {
				return ref(e)
			}
			if r.Kind == models.RoutinePrep { // убрать день заготовки — значит потерять его готовки (PRD 6.6, С5)
				return errResult(toolError{Code: "is_prep_day", Message: "A prep day is not removed this way: its cooking would be lost. Move it with decide_day_off (action move), or, on a day off, decide_day_off with skip — then the week plan asks to move or rebuild."})
			}
			tasks, e := s.builtDay(w, d) // и далёкий день: собираем, чтобы было что убрать
			if e != nil {
				return ref(e)
			}
			var ids []uint
			for _, t := range tasks {
				if t.RoutineID == nil || *t.RoutineID != r.ID {
					continue
				}
				if t.Completed {
					return errResult(toolError{Code: "already_done", Message: "It is already done on this day."})
				}
				ids = append(ids, t.ID)
			}
			if len(ids) == 0 {
				return errResult(toolError{Code: "not_due", Message: "The routine is not scheduled on this day."})
			}
			if r := s.askBatches(w, "skip_routine_day", []any{in.RoutineID, in.Date}, ids, in.ConfirmToken, s.mealPlanWarning(w, r, d)); r != nil {
				return r
			}
			for _, id := range ids {
				if e := s.call(w, "DELETE", fmt.Sprintf("/admin/api/custom-tasks/%d", id), nil, nil); e != nil && e.Code != "not_found" {
					return ref(e)
				}
			}
			return jsonResult(map[string]any{"removed": r.Title, "date": d.Format(dateFmt)})
		})
}

// batchIDs — действующие партии «на два раза», где участвует эта еда.
func (s *srv) batchIDs(w *who, tasks any) []uint {
	ids := []uint{}
	s.db.Model(&models.Batch{}).Where("organization_id = ? AND state IN ? AND (cook_id IN (SELECT id FROM cooks WHERE task_id IN (?)) OR eat_task_id IN (?))", w.orgID,
		[]string{models.BatchPlanned, models.BatchCooked}, tasks, tasks).Order("id").Pluck("id", &ids)
	return ids
}

// routineBatches — партии с едой этой регулярной задачи: правка и удаление могут их отменить.
func (s *srv) routineBatches(w *who, routineID uint) []uint {
	return s.batchIDs(w, s.db.Model(&models.ScheduleTask{}).Select("id").Where("routine_id = ? AND completed = ?", routineID, false))
}

// routineDayTasks — задачи регулярной в этот день.
func (s *srv) routineDayTasks(w *who, routineID uint, d time.Time) ([]uint, *toolError) {
	tasks, e := s.builtDay(w, d)
	if e != nil {
		return nil, e
	}
	ids := []uint{}
	for _, t := range tasks {
		if t.RoutineID != nil && *t.RoutineID == routineID {
			ids = append(ids, t.ID)
		}
	}
	return ids, nil
}

// askBatches — еду на день убирают, а она в готовке «на несколько раз» или в плане недели (plan — предупреждение плана,
// nil — нет): сначала предупредить. nil — можно делать.
func (s *srv) askBatches(w *who, tool string, args []any, tasks []uint, token string, plan map[string]any) *mcp.CallToolResult {
	if len(tasks) == 0 {
		return nil
	}
	list := s.batchIDs(w, tasks)
	warnings := []any{}
	if len(list) > 0 {
		warnings = append(warnings, map[string]any{"code": "cooked_for_two_times",
			"message": "A dish of this meal is cooked for several meals: its other parts and their reminders will be cancelled too."})
	}
	if plan != nil {
		warnings = append(warnings, plan)
	}
	if len(warnings) == 0 {
		return nil
	}
	args = append(args, list, plan != nil)
	if token == "" {
		return s.needsConfirmation(w, tool, args, map[string]any{"warnings": warnings}, "Check this with the user.")
	}
	if !s.confirms.take(token, w.grantID, tool, args, time.Now()) {
		return errResult(confirmationExpired)
	}
	return nil
}

// limited — засчитать действие в его суточный счёт; не nil — счёт исчерпан.
func (s *srv) limited(w *who, l limit) *mcp.CallToolResult {
	if wait, ok := s.limits.take(w.grantID, time.Now(), l); !ok {
		return errResult(toolError{Code: "daily_limit", Message: "Too many such changes in a day, the rest can be done in the app.", Seconds: seconds(wait)})
	}
	return nil
}

// askOnly — одно предупреждение без партий: первый шаг спрашивает, второй с кодом проходит. nil — можно делать.
func (s *srv) askOnly(w *who, tool string, args []any, token string, warning map[string]any) *mcp.CallToolResult {
	args = append(args, warning["code"])
	if token == "" {
		return s.needsConfirmation(w, tool, args, map[string]any{"warnings": []any{warning}}, "Check this with the user.")
	}
	if !s.confirms.take(token, w.grantID, tool, args, time.Now()) {
		return errResult(confirmationExpired)
	}
	return nil
}
