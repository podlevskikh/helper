package handlers

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/routines"
)

// «Перенести или отменить» готовку впрок (контракт §4.3). Логика — plans/prep_move.go. Право — вести распорядок;
// чужая готовка или задача другого вида — 404.

// prepMoveError — ответ на ошибку переноса и отмены.
func prepMoveError(c *gin.Context, err error) {
	var closed plans.ErrDayClosed
	switch {
	case errors.As(err, &closed):
		c.JSON(http.StatusConflict, gin.H{"error": "the day is closed", "code": "day_closed", "reason": closed.Reason})
	case errors.Is(err, routines.ErrAlreadyDone):
		c.JSON(http.StatusConflict, gin.H{"error": "something is already cooked or marked", "code": "already_done"})
	case errors.Is(err, plans.ErrBadDate):
		bad(c, "bad_date", "date: a day of the same week, YYYY-MM-DD")
	case errors.Is(err, plans.ErrBadTime):
		bad(c, "bad_time", "time: HH:MM")
	default:
		batchError(c, err)
	}
}

// PrepMoveDays — GET /admin/api/tasks/:id/prep/days?time=ЧЧ:ММ: дни недели, куда можно перенести.
func (h *AdminHandler) PrepMoveDays(c *gin.Context) {
	var at *string
	if v, ok := c.GetQuery("time"); ok {
		at = &v
	}
	date, tm, days, err := plans.PrepDays(h.db, h.orgID(c), middleware.ID(c, "id"), at)
	if err != nil {
		prepMoveError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"date": date, "time": tm, "days": days})
}

// MovePrep — POST /admin/api/tasks/:id/prep/move {date, time}. Нет time — время прежнее.
func (h *AdminHandler) MovePrep(c *gin.Context) {
	org, id := h.orgID(c), middleware.ID(c, "id")
	var in struct {
		Date string  `json:"date"`
		Time *string `json:"time"`
	}
	bindErr := c.ShouldBindJSON(&in)
	date, dateErr := time.Parse(time.DateOnly, in.Date)
	if bindErr != nil || dateErr != nil {
		// Чужой номер — 404 и с непонятным телом: по ответу не видно, есть ли такая задача.
		if _, err := routines.LoadPrepTask(h.db, org, id, false); err != nil {
			prepMoveError(c, err)
			return
		}
		prepMoveError(c, plans.ErrBadDate)
		return
	}
	out, err := plans.MovePrep(h.rdb(c, recipelog.CauseDayOff), org, id, date, in.Time, currentUserID(c))
	if err != nil {
		prepMoveError(c, err)
		return
	}
	if out.Changed != "" {
		homeEvent(c, h.db, org, "prep_day_changed", map[string]any{"how": out.Changed})
	}
	c.JSON(http.StatusOK, out)
}

// CancelPrep — POST /admin/api/tasks/:id/prep/cancel.
func (h *AdminHandler) CancelPrep(c *gin.Context) {
	out, err := plans.CancelPrep(h.rdb(c, recipelog.CauseDayOff), h.orgID(c), middleware.ID(c, "id"), currentUserID(c))
	if err != nil {
		prepMoveError(c, err)
		return
	}
	if !out.Repeated {
		homeEvent(c, h.db, h.orgID(c), "prep_day_changed", map[string]any{"how": "cancel"})
	}
	c.JSON(http.StatusOK, out)
}
