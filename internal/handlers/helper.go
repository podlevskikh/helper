package handlers

import (
	"net/http"
	"strconv"
	"time"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/photostore"
	"podlevskikh/awesomeProject/internal/routines"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type HelperHandler struct {
	db *gorm.DB
	// Photos — бакет фото рецептов (см. AdminHandler.Photos).
	Photos photostore.Store
}

func NewHelperHandler(db *gorm.DB) *HelperHandler {
	return &HelperHandler{db: db}
}

// orgDB возвращает DB-сессию, скоупленную по organization_id из контекста.
func (h *HelperHandler) orgDB(c *gin.Context) *gorm.DB {
	m := middleware.MustMembership(c)
	return h.db.Where("organization_id = ?", m.OrganizationID)
}

// orgID извлекает OrganizationID из контекста.
func (h *HelperHandler) orgID(c *gin.Context) uint {
	return middleware.MustMembership(c).OrganizationID
}

// taskPreload возвращает функцию Preload для задач с фильтром по assigned_to_user_id.
// Хелпер видит только свои задачи + неназначенные; owner/admin/manager — все.
func (h *HelperHandler) taskPreload(c *gin.Context) func(*gorm.DB) *gorm.DB {
	m := middleware.MustMembership(c)
	userID, _ := c.Get("user_id")
	uid, _ := userID.(uint)

	return func(db *gorm.DB) *gorm.DB {
		q := db.Preload("Recipe").Preload("Recipes").Preload("Zone").Preload("Zones").Preload("TaskCategory")
		if m.Role == models.RoleHelper {
			q = q.Where("assigned_to_user_id IS NULL OR assigned_to_user_id = ?", uid)
		}
		return q
	}
}

// mergeChildcareTasks ensures all ChildcareSchedule entries for `date` have a
// corresponding ScheduleTask in the given schedule. Missing tasks are created in
// the DB and appended to schedule.Tasks.  `date` is the local calendar date.
func (h *HelperHandler) mergeChildcareTasks(c *gin.Context, schedule *models.DailySchedule, date time.Time) {
	utcDate := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.UTC)
	nextDay := utcDate.AddDate(0, 0, 1)

	var ccList []models.ChildcareSchedule
	if err := h.orgDB(c).Where("date >= ? AND date < ?", utcDate, nextDay).Find(&ccList).Error; err != nil {
		return
	}

	// Build set of existing childcare task start times so we don't duplicate.
	existing := make(map[string]bool)
	for _, t := range schedule.Tasks {
		if t.TaskType == "childcare" {
			existing[t.Time] = true
		}
	}

	for _, cc := range ccList {
		if existing[cc.StartTime] {
			continue
		}
		task := models.ScheduleTask{
			OrganizationID: h.orgID(c),
			ScheduleID:     schedule.ID,
			TaskType:       "childcare",
			Time:           cc.StartTime,
			EndTime:        cc.EndTime,
			Duration:       childcareDuration(cc.StartTime, cc.EndTime),
			Title:          "Childcare",
			Description:    cc.Notes,
			Completed:      false,
		}
		if err := h.db.Create(&task).Error; err == nil {
			schedule.Tasks = append(schedule.Tasks, task)
		}
	}
}

// isPast — день уже прошёл: задачи задним числом не собираем, показываем только то, что было.
// Сутки запаса — телефон может быть западнее дома, и у него «вчера» по дому ещё сегодня.
func (h *HelperHandler) isPast(c *gin.Context, date time.Time) bool {
	return date.Before(clock.OrgToday(h.db, h.orgID(c)).AddDate(0, 0, -1))
}

