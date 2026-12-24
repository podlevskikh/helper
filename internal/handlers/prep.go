package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/routines"
)

// День заготовки (задача 07; PRD автоплана С1, 10 «День заготовки»). Видят все в доме; составить готовки (рецепт,
// пакеты, части в еды) — manage_schedule, как меню; отметить готовку и «Вышло меньше» — помощница (view_schedule),
// как отметки задач.

// prepError — ответ на ошибку дня заготовки: 400 с кодом.
func prepError(c *gin.Context, err error) {
	for _, known := range []error{batches.ErrDuplicate, batches.ErrBadParts, batches.ErrBadYield,
		batches.ErrPackUsed, batches.ErrPartial, batches.ErrNotPrepOK, batches.ErrBadPlace} {
		if errors.Is(err, known) {
			c.JSON(http.StatusBadRequest, gin.H{"error": known.Error(), "code": known.Error()})
			return
		}
	}
	batchError(c, err)
}

// prepView — день заготовки задачи id дома; ok=false — ответ уже отправлен (404).
func (h *AdminHandler) prepView(c *gin.Context, id uint) (*models.PrepView, bool) {
	var t models.ScheduleTask
	if err := h.db.Where("organization_id = ? AND task_type = ?", h.orgID(c), models.TaskPrep).First(&t, id).Error; err != nil {
		batchError(c, err)
		return nil, false
	}
	if hiddenFromMember(c, &t) {
		batchError(c, gorm.ErrRecordNotFound)
		return nil, false
	}
	v, err := models.PrepViewOf(h.db, t)
	if err != nil {
		serverError(c, err)
		return nil, false
	}
	return v, true
}

// GetPrep — GET /admin/api/tasks/:id/prep: готовки дня заготовки, минуты, этикетки пакетов.
func (h *AdminHandler) GetPrep(c *gin.Context) {
	batches.SyncNow(h.db, h.orgID(c))
	v, ok := h.prepView(c, middleware.ID(c, "id"))
	if !ok {
		return
	}
	if middleware.Can(middleware.MustMembership(c), middleware.CapManageSchedule) {
		v.MoveDate = h.prepMoveDate(c, middleware.ID(c, "id"))
	}
	c.JSON(http.StatusOK, v)
}

// prepMoveDate — куда перенести день заготовки (пусто — нельзя: сделан, прошёл, не из «Ритма дома»).
func (h *AdminHandler) prepMoveDate(c *gin.Context, id uint) string {
	org := h.orgID(c)
	var row struct {
		RoutineID *uint
		Completed bool
		Date      time.Time
	}
	if h.db.Model(&models.ScheduleTask{}).Select("schedule_tasks.routine_id, schedule_tasks.completed, ds.date").
		Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND schedule_tasks.id = ?", org, id).Scan(&row).Error != nil ||
		row.RoutineID == nil || row.Completed || row.Date.Before(clock.OrgToday(h.db, org)) {
		return ""
	}
	var r models.Routine
	// Перенесённый уже день — не по правилу: дальше его не двигаем (решение — у исходного дня).
	if h.db.Where("organization_id = ?", org).First(&r, *row.RoutineID).Error != nil || !routines.DueByRule(r, row.Date) {
		return ""
	}
	d, ok := routines.NextWorkday(h.db, org, r.AssignedToUserID, row.Date)
	if !ok || routines.DueByRule(r, d) {
		return ""
	}
	return day10(d)
}

// PrepMeals — GET /admin/api/tasks/:id/prep/meals?recipe_id=: в какие еды можно положить часть этой готовки.
func (h *AdminHandler) PrepMeals(c *gin.Context) {
	if _, ok := h.prepView(c, middleware.ID(c, "id")); !ok { // чужой дом — 404 раньше разбора запроса
		return
	}
	recipe, err := strconv.ParseUint(c.Query("recipe_id"), 10, 32)
	if err != nil || recipe == 0 {
		bad(c, "bad_input", "recipe_id is required")
		return
	}
	org := h.orgID(c)
	batches.SyncNow(h.db, org)
	routines.EnsureDays(h.db, org, batches.Days)
	_, list, err := batches.PrepOptions(h.db, org, middleware.ID(c, "id"), uint(recipe))
	if err != nil {
		prepError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"meals": list})
}

