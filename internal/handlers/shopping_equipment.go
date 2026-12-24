package handlers

import (
	"github.com/gin-gonic/gin"

	"podlevskikh/awesomeProject/internal/models"
)

// «Кастрюля теперь есть?» — задача B8 (контракт §5). Пока заглушка.

// AnswerShoppingEquipment — POST /helper/api/shopping/items/:id/equipment {op_id, add}.
func (h *HelperHandler) AnswerShoppingEquipment(c *gin.Context) {
	notReadyFor(c, h.db.Model(&models.ShoppingListItem{}))
}
