package handlers

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/shopping"
)

// «Ритм дома»: регулярные задачи, типы блюд, решения на день, когда помощник отдыхает.
// Требования — helper/docs/work/routines/PRD.md.

var hhmm = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// routineDishInput — блюдо: тип и порции (servings_half или servings числом — models.ServingsIn).
type routineDishInput struct {
	DishTypeID uint `json:"dish_type_id"`
	// Совместимые типы, основной первым (детский завтрак: «Завтрак» или «Перекус»). Нет поля (старое приложение,
	// прежний MCP) — остаются прежние у блюда с тем же номером и основным типом.
	DishTypes *[]uint `json:"dish_types"`
	models.ServingsIn
}

type routineInput struct {
	Kind             string             `json:"kind"`
	Title            string             `json:"title"`
	Description      string             `json:"description"`
	TaskCategoryID   *uint              `json:"task_category_id"`
	Priority         string             `json:"priority"`
	Active           *bool              `json:"active"`
	RepeatKind       string             `json:"repeat_kind"`
	Weekdays         []int              `json:"weekdays"`
	EveryN           int                `json:"every_n"`
	StartDate        string             `json:"start_date"`
	TimeMode         string             `json:"time_mode"`
	Times            []string           `json:"times"`
	AssignedToUserID uint               `json:"assigned_to_user_id"`
	Dishes           []routineDishInput `json:"dishes"`
	Checklist        []string           `json:"checklist"`
	// «Другие дни»: нет поля (старое приложение, MCP) — прежние остаются, без дней, которых в задаче больше нет.
	DayGroups *[]models.DayGroup `json:"day_groups"`
	// Еда «для малыша» и «как кормим» (только у еды). Нет поля (старое приложение) — прежнее значение.
	ForKid            *bool   `json:"for_kid"`
	FeedMode          *string `json:"feed_mode"`
	FeedFromRoutineID *uint   `json:"feed_from_routine_id"` // для feed_mode = from_meal
	// Сколько длится день заготовки, минуты (только kind = prep; нет поля или 0 — прежнее или час).
	DurationMin *int `json:"duration_min"`
}

func bad(c *gin.Context, code, msg string) {
	c.JSON(http.StatusBadRequest, gin.H{"error": msg, "code": code})
}