// AddPrepCook — POST /admin/api/tasks/:id/prep/cooks {recipe_id, packs, pack_servings, place, before_salt, eat_task_ids}:
// готовка в дне заготовки. pack_servings — порции числом (0.5 = ½).
func (h *AdminHandler) AddPrepCook(c *gin.Context) {
	var in struct {
		RecipeID     uint          `json:"recipe_id"`
		Packs        int           `json:"packs"`
		PackServings models.Halves `json:"pack_servings"`
		Place        string        `json:"place"`
		BeforeSalt   bool          `json:"before_salt"`
		EatTaskIDs   []uint        `json:"eat_task_ids"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.RecipeID == 0 {
		bad(c, "bad_input", "recipe_id is required")
		return
	}
	id, org, uid := middleware.ID(c, "id"), h.orgID(c), currentUserID(c)
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		_, err := batches.AddPrepCook(tx, org, id, batches.PrepCookIn{RecipeID: in.RecipeID, Packs: in.Packs, PackServings: in.PackServings,
			Place: in.Place, BeforeSalt: in.BeforeSalt, Eats: in.EatTaskIDs}, &uid)
		return err
	}); err != nil {
		prepError(c, err)
		return
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "prep_cook_added",
		map[string]any{"packs": in.Packs, "meals": len(in.EatTaskIDs)})
	warePlaced(c, h.db, org, placedPrep, 0, in.RecipeID)
	if v, ok := h.prepView(c, id); ok {
		c.JSON(http.StatusOK, v)
	}
}

// RemovePrepCook — DELETE /admin/api/prep-cooks/:id: убрать задуманную готовку; в еды возвращается своё.
func (h *AdminHandler) RemovePrepCook(c *gin.Context) {
	org := h.orgID(c)
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		return batches.RemovePrepCook(tx, org, middleware.ID(c, "id"))
	}); err != nil {
		prepError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": middleware.ID(c, "id"), "state": models.CookCancelled})
}

// PrepCookDone — POST /admin/api/prep-cooks/:id/done {yield?}: приготовили (yield — сколько вышло, порции числом;
// меньше задуманного — «Вышло меньше»).
func (h *AdminHandler) PrepCookDone(c *gin.Context) {
	var in struct {
		Yield *models.Halves `json:"yield"`
	}
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&in); err != nil {
			bad(c, "bad_yield", "yield is a number of servings")
			return
		}
	}
	org := h.orgID(c)
	var ck *models.Cook
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		var err error
		if err := mayMarkPrep(c, tx, org, middleware.ID(c, "id")); err != nil {
			return err
		}
		ck, err = batches.PrepDone(tx, org, middleware.ID(c, "id"), in.Yield)
		return err
	}); err != nil {
		prepError(c, err)
		return
	}
	how := "full"
	if ck.State == models.CookPartial {
		how = "less"
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "prep_cook_done", map[string]any{"how": how})
	c.JSON(http.StatusOK, gin.H{"id": ck.ID, "state": ck.State, "total": ck.Total, "yield": ck.Yield})
}

// PrepCookUndo — DELETE /admin/api/prep-cooks/:id/done: снять отметку (пока пакеты лежат и ничего не потеряли).
func (h *AdminHandler) PrepCookUndo(c *gin.Context) {
	org := h.orgID(c)
	var ck *models.Cook
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		var err error
		if err := mayMarkPrep(c, tx, org, middleware.ID(c, "id")); err != nil {
			return err
		}
		ck, err = batches.PrepUndo(tx, org, middleware.ID(c, "id"))
		return err
	}); err != nil {
		prepError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": ck.ID, "state": ck.State})
}

// mayMarkPrep — отмечает готовку тот, у кого день заготовки на экране: исполнитель или тот, кто ведёт расписание.
func mayMarkPrep(c *gin.Context, tx *gorm.DB, org, id uint) error {
	var ck models.Cook
	if err := tx.Where("organization_id = ? AND prep", org).First(&ck, id).Error; err != nil {
		return err
	}
	var t models.ScheduleTask
	if err := tx.Where("organization_id = ?", org).First(&t, ck.TaskID).Error; err != nil {
		return err
	}
	if hiddenFromMember(c, &t) {
		return gorm.ErrRecordNotFound
	}
	return nil
}
