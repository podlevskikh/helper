package handlers

import (
	"log"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/shopping"
)

// AnswerShoppingEquipment — POST /helper/api/shopping/items/:id/equipment {op_id, add}: «Кастрюля на 8 л теперь есть?»
// (контракт §5). add — кастрюля появляется в «Кухне»; нет — только запоминаем ответ. Отвечает дом один раз: следующий
// ответ, тот же или другой, — {"ok": true} без перемен. «Пересчитать готовку впрок?» здесь не спрашиваем.
func (h *HelperHandler) AnswerShoppingEquipment(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	var n int64 // сначала пункт: чужой или обычная покупка — 404, а не ошибка ввода
	if err := h.orgDB(c).Model(&models.ShoppingListItem{}).Where("id = ? AND equipment <> ''", id).Count(&n).Error; err != nil {
		serverError(c, err)
		return
	}
	if n == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var body struct {
		OpID string `json:"op_id"`
		Add  *bool  `json:"add"`
	}
	if !bindOp(c, &body, func() string { return body.OpID }) {
		return
	}
	if body.Add == nil {
		bad(c, "bad_input", "add is required")
		return
	}

	org, uid := h.orgID(c), currentUserID(c)
	var before, after kitchen.Kitchen
	added, answered := false, false
	err := h.db.Transaction(func(tx *gorm.DB) error {
		var size int
		// Живой список остаётся под блокировкой до конца транзакции: посуда — после него (порядок — plans/rules.go).
		if err := shopping.Do(tx, org, &uid, func(s *shopping.Session) (err error) {
			size, answered, err = s.AnswerEquipment(body.OpID, id, *body.Add)
			return err
		}); err != nil || size == 0 {
			return err
		}
		row, err := models.LockKitchenEquipment(tx, org)
		if err != nil {
			return err
		}
		vacuum := plans.LoadRules(tx, org).Vacuum
		before = row.Kitchen(vacuum)
		row.Data = row.Kitchen(false).WithPot(kitchen.Litres(size * 1000)) // filled_at не ставим: остального не знаем
		after, added = row.Kitchen(vacuum), true
		return tx.Save(row).Error
	})
	if !h.shopOK(c, err) {
		return
	}
	if answered {
		answer := "no"
		if *body.Add {
			answer = "add"
		}
		homeEvent(c, h.db, org, "kitchen_ware_bought", map[string]any{"answer": answer})
	}
	if added {
		if _, err := refitMenus(recipelog.DB(h.db, recipeActor(c, recipelog.CauseRecipeEdit)), org, before, after); err != nil {
			log.Printf("shopping equipment: menus, org %d: %v", org, err) // ответ и посуда уже записаны
		}
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
