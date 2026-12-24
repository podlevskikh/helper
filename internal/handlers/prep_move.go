package handlers

import "github.com/gin-gonic/gin"

// «Перенести или отменить» готовку впрок — задача B6 (контракт §4.3). Пока заглушки.

// PrepMoveDays — GET /admin/api/tasks/:id/prep/days?time=ЧЧ:ММ: дни недели, куда можно перенести.
func (h *AdminHandler) PrepMoveDays(c *gin.Context) { h.notReadyPrepTask(c) }

// MovePrep — POST /admin/api/tasks/:id/prep/move {date, time}.
func (h *AdminHandler) MovePrep(c *gin.Context) { h.notReadyPrepTask(c) }

// CancelPrep — POST /admin/api/tasks/:id/prep/cancel.
func (h *AdminHandler) CancelPrep(c *gin.Context) { h.notReadyPrepTask(c) }