// withRecurring добавляет в день повторяющиеся и регулярные задачи («Ритм дома») и, если что-то
// создано, перечитывает задачи дня (с категориями и фильтром помощника).
func (h *HelperHandler) withRecurring(c *gin.Context, schedule *models.DailySchedule, date time.Time) {
	if h.isPast(c, date) {
		return
	}
	a := materializeRecurring(h.db, h.orgID(c), schedule, date)
	b := routines.MaterializeDay(h.db, h.orgID(c), schedule, date)
	// Выходной могли узнать позже, чем поставили разовую (загрузились праздники).
	moved := routines.SyncTasks(h.db, h.orgID(c), date, date)
	pushTaskChanges(h.db, h.orgID(c), 0, moved)
	if !a && !b && len(moved) == 0 {
		return
	}
	var tasks []models.ScheduleTask
	if err := h.taskPreload(c)(h.db.Where("schedule_id = ?", schedule.ID)).Find(&tasks).Error; err == nil {
		schedule.Tasks = tasks
	}
}

// myDayOff — если помощник в этот день отдыхает, почему (выходной, праздник, отпуск, отгул).
// Для нанимателя и для рабочего дня — nil.
func (h *HelperHandler) myDayOff(c *gin.Context, date time.Time) *calendar.DayStatus {
	m := middleware.MustMembership(c)
	if m.Role != models.RoleHelper {
		return nil
	}
	s, err := calendar.StatusOn(h.db, m.OrganizationID, m.UserID, date)
	if err != nil || s.Working {
		return nil
	}
	s.Note, s.NoteLang = "", "" // «Заметка для себя» — для тех, кто ведёт дом
	return &s
}

type scheduleResponse struct {
	models.DailySchedule
	DayOff *calendar.DayStatus `json:"day_off,omitempty"`
}

// respondSchedule отдаёт день. В выходной помощника регулярные задачи и задачи «для всех»
// ему не показываем — остаются только разовые задачи, поставленные лично на него.
func (h *HelperHandler) respondSchedule(c *gin.Context, schedule models.DailySchedule, date time.Time) {
	off := h.myDayOff(c, date)
	if off != nil {
		uid := middleware.MustMembership(c).UserID
		kept := make([]models.ScheduleTask, 0)
		for _, t := range schedule.Tasks {
			if t.TaskType == "custom" && t.RecurringTaskID == nil && t.RoutineID == nil && t.AssignedToUserID != nil && *t.AssignedToUserID == uid {
				kept = append(kept, t)
			}
		}
		schedule.Tasks = kept
	}
	schedule.Tasks = models.DropEmptyPrep(h.db, schedule.Tasks)
	models.FillMealInfo(h.db, schedule.Tasks)
	fillUsual(h.db, schedule.OrganizationID, schedule.Tasks)
	c.JSON(http.StatusOK, scheduleResponse{DailySchedule: schedule, DayOff: off})
}

// fillUsual — у задач «Ритма дома», которые сегодня делает другой, — чьи они обычно.
func fillUsual(db *gorm.DB, orgID uint, tasks []models.ScheduleTask) {
	ids := []uint{}
	any := false
	for i := range tasks {
		if tasks[i].RoutineID != nil && tasks[i].AssignedToUserID != nil {
			ids = append(ids, *tasks[i].RoutineID)
		}
		any = any || tasks[i].RestFromUserID != nil
	}
	if len(ids) == 0 && !any {
		return
	}
	var list []models.Routine
	if len(ids) > 0 {
		db.Select("id", "assigned_to_user_id").Where("organization_id = ? AND id IN ?", orgID, ids).Find(&list)
	}
	who := map[uint]uint{}
	for _, r := range list {
		who[r.ID] = r.AssignedToUserID
	}
	names := map[uint]string{}
	for i := range tasks {
		t := &tasks[i]
		if t.AssignedToUserID == nil || (t.RoutineID == nil && t.RestFromUserID == nil) {
			continue
		}
		var uid uint
		if t.RoutineID != nil {
			uid = who[*t.RoutineID]
		} else {
			uid = *t.RestFromUserID
		}
		if uid == 0 || uid == *t.AssignedToUserID {
			continue
		}
		if _, ok := names[uid]; !ok {
			names[uid] = notify.MemberName(db, orgID, uid)
		}
		t.UsualUserID, t.UsualName = uid, names[uid]
	}
}

// childcareDuration returns duration in minutes between two "HH:MM" strings.
func childcareDuration(startTime, endTime string) int {
	start, _ := time.Parse("15:04", startTime)
	end, _ := time.Parse("15:04", endTime)
	return int(end.Sub(start).Minutes())
}

