package handlers

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/plans"
)

// DoneFromPush — POST /notify/done {token}: кнопка «Да, готово» / «Уже готово» в уведомлении отмечает задачу, не открывая
// приложение (docs/отметка-задач/PRD.md, Д). Входа нет: приложение в фоне и service worker браузера шлют токен из пуша
// (notify.DoneToken — одна задача, один человек, её день, до конца следующего дня). Права — как у отметки в приложении
// в момент нажатия: человек всё ещё в доме, задача его или без исполнителя, день не будущий. Повтор — 200 без последствий.
//
// Принятый риск (проверка безопасности 12.12.2026): токен не одноразовый и обычный выход его не гасит (гасит смена
// пароля и «выйти везде»). Пуш, оставшийся на чужом или потерянном телефоне, до конца следующего дня может снова
// отметить эту одну задачу, если её отметку сняли. Хуже от этого не станет ничему, кроме одной галочки.
//
// Ответы: 200 {ok, task_id, already}; 400 bad_token; 410 token_expired; 404 task_not_found; 409 task_in_future.
func (h *HelperHandler) DoneFromPush(c *gin.Context) {
	var in struct {
		Token string `json:"token"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<10)
	if err := c.ShouldBindJSON(&in); err != nil || in.Token == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "token required", "code": "bad_token"})
		return
	}
	claim, err := notify.VerifyDoneToken(h.db, in.Token, clock.Now())
	switch {
	case errors.Is(err, notify.ErrDoneTokenExpired):
		c.JSON(http.StatusGone, gin.H{"error": "the button has expired, open the app to mark the task", "code": "token_expired"})
		return
	case err != nil:
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid token", "code": "bad_token"})
		return
	}

	notFound := func() { c.JSON(http.StatusNotFound, gin.H{"error": "Task not found", "code": "task_not_found"}) }
	var task models.ScheduleTask
	if h.db.First(&task, claim.TaskID).Error != nil {
		notFound()
		return
	}
	var m models.Membership
	if h.db.Where("user_id = ? AND organization_id = ? AND status = ?", claim.UserID, task.OrganizationID, models.MembershipActive).
		First(&m).Error != nil {
		notFound()
		return
	}
	// Задачу отдали другому — как hiddenFromMember: помощник отмечает только свои и общие.
	if !middleware.Can(&m, middleware.CapManageSchedule) && task.AssignedToUserID != nil && *task.AssignedToUserID != m.UserID {
		notFound()
		return
	}
	var date time.Time
	if err := h.db.Model(&models.DailySchedule{}).Select("date").Where("id = ?", task.ScheduleID).Scan(&date).Error; err != nil {
		serverError(c, err)
		return
	}
	if date.IsZero() || notify.CalendarDay(date) != claim.Day {
		notFound() // токен выдан за другой день: задачи этого дня больше нет
		return
	}
	if clock.Day(date).After(clock.OrgToday(h.db, task.OrganizationID)) {
		c.JSON(http.StatusConflict, gin.H{"error": "the task can be completed on its day", "code": "task_in_future"})
		return
	}

	// Условная запись: два нажатия подряд (телефон и браузер, повтор запроса) отметят один раз.
	now := time.Now()
	res := h.db.Model(&models.ScheduleTask{}).Where("id = ? AND organization_id = ? AND completed = ?", task.ID, task.OrganizationID, false).
		Updates(map[string]any{"completed": true, "completed_at": now})
	if res.Error != nil {
		serverError(c, res.Error)
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusOK, gin.H{"ok": true, "task_id": task.ID, "already": true})
		return
	}
	task.Completed, task.CompletedAt = true, &now
	h.afterDone(nil, &task, func() { saveTaskMark(h.db, &task, m.UserID, string(m.Role), markSourcePush, true, date) }, m.UserID)
	plans.SyncFrom(h.db, task.OrganizationID) // как planSync у /helper/api после отметки в приложении
	c.JSON(http.StatusOK, gin.H{"ok": true, "task_id": task.ID, "already": false})
}