// build проверяет ввод и собирает регулярную задачу (без id, дома и автора).
func (h *AdminHandler) buildRoutine(c *gin.Context, in routineInput, r *models.Routine) ([]models.RoutineDish, []models.RoutineChecklistItem, bool) {
	orgID := h.orgID(c)
	switch in.Kind {
	case models.RoutineFood, models.RoutineClean, models.RoutineKid, models.RoutinePet, models.RoutineOther, models.RoutinePrep:
	default:
		bad(c, "bad_kind", "kind must be food|clean|kid|pet|other|prep")
		return nil, nil, false
	}
	title := strings.TrimSpace(in.Title)
	if title == "" && in.Kind == models.RoutinePrep { // без названия — «Готовка впрок» на языке автора (SVC-06)
		lang := "ru"
		if l := models.AuthorLang(h.db, currentUserID(c)); l != nil {
			lang = *l
		}
		title = models.PrepTitle(lang)
	}
	if title == "" || utf8.RuneCountInString(title) > 120 {
		bad(c, "bad_title", "title is required, up to 120 characters")
		return nil, nil, false
	}
	desc := strings.TrimSpace(in.Description)
	if utf8.RuneCountInString(desc) > 2000 {
		bad(c, "bad_description", "description is too long")
		return nil, nil, false
	}
	prio := ""
	if in.Priority == "high" {
		prio = "high"
	}
	// Как часто
	switch in.RepeatKind {
	case models.RepeatWeekdays:
		days := routines.SortedWeekdays(in.Weekdays)
		if days == "" {
			bad(c, "bad_weekdays", "choose at least one weekday (1 = Mon … 7 = Sun)")
			return nil, nil, false
		}
		r.Weekdays, r.EveryN = days, 1
	case models.RepeatEveryN:
		if in.EveryN < 1 || in.EveryN > 60 {
			bad(c, "bad_every_n", "every_n must be 1..60")
			return nil, nil, false
		}
		r.EveryN, r.Weekdays = in.EveryN, ""
	default:
		bad(c, "bad_repeat", "repeat_kind must be weekdays|every_n")
		return nil, nil, false
	}
	start := clock.OrgToday(h.db, orgID)
	if in.StartDate != "" {
		d, err := time.Parse("2006-01-02", in.StartDate)
		if err != nil {
			bad(c, "bad_start_date", "start_date: YYYY-MM-DD")
			return nil, nil, false
		}
		start = clock.Day(d)
	}
	// Время — как у обычной задачи
	times := []string{}
	for _, t := range in.Times {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if !hhmm.MatchString(t) {
			bad(c, "bad_time", "times: HH:MM")
			return nil, nil, false
		}
		times = append(times, t)
	}
	switch in.TimeMode {
	case models.TimeExact:
		if len(times) < 1 || len(times) > 6 {
			bad(c, "bad_times", "exact time: 1..6 times")
			return nil, nil, false
		}
		sort.Strings(times)
	case models.TimeSpan:
		if len(times) != 2 || times[0] >= times[1] {
			bad(c, "bad_times", "time span: from < to")
			return nil, nil, false
		}
	case models.TimeAny, "":
		in.TimeMode, times = models.TimeAny, []string{}
	default:
		bad(c, "bad_time_mode", "time_mode must be exact|span|any")
		return nil, nil, false
	}
	duration, ok := prepDuration(c, in, r, times)
	if !ok {
		return nil, nil, false
	}
	rawTimes, _ := json.Marshal(times)
	// Кто делает — один человек из дома
	var n int64
	h.db.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ? AND status = ?",
		in.AssignedToUserID, orgID, models.MembershipActive).Count(&n)
	if in.AssignedToUserID == 0 || n == 0 {
		bad(c, "bad_assignee", "assigned_to_user_id: a member of this home")
		return nil, nil, false
	}
	if !checkTaskRefs(c, h.db, orgID, in.TaskCategoryID, nil) {
		return nil, nil, false
	}
	forKid, feedMode, feedFrom, ok := h.feeding(c, in, r)
	if !ok {
		return nil, nil, false
	}
	// Еда: блюда 1..5 с типом и порциями
	var dishes []models.RoutineDish
	if in.Kind == models.RoutineFood {
		if len(in.Dishes) < 1 || len(in.Dishes) > models.MaxRoutineDishes {
			bad(c, "bad_dishes", "a meal has 1..5 dishes")
			return nil, nil, false
		}
		for i, d := range in.Dishes {
			if d.DishTypeID == 0 && d.DishTypes != nil && len(*d.DishTypes) > 0 {
				d.DishTypeID = (*d.DishTypes)[0]
			}
			// Это блюдо сейчас (номер и тип те же): старое приложение округляет ½ (ServingsIn) и не знает dish_types.
			var cur models.RoutineDish
			for _, old := range r.Dishes {
				if old.Position == i+1 && old.DishTypeID == d.DishTypeID {
					cur = old
				}
			}
			sv, given := d.Resolve(cur.Servings)
			if !given && sv == 0 && forKid {
				sv = 1 // детская порция — ½
			}
			if !models.ValidServings(sv) {
				bad(c, "bad_servings", "servings must be 0.5..20")
				return nil, nil, false
			}
			extra := cur.ExtraDishTypes
			if d.DishTypes != nil {
				extra = nil
				for _, id := range *d.DishTypes {
					if id != d.DishTypeID && !slices.Contains(extra, id) {
						extra = append(extra, id)
					}
				}
			}
			types := models.RoutineDish{DishTypeID: d.DishTypeID, ExtraDishTypes: extra}.DishTypes()
			if len(types) > models.MaxDishTypes {
				bad(c, "bad_dish_types", "up to 5 dish types for a dish")
				return nil, nil, false
			}
			h.db.Model(&models.DishType{}).Where("id IN ? AND organization_id = ?", types, orgID).Count(&n)
			if int(n) != len(types) {
				bad(c, "bad_dish_type", "unknown dish_type_id")
				return nil, nil, false
			}
			dishes = append(dishes, models.RoutineDish{Position: i + 1, DishTypeID: d.DishTypeID, Servings: sv, ExtraDishTypes: extra})
		}
	}
	if in.Kind == models.RoutinePrep && len(in.Dishes) > 0 {
		bad(c, "bad_dishes", "a prep day has no dishes: its cooks are added to the day")
		return nil, nil, false
	}
	// Что входит
	var items []models.RoutineChecklistItem
	if in.Kind != models.RoutineFood {
		if len(in.Checklist) > 15 {
			bad(c, "bad_checklist", "up to 15 items")
			return nil, nil, false
		}
		for _, t := range in.Checklist {
			t = strings.TrimSpace(t)
			if t == "" {
				continue
			}
			if utf8.RuneCountInString(t) > 80 {
				bad(c, "bad_checklist", "item up to 80 characters")
				return nil, nil, false
			}
			items = append(items, models.RoutineChecklistItem{Position: len(items) + 1, Text: t})
		}
	}
	groups, ok := dayGroups(c, in, r, times, len(dishes))
	if !ok {
		return nil, nil, false
	}
	r.DayGroups = groups
	repeatChanged := r.RepeatKind != in.RepeatKind || r.EveryN != max(1, in.EveryN) || !r.StartDate.Equal(start)
	r.Kind, r.Title, r.Description, r.TaskCategoryID, r.Priority = in.Kind, title, desc, in.TaskCategoryID, prio
	r.RepeatKind, r.StartDate = in.RepeatKind, start
	if repeatChanged || r.AnchorDate.IsZero() {
		r.AnchorDate = start
	}
	r.TimeMode, r.Times = in.TimeMode, string(rawTimes)
	if r.ID != 0 && r.AssignedToUserID != in.AssignedToUserID {
		r.AssigneeKey, r.AssigneeLabel = "", "" // задачу отдали другому — метка онбординга («няня») больше не про неё
	}
	r.AssignedToUserID = in.AssignedToUserID
	r.ForKid, r.FeedMode, r.FeedFromRoutineID = forKid, feedMode, feedFrom
	r.DurationMin = duration
	if in.Active != nil {
		r.Active = *in.Active
	}
	return dishes, items, true
}

// prepDuration — длительность дня заготовки: от MinPrepMin до MaxPrepMin минут; нет поля — прежняя, 0 — час. Время — одно
// (или «когда удобно»): день заготовки — одна сессия. У других видов длительности нет.
func prepDuration(c *gin.Context, in routineInput, r *models.Routine, times []string) (int, bool) {
	if in.Kind != models.RoutinePrep {
		return 0, true
	}
	if in.TimeMode == models.TimeSpan || len(times) > 1 {
		bad(c, "bad_times", "a prep day has one start time")
		return 0, false
	}
	n := r.DurationMin
	if in.DurationMin != nil {
		n = *in.DurationMin
	}
	if n == 0 {
		n = models.DefaultPrepMin
	}
	if n < models.MinPrepMin || n > models.MaxPrepMin {
		bad(c, "bad_duration", fmt.Sprintf("duration_min must be %d..%d", models.MinPrepMin, models.MaxPrepMin))
		return 0, false
	}
	return n, true
}