// GetTodaySchedule returns today's schedule with all tasks
func (h *HelperHandler) GetTodaySchedule(c *gin.Context) {
	// «Сегодня» — по часовому поясу дома, а не по часам сервера.
	today := clock.OrgToday(h.db, h.orgID(c))
	todayStart := today
	batches.SyncNow(h.db, h.orgID(c))

	var schedule models.DailySchedule
	err := h.orgDB(c).Preload("Tasks", h.taskPreload(c)).
		Where("date = ?", todayStart).First(&schedule).Error

	if err == gorm.ErrRecordNotFound {
		// No generated schedule yet — create a minimal one if childcare entries exist.
		utcDate := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
		var ccCount int64
		h.orgDB(c).Model(&models.ChildcareSchedule{}).
			Where("date >= ? AND date < ?", utcDate, utcDate.AddDate(0, 0, 1)).
			Count(&ccCount)
		if ccCount == 0 && len(recurringFor(h.db, h.orgID(c), today)) == 0 && !routines.HasAny(h.db, h.orgID(c)) {
			c.JSON(http.StatusOK, gin.H{"message": "No schedule for today", "tasks": []models.ScheduleTask{}, "day_off": h.myDayOff(c, today)})
			return
		}
		var createErr error
		if schedule, createErr = models.EnsureDailySchedule(h.db, h.orgID(c), todayStart, false); createErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": createErr.Error()})
			return
		}
		schedule.Tasks = []models.ScheduleTask{}
	} else if err != nil {
		serverError(c, err)
		return
	}

	h.mergeChildcareTasks(c, &schedule, today)
	h.withRecurring(c, &schedule, today)
	h.respondSchedule(c, schedule, today)
}

// GetScheduleByDate returns schedule for a specific date
func (h *HelperHandler) GetScheduleByDate(c *gin.Context) {
	dateStr := c.Param("date") // format: YYYY-MM-DD
	date, err := time.Parse("2006-01-02", dateStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid date format. Use YYYY-MM-DD"})
		return
	}

	if !h.isPast(c, date) {
		batches.SyncNow(h.db, h.orgID(c))
	}
	var schedule models.DailySchedule
	loadErr := h.orgDB(c).Preload("Tasks", h.taskPreload(c)).
		Where("date = ?", date).First(&schedule).Error

	if loadErr == gorm.ErrRecordNotFound {
		// No generated schedule yet — create a minimal one if childcare entries exist.
		utcDate := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.UTC)
		var ccCount int64
		h.orgDB(c).Model(&models.ChildcareSchedule{}).
			Where("date >= ? AND date < ?", utcDate, utcDate.AddDate(0, 0, 1)).
			Count(&ccCount)
		if ccCount == 0 && (h.isPast(c, date) || len(recurringFor(h.db, h.orgID(c), date)) == 0 && !routines.HasAny(h.db, h.orgID(c))) {
			c.JSON(http.StatusOK, gin.H{"message": "No schedule for this date", "tasks": []models.ScheduleTask{}, "day_off": h.myDayOff(c, date)})
			return
		}
		var createErr error
		if schedule, createErr = models.EnsureDailySchedule(h.db, h.orgID(c), date, false); createErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": createErr.Error()})
			return
		}
		schedule.Tasks = []models.ScheduleTask{}
	} else if loadErr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": loadErr.Error()})
		return
	}

	h.mergeChildcareTasks(c, &schedule, date)
	h.withRecurring(c, &schedule, date)
	h.respondSchedule(c, schedule, date)
}

