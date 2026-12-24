package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
)

// Заглушки маршрутов готовки впрок (контракт §10): права, адрес и «чужой дом — 404» уже работают, дело — ещё нет.
// Файл убрать вместе с последней заглушкой.

// notReady — 501.
func notReady(c *gin.Context) {
	c.JSON(http.StatusNotImplemented, gin.H{"error": "not implemented yet", "code": "not_implemented"})
}

// notReadyFor — 404, если строки :id нет среди своих (own — запрос по таблице), иначе 501.
func notReadyFor(c *gin.Context, own *gorm.DB) {
	var n int64
	err := own.Where("id = ? AND organization_id = ?", middleware.ID(c, "id"), middleware.MustMembership(c).OrganizationID).
		Limit(1).Count(&n).Error
	switch {
	case err != nil:
		serverError(c, err)
	case n == 0:
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
	default:
		notReady(c)
	}
}

func (h *AdminHandler) notReadyPrepTask(c *gin.Context) {
	notReadyFor(c, h.db.Model(&models.ScheduleTask{}).Where("task_type = ?", models.TaskPrep))
}

func (h *AdminHandler) notReadyPrepCook(c *gin.Context) {
	notReadyFor(c, h.db.Model(&models.Cook{}).Where("prep = ?", true))
}