// feeding — «для малыша» и «как кормим». Только у еды; нет полей (старое приложение) — прежние. Часть другой еды —
// еда этого дома, не она сама и не сама часть другой (без цепочек, см. dropFeedLinks).
func (h *AdminHandler) feeding(c *gin.Context, in routineInput, r *models.Routine) (bool, string, *uint, bool) {
	if in.Kind != models.RoutineFood {
		if in.ForKid != nil && *in.ForKid || in.FeedMode != nil && *in.FeedMode != "" && *in.FeedMode != models.FeedCook {
			bad(c, "bad_feed", "for_kid and feed_mode are for meals only")
			return false, "", nil, false
		}
		return false, models.FeedCook, nil, true
	}
	forKid := r.ForKid
	if in.ForKid != nil {
		forKid = *in.ForKid
	}
	if in.FeedMode == nil {
		mode := r.FeedMode
		if mode == "" {
			mode = models.FeedCook
		}
		return forKid, mode, r.FeedFromRoutineID, true
	}
	mode := *in.FeedMode
	if mode == "" {
		mode = models.FeedCook
	}
	if !models.ValidFeedMode(mode) {
		bad(c, "bad_feed_mode", "feed_mode must be cook|stock|from_meal|nocook")
		return false, "", nil, false
	}
	if mode != models.FeedFromMeal {
		return forKid, mode, nil, true
	}
	var n int64
	if in.FeedFromRoutineID != nil && (r.ID == 0 || *in.FeedFromRoutineID != r.ID) {
		h.db.Model(&models.Routine{}).Where("id = ? AND organization_id = ? AND kind = ? AND feed_mode <> ?",
			*in.FeedFromRoutineID, h.orgID(c), models.RoutineFood, models.FeedFromMeal).Count(&n)
	}
	if n == 0 {
		bad(c, "bad_feed_from", "feed_from_routine_id: another meal of this home")
		return false, "", nil, false
	}
	from := *in.FeedFromRoutineID
	return forKid, mode, &from, true
}

// dropFeedLinks — еда, которую кормили частью r, снова готовится сама: r удалили, она больше не еда или сама стала
// частью другой еды (иначе ссылка на неё не прошла бы проверку feeding при следующей правке).
func dropFeedLinks(tx *gorm.DB, r models.Routine) error {
	return tx.Model(&models.Routine{}).Where("organization_id = ? AND feed_from_routine_id = ?", r.OrganizationID, r.ID).
		Updates(map[string]any{"feed_mode": models.FeedCook, "feed_from_routine_id": nil}).Error
}

// maxDayGroups — «других дней» у задачи не больше, чем дней в неделе без обычных.
const maxDayGroups = 6

// dayGroups проверяет «другие дни». Пришли — должны быть верными; не пришли — берём прежние и убираем то,
// что после правки не подходит: дни, которых нет в задаче, время другого вида, порции лишних блюд.
func dayGroups(c *gin.Context, in routineInput, r *models.Routine, times []string, dishes int) ([]models.DayGroup, bool) {
	if in.RepeatKind != models.RepeatWeekdays {
		return nil, true
	}
	days := map[int]bool{}
	for _, d := range in.Weekdays {
		days[d] = true
	}
	validTimes := func(ts []string) bool {
		for _, t := range ts {
			if !hhmm.MatchString(t) {
				return false
			}
		}
		switch in.TimeMode {
		case models.TimeExact:
			return len(ts) >= 1 && len(ts) <= 6
		case models.TimeSpan:
			return len(ts) == 2 && ts[0] < ts[1]
		}
		return len(ts) == 0
	}
	if in.DayGroups == nil {
		var out []models.DayGroup
		for _, g := range r.DayGroups {
			var wd []int
			for _, d := range g.Weekdays {
				if days[d] {
					wd = append(wd, d)
				}
			}
			if len(wd) == 0 {
				continue
			}
			g.Weekdays = wd
			if !validTimes(g.Times) {
				g.Times = append([]string{}, times...)
			}
			if in.Kind != models.RoutineFood {
				g.Servings = nil
			} else if len(g.Servings) > dishes {
				g.Servings = g.Servings[:dishes]
			}
			out = append(out, g)
		}
		return out, true
	}
	if len(*in.DayGroups) > maxDayGroups {
		bad(c, "bad_day_groups", "up to 6 day groups")
		return nil, false
	}
	taken := map[int]bool{}
	out := []models.DayGroup{}
	for _, g := range *in.DayGroups {
		g.KeepHalves(r.DayGroups)
		var wd []int
		for _, d := range g.Weekdays {
			if !days[d] || taken[d] {
				bad(c, "bad_day_groups", "day_groups: weekdays of the routine, each day in one group")
				return nil, false
			}
			taken[d] = true
			wd = append(wd, d)
		}
		if len(wd) == 0 {
			bad(c, "bad_day_groups", "day_groups: each group needs a weekday")
			return nil, false
		}
		sort.Ints(wd)
		ts := []string{}
		for _, t := range g.Times {
			if t = strings.TrimSpace(t); t != "" {
				ts = append(ts, t)
			}
		}
		if in.TimeMode == models.TimeExact {
			sort.Strings(ts)
		}
		if in.TimeMode == models.TimeAny || in.TimeMode == "" {
			ts = []string{}
		}
		if !validTimes(ts) {
			bad(c, "bad_day_groups", "day_groups: times like the routine's time_mode")
			return nil, false
		}
		var sv []models.Halves
		if in.Kind == models.RoutineFood {
			if len(g.Servings) != dishes {
				bad(c, "bad_day_groups", "day_groups: servings for each dish")
				return nil, false
			}
			for _, n := range g.Servings {
				if !models.ValidServings(n) {
					bad(c, "bad_servings", "servings must be 0.5..20")
					return nil, false
				}
			}
			sv = g.Servings
		}
		out = append(out, models.DayGroup{Weekdays: wd, Times: ts, Servings: sv})
	}
	return out, true
}

func (h *AdminHandler) loadRoutine(c *gin.Context) (*models.Routine, bool) {
	var r models.Routine
	if err := h.orgDB(c).Preload("Dishes", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).
		Preload("Checklist", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).
		First(&r, middleware.ID(c, "id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Routine not found"})
		return nil, false
	}
	return &r, true
}