// GetUpcomingSchedules returns schedules for the next N days
func (h *HelperHandler) GetUpcomingSchedules(c *gin.Context) {
	days := 7 // default 7 days
	if daysParam := c.Query("days"); daysParam != "" {
		d, err := strconv.Atoi(daysParam)
		if err != nil || d < 1 || d > 31 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "days must be 1..31"})
			return
		}
		days = d
	}

	// Support custom start date
	var startDate time.Time
	if startDateParam := c.Query("start_date"); startDateParam != "" {
		if parsed, err := time.Parse("2006-01-02", startDateParam); err == nil {
			startDate = time.Date(parsed.Year(), parsed.Month(), parsed.Day(), 0, 0, 0, 0, time.UTC)
		} else {
			startDate = clock.OrgToday(h.db, h.orgID(c))
		}
	} else {
		startDate = clock.OrgToday(h.db, h.orgID(c))
	}

	endDate := startDate.AddDate(0, 0, days)
	batches.SyncNow(h.db, h.orgID(c))

	var schedules []models.DailySchedule
	if err := h.orgDB(c).Preload("Tasks", h.taskPreload(c)).
		Where("date >= ? AND date < ?", startDate, endDate).
		Order("date").Find(&schedules).Error; err != nil {
		serverError(c, err)
		return
	}

	// Merge childcare entries into existing schedules.
	for i := range schedules {
		h.mergeChildcareTasks(c, &schedules[i], schedules[i].Date)
		h.withRecurring(c, &schedules[i], schedules[i].Date)
		schedules[i].Tasks = models.DropEmptyPrep(h.db, schedules[i].Tasks)
		models.FillMealInfo(h.db, schedules[i].Tasks)
	}

	c.JSON(http.StatusOK, schedules)
}

// saveDone пишет только отметку: задачу за это время могли отдать или убрать из дня, вернуть её отметка не должна.
func (h *HelperHandler) saveDone(c *gin.Context, task *models.ScheduleTask) bool {
	res := h.db.Model(&models.ScheduleTask{}).Where("id = ? AND organization_id = ?", task.ID, task.OrganizationID).
		Updates(map[string]any{"completed": task.Completed, "completed_at": task.CompletedAt})
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": res.Error.Error()})
		return false
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return false
	}
	return true
}

// CompleteTask marks a task as completed
func (h *HelperHandler) CompleteTask(c *gin.Context) {
	taskID := middleware.ID(c, "id")

	var task models.ScheduleTask
	if err := h.orgDB(c).First(&task, taskID).Error; err != nil || hiddenFromMember(c, &task) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}

	// Будущее не отметить (онбординг, PRD §4.3): иначе завтрашний завтрак «сделан» сегодня и завтра его нет в «осталось».
	var date time.Time
	if err := h.db.Model(&models.DailySchedule{}).Select("date").Where("id = ?", task.ScheduleID).Scan(&date).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	if !date.IsZero() && clock.Day(date).After(clock.OrgToday(h.db, task.OrganizationID)) {
		c.JSON(http.StatusConflict, gin.H{"error": "the task can be completed on its day", "code": "task_in_future"})
		return
	}

	// Условная запись: отметка в приложении и кнопкой в уведомлении (или два нажатия) одновременно — последствия один раз.
	now := time.Now()
	res := h.db.Model(&models.ScheduleTask{}).Where("id = ? AND organization_id = ? AND completed = ?", task.ID, task.OrganizationID, false).
		Updates(map[string]any{"completed": true, "completed_at": now})
	if res.Error != nil {
		serverError(c, res.Error)
		return
	}
	if res.RowsAffected == 0 { // уже отмечена или за это время убрана из дня
		if err := h.db.Where("organization_id = ?", task.OrganizationID).First(&task, task.ID).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
			return
		}
		batches.SyncNow(h.db, task.OrganizationID)
		c.JSON(http.StatusOK, task)
		return
	}
	task.Completed, task.CompletedAt = true, &now
	h.afterDone(c, &task, func() { recordTaskMark(c, h.db, &task, true, date) }, currentUserID(c))

	c.JSON(http.StatusOK, task)
}

// afterDone — что следует за новой отметкой (в приложении, на сайте и кнопкой в уведомлении — одинаково): вторая часть
// готовки, продукты «дома», журнал отметок (mark), пуш нанимателю о важной и первая отметка дома. c — запрос приложения или сайта; nil — кнопка в уведомлении.
func (h *HelperHandler) afterDone(c *gin.Context, task *models.ScheduleTask, mark func(), actorID uint) {
	batches.SyncNow(h.db, task.OrganizationID) // готовку на два раза отметили: вторая часть лежит
	if task.TaskType == "meal" {
		h.usePantry(task, true)
		baseMealDone(c, h.db, task, actorID) // до mark: первая ли это отметка
	}
	mark()
	notify.TaskCompleted(h.db, actorID, task)
	firstDone(h.db, task.OrganizationID)
}

