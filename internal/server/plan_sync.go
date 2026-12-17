package server

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
)

// planSync — после удачной правки (не GET) дни сверяются с утверждённым планом недели (задача 09): ручная правка
// закрепляет слот, расхождение — «нужно пересобрать», без тихих отмен. Одна точка для всех ручек, MCP тоже идёт
// через них. Плана нет — один запрос.
func planSync(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			return
		}
		if c.Writer.Status() >= 400 {
			return
		}
		v, ok := c.Get(middleware.ContextKeyMembership)
		m, _ := v.(*models.Membership)
		if !ok || m == nil {
			return
		}
		plans.SyncFrom(db, m.OrganizationID)
		if strings.Contains(c.FullPath(), "/routines") {
			plans.SyncDrafts(db, m.OrganizationID) // еды поменялись — черновики «Проверки меню» тоже (QA релиза 20, A6)
			if features.PrepLink(m.OrganizationID) {
				plans.CheckPrepDays(db, m.OrganizationID) // готовку впрок в «Ритме дома» сменили — «нужно пересобрать» (CR-17)
			}
		}
	}
}