// refreshRoutine — после правки: будущие невыполненные задачи — заново по новым правилам. db несёт, кто правит
// (журнал рецептов). Рецепты при этом не выбираются заново: пересобранная задача берёт те же (RT-68, routines/keep.go).
// actor — кто правил (ему о его правке не пишем).
func (h *AdminHandler) refreshRoutine(db *gorm.DB, orgID, routineID, actor uint) {
	// Еда на два раза, которой по новым правилам в этот день нет (пауза, другие дни), — партия отменяется. Сменилось
	// только время — партия держится, еда переезжает на новое время, владелице уведомление (PRD автоплана 6.6).
	var r models.Routine
	var moved []routines.HeldTask
	if db.First(&r, routineID).Error == nil {
		for _, t := range routines.Held(db, orgID, routineID) {
			if r.Active && routines.DueOn(db, r, t.Date) && !routines.Stands(db, r, t.Date, t.Time) {
				moved = append(moved, t)
			}
		}
		// Правка уже сохранена; не отменилось — эти дни останутся как были (ClearFuture их не трогает).
		if err := batches.CancelRoutine(db, orgID, routineID, func(t models.ScheduleTask, date time.Time) bool {
			return !r.Active || !routines.DueOn(db, r, date)
		}); err != nil {
			log.Printf("batches: routine %d: %v", routineID, err)
		}
	}
	routines.DropStash(db, routineID)
	var active int64
	if db.Model(&models.Routine{}).Where("id = ? AND active = ?", routineID, true).Count(&active); active == 0 {
		_ = routines.Unpin(db, orgID, routineID, false) // пауза: поставленные руками дни тоже уходят
	}
	_ = routines.ClearFuture(db, orgID, routineID)
	shopping.EnsureDays(db, orgID)
	routines.Handover(db, orgID)
	if len(moved) > 0 {
		batches.SyncNow(db, orgID) // «готово к» — по новому времени
		var now models.ScheduleTask
		if db.Select("id", "time", "schedule_id").First(&now, moved[0].ID).Error == nil && now.Time != moved[0].Time {
			notify.MealTimeKept(db, orgID, actor, r.Title, models.LangStr(r.Lang), now.Time, now.ID, len(moved))
		}
	}
}

// routineText — текст регулярной задачи, который пишут люди: название, комментарий, «Что входит».
func routineText(r models.Routine, items []models.RoutineChecklistItem) string {
	parts := []string{r.Title, r.Description}
	for _, it := range items {
		parts = append(parts, it.Text)
	}
	return strings.Join(parts, "\x00")
}

func saveParts(tx *gorm.DB, id uint, dishes []models.RoutineDish, items []models.RoutineChecklistItem) error {
	if err := tx.Where("routine_id = ?", id).Delete(&models.RoutineDish{}).Error; err != nil {
		return err
	}
	if err := tx.Where("routine_id = ?", id).Delete(&models.RoutineChecklistItem{}).Error; err != nil {
		return err
	}
	for i := range dishes {
		dishes[i].ID, dishes[i].RoutineID = 0, id
		if err := tx.Create(&dishes[i]).Error; err != nil {
			return err
		}
	}
	for i := range items {
		items[i].ID, items[i].RoutineID = 0, id
		if err := tx.Create(&items[i]).Error; err != nil {
			return err
		}
	}
	return nil
}

// GET /admin/api/routines
func (h *AdminHandler) GetRoutines(c *gin.Context) {
	list := []models.Routine{}
	if err := h.orgDB(c).Preload("Dishes", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).
		Preload("Checklist", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).
		Order("id").Find(&list).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, list)
}

// GET /admin/api/routines/:id
func (h *AdminHandler) GetRoutine(c *gin.Context) {
	if r, ok := h.loadRoutine(c); ok {
		c.JSON(http.StatusOK, r)
	}
}

// POST /admin/api/routines
func (h *AdminHandler) CreateRoutine(c *gin.Context) {
	var in routineInput
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_json", err.Error())
		return
	}
	r := models.Routine{Active: true}
	dishes, items, ok := h.buildRoutine(c, in, &r)
	if !ok {
		return
	}
	r.OrganizationID = h.orgID(c)
	r.CreatedBy = middleware.MustMembership(c).UserID
	r.Lang = models.AuthorLang(h.db, r.CreatedBy)
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Omit("Dishes", "Checklist").Create(&r).Error; err != nil {
			return err
		}
		return saveParts(tx, r.ID, dishes, items)
	})
	if err != nil {
		serverError(c, err)
		return
	}
	routines.EnsureDays(h.rdb(c, recipelog.CauseRoutineCreate), r.OrganizationID, routines.Days)
	c.Params = append(c.Params, gin.Param{Key: "id", Value: strconv.FormatUint(uint64(r.ID), 10)})
	if out, ok := h.loadRoutine(c); ok {
		c.JSON(http.StatusCreated, out)
	}
}

// PUT /admin/api/routines/:id
func (h *AdminHandler) UpdateRoutine(c *gin.Context) {
	r, ok := h.loadRoutine(c)
	if !ok {
		return
	}
	var in routineInput
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_json", err.Error())
		return
	}
	was := r.AssignedToUserID
	wasText := routineText(*r, r.Checklist)
	dishes, items, ok := h.buildRoutine(c, in, r)
	if !ok {
		return
	}
	if routineText(*r, items) != wasText { // текст написан заново — на языке правящего; задачи дней возьмут его при пересборке
		r.Lang = models.AuthorLang(h.db, currentUserID(c))
	}
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Omit("Dishes", "Checklist").Save(r).Error; err != nil {
			return err
		}
		if r.Kind != models.RoutineFood || r.FeedMode == models.FeedFromMeal {
			if err := dropFeedLinks(tx, *r); err != nil {
				return err
			}
		}
		return saveParts(tx, r.ID, dishes, items)
	})
	if err != nil {
		serverError(c, err)
		return
	}
	if was != r.AssignedToUserID {
		h.db.Model(&models.ScheduleTask{}).Where("routine_id = ? AND completed = ? AND assignee_label <> ''", r.ID, false).
			Update("assignee_label", "")
	}
	h.refreshRoutine(h.rdb(c, recipelog.CauseRoutineEdit), r.OrganizationID, r.ID, currentUserID(c))
	if was != r.AssignedToUserID {
		routines.AssignPinned(h.db, *r, was)
	}
	if out, ok := h.loadRoutine(c); ok {
		c.JSON(http.StatusOK, out)
	}
}