// UncompleteTask marks a task as not completed
func (h *HelperHandler) UncompleteTask(c *gin.Context) {
	taskID := middleware.ID(c, "id")

	var task models.ScheduleTask
	if err := h.orgDB(c).First(&task, taskID).Error; err != nil || hiddenFromMember(c, &task) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}

	wasDone := task.Completed
	task.Completed = false
	task.CompletedAt = nil
	if !h.saveDone(c, &task) {
		return
	}
	if wasDone {
		recordTaskMark(c, h.db, &task, false, time.Time{})
		h.usePantry(&task, false)
	}
	batches.SyncNow(h.db, task.OrganizationID)

	c.JSON(http.StatusOK, task)
}

// GetRecipeDetails returns full recipe details for a specific recipe
func (h *HelperHandler) GetRecipeDetails(c *gin.Context) {
	recipeID := middleware.ID(c, "id")

	var recipe models.Recipe
	if err := h.orgDB(c).First(&recipe, recipeID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return
	}

	c.JSON(http.StatusOK, oneRecipeWithPhotos(c, h.db, h.Photos, recipe))
}

// Childcare handlers

// GetTodayChildcare returns childcare schedule for today
func (h *HelperHandler) GetTodayChildcare(c *gin.Context) {
	todayStart := clock.OrgToday(h.db, h.orgID(c))
	nextDay := todayStart.AddDate(0, 0, 1)

	var schedules []models.ChildcareSchedule
	if err := h.orgDB(c).Where("date >= ? AND date < ?", todayStart, nextDay).
		Order("start_time").Find(&schedules).Error; err != nil {
		serverError(c, err)
		return
	}

	c.JSON(http.StatusOK, schedules)
}

// SaveTodayChildcare saves or updates childcare schedule for today
func (h *HelperHandler) SaveTodayChildcare(c *gin.Context) {
	var input struct {
		StartTime string `json:"start_time" binding:"required"`
		EndTime   string `json:"end_time" binding:"required"`
		Notes     string `json:"notes"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	todayStart := clock.OrgToday(h.db, h.orgID(c))
	nextDay := todayStart.AddDate(0, 0, 1)

	// Check if there's already a childcare schedule for today
	var existing models.ChildcareSchedule
	err := h.orgDB(c).Where("date >= ? AND date < ?", todayStart, nextDay).First(&existing).Error

	if err == gorm.ErrRecordNotFound {
		// Create new schedule
		schedule := models.ChildcareSchedule{
			OrganizationID: h.orgID(c),
			Date:           todayStart,
			StartTime:      input.StartTime,
			EndTime:        input.EndTime,
			Notes:          input.Notes,
		}

		if err := h.db.Create(&schedule).Error; err != nil {
			serverError(c, err)
			return
		}

		c.JSON(http.StatusCreated, schedule)
	} else if err != nil {
		serverError(c, err)
		return
	} else {
		// Update existing schedule
		existing.StartTime = input.StartTime
		existing.EndTime = input.EndTime
		existing.Notes = input.Notes

		if err := h.db.Save(&existing).Error; err != nil {
			serverError(c, err)
			return
		}

		c.JSON(http.StatusOK, existing)
	}
}

// DeleteTodayChildcare deletes childcare schedule for today
func (h *HelperHandler) DeleteTodayChildcare(c *gin.Context) {
	todayStart := clock.OrgToday(h.db, h.orgID(c))
	nextDay := todayStart.AddDate(0, 0, 1)

	// Find and delete childcare schedule for today
	if err := h.orgDB(c).Where("date >= ? AND date < ?", todayStart, nextDay).
		Delete(&models.ChildcareSchedule{}).Error; err != nil {
		serverError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Childcare schedule deleted"})
}