// PATCH /admin/api/routines/:id/active {active} — пауза без удаления.
func (h *AdminHandler) SetRoutineActive(c *gin.Context) {
	r, ok := h.loadRoutine(c)
	if !ok {
		return
	}
	var in struct {
		Active *bool `json:"active"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.Active == nil {
		bad(c, "bad_active", "active is required")
		return
	}
	if err := h.db.Model(&models.Routine{}).Where("id = ?", r.ID).Update("active", *in.Active).Error; err != nil {
		serverError(c, err)
		return
	}
	cause := recipelog.CauseRoutineEdit
	if !*in.Active {
		cause = recipelog.CauseRoutinePause
	}
	h.refreshRoutine(h.rdb(c, cause), r.OrganizationID, r.ID, currentUserID(c))
	r.Active = *in.Active
	c.JSON(http.StatusOK, r)
}

// DELETE /admin/api/routines/:id — будущие невыполненные задачи тоже; прошлые и сделанные остаются.
func (h *AdminHandler) DeleteRoutine(c *gin.Context) {
	r, ok := h.loadRoutine(c)
	if !ok {
		return
	}
	if err := batches.DropRoutine(h.db, r.OrganizationID, r.ID); err != nil {
		serverError(c, err)
		return
	}
	db := h.rdb(c, recipelog.CauseRoutineDelete)
	_ = routines.ClearFuture(db, r.OrganizationID, r.ID)
	_ = routines.ClearAll(db, r.OrganizationID, r.ID) // и дни, где блюдо заменили руками: регулярной больше нет (QA A10)
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := dropFeedLinks(tx, *r); err != nil {
			return err
		}
		for _, m := range []any{&models.RoutineDish{}, &models.RoutineChecklistItem{}, &models.RoutineSkip{}, &models.RoutineDayDecision{}} {
			if err := tx.Where("routine_id = ?", r.ID).Delete(m).Error; err != nil {
				return err
			}
		}
		return tx.Delete(&models.Routine{}, r.ID).Error
	})
	if err != nil {
		serverError(c, err)
		return
	}
	routines.Handover(db, r.OrganizationID) // обед заменили новым: сегодняшнее блюдо — ему
	c.JSON(http.StatusOK, gin.H{"message": "Routine deleted"})
}

// ── Типы блюд ─────────────────────────────────────────────────────────────────

// GET /admin/api/dish-types
func (h *AdminHandler) GetDishTypes(c *gin.Context) {
	list := []models.DishType{}
	if err := h.orgDB(c).Order("position, id").Find(&list).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, list)
}

type dishTypeInput struct {
	Name string `json:"name"`
	// Только при создании: такой тип уже есть (то же имя или то же обычное слово на другом языке: Snack и
	// «Перекус») — вернуть его вместо 409.
	Reuse bool `json:"reuse"`
}

func dishTypeName(c *gin.Context) (dishTypeInput, bool) {
	var in dishTypeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_json", err.Error())
		return in, false
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 40 {
		bad(c, "bad_name", "name is required, up to 40 characters")
		return in, false
	}
	return in, true
}

// sameDishType — тип дома с тем же именем или тем же обычным словом (models.StandardDishType); nil — нет.
func (h *AdminHandler) sameDishType(orgID uint, name string) *models.DishType {
	var list []models.DishType
	h.db.Where("organization_id = ?", orgID).Order("position, id").Find(&list)
	std := models.StandardDishType(name)
	for i, t := range list {
		if strings.EqualFold(t.Name, name) {
			return &list[i]
		}
	}
	for i, t := range list {
		if std != "" && models.StandardDishType(t.Name) == std {
			return &list[i]
		}
	}
	return nil
}

func (h *AdminHandler) dishTypeTaken(orgID uint, name string, except uint) bool {
	var n int64
	h.db.Model(&models.DishType{}).Where("organization_id = ? AND lower(name) = lower(?) AND id <> ?", orgID, name, except).Count(&n)
	return n > 0
}

// POST /admin/api/dish-types {name}
func (h *AdminHandler) CreateDishType(c *gin.Context) {
	in, ok := dishTypeName(c)
	if !ok {
		return
	}
	name := in.Name
	orgID := h.orgID(c)
	if in.Reuse {
		if t := h.sameDishType(orgID, name); t != nil {
			c.JSON(http.StatusOK, t)
			return
		}
	}
	if h.dishTypeTaken(orgID, name, 0) {
		c.JSON(http.StatusConflict, gin.H{"error": "dish type exists", "code": "dish_type_exists"})
		return
	}
	var maxPos int
	h.db.Model(&models.DishType{}).Where("organization_id = ?", orgID).Select("COALESCE(MAX(position), 0)").Scan(&maxPos)
	t := models.DishType{OrganizationID: orgID, Name: name, Position: maxPos + 1, Lang: models.AuthorLang(h.db, currentUserID(c))}
	if err := h.db.Create(&t).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusCreated, t)
}

// PUT /admin/api/dish-types/:id {name}
func (h *AdminHandler) UpdateDishType(c *gin.Context) {
	var t models.DishType
	if err := h.orgDB(c).First(&t, middleware.ID(c, "id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Dish type not found"})
		return
	}
	in, ok := dishTypeName(c)
	if !ok {
		return
	}
	name := in.Name
	if h.dishTypeTaken(t.OrganizationID, name, t.ID) {
		c.JSON(http.StatusConflict, gin.H{"error": "dish type exists", "code": "dish_type_exists"})
		return
	}
	if name != t.Name { // название написано заново — на языке правящего
		t.Lang = models.AuthorLang(h.db, currentUserID(c))
	}
	t.Name = name
	if err := h.db.Model(&t).Updates(map[string]any{"name": name, "lang": t.Lang}).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, t)
}

// DELETE /admin/api/dish-types/:id — только неиспользуемый тип.
func (h *AdminHandler) DeleteDishType(c *gin.Context) {
	var t models.DishType
	if err := h.orgDB(c).First(&t, middleware.ID(c, "id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Dish type not found"})
		return
	}
	var a, b int64
	h.db.Model(&models.Recipe{}).Where("dish_type_id = ?", t.ID).Count(&a)
	h.db.Model(&models.RoutineDish{}).Where("dish_type_id = ? OR extra_dish_types @> ?::jsonb", t.ID, fmt.Sprintf("[%d]", t.ID)).Count(&b)
	if a+b > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "dish type is used by recipes or routines", "code": "dish_type_in_use"})
		return
	}
	if err := h.db.Delete(&t).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Dish type deleted"})
}

// ── Помощник отдыхает ────────────────────────────────────────────────────────

type dayOffItem struct {
	RoutineID  uint     `json:"routine_id"`
	Title      string   `json:"title"`
	Kind       string   `json:"kind"`
	TimeMode   string   `json:"time_mode"`
	Times      []string `json:"times"`
	AssigneeID uint     `json:"assignee_id"`
	Assignee   string   `json:"assignee"`
	OwnerID    uint     `json:"owner_id"` // кто поставил: «Мне» в выходной исполнителя — это он
	Owner      string   `json:"owner"`
	Reason     string   `json:"reason"`
	Holiday    string   `json:"holiday,omitempty"`
	Action     string   `json:"action"` // me | user | move | skip
	UserID     *uint    `json:"user_id,omitempty"`
	TargetDate string   `json:"target_date,omitempty"`
	CanMove    bool     `json:"can_move"`
	MoveDate   string   `json:"move_date,omitempty"` // ближайший рабочий день исполнителя
	Lang       string   `json:"lang,omitempty"`      // язык Title (models/lang.go); нет — неизвестен
}

type personRef struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

func parseDayParam(c *gin.Context, raw string) (time.Time, bool) {
	d, err := time.Parse("2006-01-02", raw)
	if err != nil {
		bad(c, "bad_date", "date: YYYY-MM-DD")
		return time.Time{}, false
	}
	return clock.Day(d), true
}

// canTake — может ли человек взять задачу в этот день. Выходные есть у помощников;
// тем, кто ведёт дом, и модераторам можно передать всегда.
func canTake(db *gorm.DB, m models.Membership, date time.Time) bool {
	return m.Role != models.RoleHelper || calendar.IsWorking(db, m.OrganizationID, m.UserID, date)
}

// GET /admin/api/routines/day-off?date= — регулярные задачи отдыхающих в этот день и кому их можно передать.
func (h *AdminHandler) GetRoutinesDayOff(c *gin.Context) {
	date, ok := parseDayParam(c, c.Query("date"))
	if !ok {
		return
	}
	orgID := h.orgID(c)
	pushTaskChanges(h.db, orgID, 0, routines.SyncTasks(h.db, orgID, date, date))
	list := []models.Routine{}
	h.db.Where("organization_id = ? AND active = ? AND start_date <= ?", orgID, true, date).Order("id").Find(&list)
	ids := make([]uint, len(list))
	for i, r := range list {
		ids[i] = r.ID
	}
	var decs []models.RoutineDayDecision
	h.db.Where("routine_id IN ? AND date = ?", ids, date).Find(&decs)
	decision := map[uint]models.RoutineDayDecision{}
	for _, d := range decs {
		decision[d.RoutineID] = d
	}
	var skipIDs []uint
	h.db.Model(&models.RoutineSkip{}).Where("routine_id IN ? AND date = ?", ids, date).Pluck("routine_id", &skipIDs)
	removed := map[uint]bool{}
	for _, id := range skipIDs {
		removed[id] = true
	}
	status := map[uint]calendar.DayStatus{}
	next := map[uint]*time.Time{}
	items := []dayOffItem{}
	for _, r := range list {
		dec, decided := decision[r.ID]
		// После переноса «каждые N дней» день по правилу уже не подходит, но решение можно отменить.
		if !routines.DueByRule(r, date) && !(decided && dec.Action == models.DecisionMove) {
			continue
		}
		st, ok := status[r.AssignedToUserID]
		if !ok {
			st, _ = calendar.StatusOn(h.db, orgID, r.AssignedToUserID, date)
			status[r.AssignedToUserID] = st
			if d, ok := routines.NextWorkday(h.db, orgID, r.AssignedToUserID, date); ok {
				next[r.AssignedToUserID] = &d
			}
		}
		if st.Working {
			continue
		}
		owner := routines.Owner(h.db, r)
		it := dayOffItem{RoutineID: r.ID, Title: r.Title, Lang: models.LangStr(r.Lang), Kind: r.Kind, TimeMode: r.TimeMode, Times: r.TimesOn(date),
			AssigneeID: r.AssignedToUserID, Assignee: notify.MemberName(h.db, orgID, r.AssignedToUserID), Reason: st.Reason,
			OwnerID: owner, Owner: notify.MemberName(h.db, orgID, owner),
			Holiday: st.Holiday, Action: models.DecisionMe}
		if it.Times == nil {
			it.Times = []string{}
		}
		// Еду не переносим; в тот день, где задача и так стоит, второй не будет.
		if d := next[r.AssignedToUserID]; d != nil && r.Kind != models.RoutineFood && (decided && dec.Action == models.DecisionMove || !routines.DueByRule(r, *d)) {
			it.CanMove, it.MoveDate = true, d.Format("2006-01-02")
		}
		if removed[r.ID] {
			it.Action = models.DecisionSkip // «Убрать на этот день» — то же «не делаем»
		}
		if decided && dec.Action != models.DecisionTime { // поменяли только время: в выходной — как без решения
			it.Action, it.UserID = dec.Action, dec.UserID
			if dec.TargetDate != nil && dec.Action == models.DecisionMove {
				it.TargetDate = dec.TargetDate.Format("2006-01-02")
			}
		}
		items = append(items, it)
	}
	var ms []models.Membership
	h.db.Where("organization_id = ? AND status = ?", orgID, models.MembershipActive).Order("id").Find(&ms)
	// working — для сборок, которые знают только его: помощники и модераторы по календарю.
	working, people := []personRef{}, []personRef{}
	for _, m := range ms {
		ref := personRef{ID: m.UserID, Name: notify.MemberName(h.db, orgID, m.UserID)}
		if (m.Role == models.RoleHelper || m.Role == models.RoleManager) && calendar.IsWorking(h.db, orgID, m.UserID, date) {
			working = append(working, ref)
		}
		if canTake(h.db, m, date) {
			people = append(people, ref)
		}
	}
	tasks, err := dayOffTasks(h.db, orgID, date)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"date": date.Format("2006-01-02"), "items": items, "tasks": tasks, "working": working, "people": people})
}

// PUT /admin/api/routines/:id/day-decision {date, action, user_id} — что делать в день, когда исполнитель отдыхает.
func (h *AdminHandler) SetRoutineDayDecision(c *gin.Context) {
	r, ok := h.loadRoutine(c)
	if !ok {
		return
	}
	var in struct {
		Date   string `json:"date"`
		Action string `json:"action"`
		UserID *uint  `json:"user_id"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_json", err.Error())
		return
	}
	date, ok := parseDayParam(c, in.Date)
	if !ok {
		return
	}
	orgID := r.OrganizationID
	if date.Before(clock.OrgToday(h.db, orgID)) {
		bad(c, "past_date", "the day has passed")
		return
	}
	var old models.RoutineDayDecision
	hadOld := h.db.Where("routine_id = ? AND date = ?", r.ID, date).First(&old).Error == nil
	wasMoved := hadOld && old.Action == models.DecisionMove && old.TargetDate != nil
	if !routines.DueByRule(*r, date) && !wasMoved {
		bad(c, "not_due", "the routine is not scheduled on this day")
		return
	}
	// День заготовки и в рабочий день можно перенести (и вернуть): «Не делать» → «Перенести на завтра».
	working := calendar.IsWorking(h.db, orgID, r.AssignedToUserID, date)
	prep := r.Kind == models.RoutinePrep
	if working && !(prep && (in.Action == models.DecisionMove || in.Action == models.DecisionMe && wasMoved)) {
		bad(c, "assignee_works", "the assignee works on this day")
		return
	}
	// Перенесли и уже сделали — решать нечего.
	if wasMoved {
		var done int64
		h.db.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
			Where("schedule_tasks.routine_id = ? AND schedule_tasks.completed = true AND ds.date = ?", r.ID, *old.TargetDate).Count(&done)
		if done > 0 {
			bad(c, "already_done", "the moved task is already done")
			return
		}
	}
	dec := models.RoutineDayDecision{RoutineID: r.ID, Date: date, Action: in.Action,
		DecidedBy: middleware.MustMembership(c).UserID}
	if hadOld && !wasMoved && in.Action != models.DecisionMove {
		dec.TargetTime = old.TargetTime // время, выбранное на этот день, решение не отменяет
	}
	switch in.Action {
	case models.DecisionMe, models.DecisionSkip:
	case models.DecisionUser:
		if in.UserID == nil {
			bad(c, "bad_user", "user_id is required")
			return
		}
		var m models.Membership
		if h.db.Where("user_id = ? AND organization_id = ? AND status = ?", *in.UserID, orgID, models.MembershipActive).
			First(&m).Error != nil || !canTake(h.db, m, date) {
			bad(c, "bad_user", "the person is not in this home or does not work on this day")
			return
		}
		if *in.UserID == routines.Owner(h.db, *r) {
			in.Action, dec.Action = models.DecisionMe, models.DecisionMe // тот, кто поставил, — это «мне»
			break
		}
		dec.UserID = in.UserID
	case models.DecisionMove:
		if r.Kind == models.RoutineFood {
			bad(c, "cannot_move_meal", "meals are not moved to another day")
			return
		}
		t, ok := routines.NextWorkday(h.db, orgID, r.AssignedToUserID, date)
		if !ok {
			bad(c, "no_workday", "no working day in the next two weeks")
			return
		}
		if wasMoved && day10(*old.TargetDate) == day10(t) {
			c.JSON(http.StatusOK, gin.H{"routine_id": r.ID, "date": day10(date), "action": old.Action, "target_date": old.TargetDate})
			return
		}
		if routines.DueByRule(*r, t) {
			bad(c, "already_there", "the routine is already scheduled on that day")
			return
		}
		dec.TargetDate = &t
	default:
		bad(c, "bad_action", "action must be me|user|move|skip")
		return
	}
	everyN := r.RepeatKind == models.RepeatEveryN
	stays := in.Action == models.DecisionMe || in.Action == models.DecisionUser
	anchorMoved := false
	// Дни, которые решение пересобирает: сам день, куда переносим и откуда снимаем прежний перенос.
	days := []time.Time{date}
	for _, d := range []*time.Time{dec.TargetDate, old.TargetDate} {
		if d != nil {
			days = append(days, *d)
		}
	}
	db := h.rdb(c, recipelog.CauseDayOff)
	// Всё решение — одна транзакция: не прошёл любой шаг — не сохранилось ничего, и ответ 500.
	var moved []uint // задачи дня заготовки, ушедшие в слепок: их готовки переезжают за ней
	var missed bool  // день заготовки в неделе утверждённого плана: готовки ждут ответа «перенести или пересобрать»
	var moveTo string
	err := db.Transaction(func(tx *gorm.DB) error {
		// День заготовки: готовки и части меняет один запрос за раз — замок партий раньше замков дней.
		if prep {
			if err := batches.Lock(tx, orgID); err != nil {
				return err
			}
		}
		// «Не делать» — до слепка задачи: вернётся она уже со своим блюдом, а партия «на два раза» отменена.
		// Не отменилась — нет и решения: иначе в слепке осталось бы чужое блюдо.
		// В неделе утверждённого плана день заготовки «Не делать» готовки не отменяет: план спросит владелицу (С5).
		if in.Action == models.DecisionSkip && prep {
			var err error
			if moveTo, missed, err = plans.PrepMissed(tx, orgID, r.ID, date); err != nil {
				return err
			}
		}
		if in.Action == models.DecisionSkip && !missed {
			if err := batches.CancelRoutine(tx, orgID, r.ID, func(_ models.ScheduleTask, d time.Time) bool { return d.Equal(date) }); err != nil {
				return err
			}
		}
		// «Не делать» передумали на «Перенести»: ждавшие готовки едут за днём.
		if prep && hadOld && old.Action == models.DecisionSkip && in.Action == models.DecisionMove {
			moved = append(moved, routines.StashedTaskIDs(old.Kept)...)
		}
		// Дни — по порядку дат: два решения с теми же днями не ждут друг друга по кругу.
		locks := append([]time.Time(nil), days...)
		sort.Slice(locks, func(i, j int) bool { return locks[i].Before(locks[j]) })
		for _, d := range locks {
			if err := routines.LockDay(tx, orgID, d); err != nil {
				return err
			}
		}
		if hadOld {
			dec.Kept, dec.PrevAnchor = old.Kept, nil
			if err := tx.Delete(&old).Error; err != nil {
				return err
			}
			if wasMoved {
				// Передумали переносить: копия в новом дне уходит, отсчёт «каждые N дней» — прежний.
				kept, err := routines.Stash(tx, r.ID, *old.TargetDate)
				if err != nil {
					return err
				}
				moved = append(moved, routines.StashedTaskIDs(kept)...)
				if everyN && old.PrevAnchor != nil && day10(r.AnchorDate) == day10(*old.TargetDate) {
					anchorMoved = true
					r.AnchorDate = *old.PrevAnchor
					if err := tx.Model(&models.Routine{}).Where("id = ?", r.ID).Update("anchor_date", r.AnchorDate).Error; err != nil {
						return err
					}
				}
			}
		}
		if !stays {
			kept, err := routines.Stash(tx, r.ID, date)
			if err != nil {
				return err
			}
			if kept != "" {
				dec.Kept = kept
			}
			moved = append(moved, routines.StashedTaskIDs(kept)...)
		}
		// «Каждые N дней»: после переноса следующий раз считается от нового дня.
		if in.Action == models.DecisionMove && everyN {
			prev := r.AnchorDate
			dec.PrevAnchor, anchorMoved = &prev, true
			if err := tx.Model(&models.Routine{}).Where("id = ?", r.ID).Update("anchor_date", *dec.TargetDate).Error; err != nil {
				return err
			}
		}
		if stays {
			// «Убрали на этот день» и передумали — снова в дне.
			if err := tx.Where("routine_id = ? AND date = ?", r.ID, date).Delete(&models.RoutineSkip{}).Error; err != nil {
				return err
			}
		}
		if in.Action == models.DecisionMe && dec.TargetTime != "" {
			dec.Action = models.DecisionTime
		}
		if dec.Action != models.DecisionMe {
			if err := tx.Create(&dec).Error; err != nil {
				return err
			}
		}
		if anchorMoved {
			// Следующие дни собираем заново; сам день решения — нет: там та же задача (или её слепок).
			if err := routines.ClearAfter(tx, r.ID, date); err != nil {
				return err
			}
		}
		if stays {
			// Слепок не вернулся (своя точка сохранения — транзакция цела) — день соберётся из регулярной заново.
			if err := routines.Unstash(tx, dec.Kept); err != nil {
				log.Printf("routines: unstash routine %d, %s: %v", r.ID, day10(date), err)
			}
			if prep { // вернулась со временем, которое было до решения: оно могло смениться
				if err := routines.FixPrepTime(tx, *r, date); err != nil {
					return err
				}
			}
			if dec.ID != 0 && dec.Kept != "" {
				if err := tx.Model(&models.RoutineDayDecision{}).Where("id = ?", dec.ID).Update("kept", "").Error; err != nil {
					return err
				}
			}
		}
		for _, d := range days {
			s, err := models.EnsureDailySchedule(tx, orgID, d, false)
			if err != nil {
				return err
			}
			routines.MaterializeDay(tx, orgID, &s, d)
		}
		if stays {
			who := routines.Owner(tx, *r)
			if working { // вернули перенесённый день заготовки — он снова у исполнителя
				who = r.AssignedToUserID
			}
			if dec.UserID != nil {
				who = *dec.UserID
			}
			if err := routines.AssignDay(tx, r.ID, date, who); err != nil {
				return err
			}
		}
		if prep {
			// Готовки — за днём заготовки: перенесли — в новый день, передумали — обратно. «Не делать» — отменены.
			live := date
			if dec.TargetDate != nil {
				live = *dec.TargetDate
			}
			if in.Action != models.DecisionSkip {
				if err := batches.FollowPrep(tx, orgID, r.ID, moved, live); err != nil {
					return err
				}
			}
			if err := batches.SyncTx(tx, orgID); err != nil {
				return err
			}
			return syncShopping(c, tx, orgID)
		}
		return nil
	})
	if err != nil {
		serverError(c, err)
		return
	}
	// Ближайшие дни — уже после решения: это сборка, а не решение; ошибки сборки пишутся в журнал внутри.
	shopping.EnsureDays(db, orgID)
	if missed {
		plans.NotifyPrepMissed(db, orgID, date, moveTo)
	} else if prep {
		if err := plans.PrepReturned(db, orgID, r.ID, date); err != nil { // решили сами — вопрос снят
			log.Printf("plans: prep %s routine %d: %v", day10(date), r.ID, err)
		}
	}
	c.JSON(http.StatusOK, gin.H{"routine_id": r.ID, "date": day10(date), "action": in.Action,
		"user_id": dec.UserID, "target_date": dec.TargetDate})
}

func day10(t time.Time) string { return t.Format("2006-01-02") }

// ── «Что входит» в задаче дня ────────────────────────────────────────────────

// POST /helper/api/tasks/:id/checklist/:index {done} — отметить пункт. Исполнитель или тот, кто ведёт расписание.
func (h *HelperHandler) SetChecklistItem(c *gin.Context) {
	var task models.ScheduleTask
	if err := h.orgDB(c).First(&task, middleware.ID(c, "id")).Error; err != nil || hiddenFromMember(c, &task) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}
	idx, err := strconv.Atoi(c.Param("index"))
	var items []models.ChecklistEntry
	if task.Checklist != "" {
		_ = json.Unmarshal([]byte(task.Checklist), &items)
	}
	if err != nil || idx < 0 || idx >= len(items) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Checklist item not found"})
		return
	}
	var in struct {
		Done *bool `json:"done"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.Done == nil {
		bad(c, "bad_done", "done is required")
		return
	}
	items[idx].Done = *in.Done
	raw, _ := json.Marshal(items)
	if err := h.db.Model(&models.ScheduleTask{}).Where("id = ?", task.ID).Update("checklist", string(raw)).Error; err != nil {
		serverError(c, err)
		return
	}
	task.Checklist = string(raw)
	c.JSON(http.StatusOK, task)
}
