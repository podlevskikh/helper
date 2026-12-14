package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/pantry"
)

// «Дома» (задача 13 автоплана; PRD 6.8). Видят все в доме (как список покупок). Внести, поправить, закрыть,
// «Использовать на этой неделе» — manage_stock (и помощник: она готовит и знает, что лежит). Подсказка при замене
// блюда — manage_schedule, как сама замена.

func pantryError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, pantry.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
	case errors.Is(err, pantry.ErrBadProduct), errors.Is(err, pantry.ErrBadQuantity), errors.Is(err, pantry.ErrBadDate):
		bad(c, err.Error(), err.Error())
	default:
		serverError(c, err)
	}
}

// GetPantry — GET /admin/api/pantry: открытые записи «дома» и рецепты, которые тратят их до срока (замены и
// «Использовать на этой неделе» ставят такие рецепты первыми).
func (h *AdminHandler) GetPantry(c *gin.Context) {
	org := h.orgID(c)
	today := clock.OrgToday(h.db, org)
	items, err := pantry.List(h.db, org, today)
	if err != nil {
		serverError(c, err)
		return
	}
	recipes, err := pantry.RecipesUsing(h.db, org, today)
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "recipes": recipes})
}

// pantryBody — запись руками: {product, quantity?, use_by?, use_soon?}; use_by: нет поля — по отделу, "" — без срока.
type pantryBody struct {
	Product  string  `json:"product"`
	Quantity *string `json:"quantity"`
	UseBy    *string `json:"use_by"`
	UseSoon  *bool   `json:"use_soon"`
	Closed   *bool   `json:"closed"`
}

// AddPantryItem — POST /admin/api/pantry: «Есть дома» руками или «Использовать на этой неделе» (F-P6, F-P7).
func (h *AdminHandler) AddPantryItem(c *gin.Context) {
	var in pantryBody
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_input", "product is required")
		return
	}
	org := h.orgID(c)
	p := pantry.Input{Product: in.Product, UseBy: in.UseBy, UseSoon: in.UseSoon != nil && *in.UseSoon,
		Lang: models.AuthorLang(h.db, currentUserID(c))}
	if in.Quantity != nil {
		p.Quantity = *in.Quantity
	}
	v, err := pantry.Add(h.db, org, p, clock.OrgToday(h.db, org))
	if err != nil {
		pantryError(c, err)
		return
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "pantry_item_changed",
		map[string]any{"action": map[bool]string{true: "use_soon", false: "added"}[p.UseSoon], "via": "app"})
	c.JSON(http.StatusCreated, v)
}

// UpdatePantryItem — PUT /admin/api/pantry/:id {quantity?, use_by?, use_soon?, closed?}.
func (h *AdminHandler) UpdatePantryItem(c *gin.Context) {
	var in pantryBody
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_input", "bad body")
		return
	}
	org := h.orgID(c)
	v, err := pantry.Update(h.db, org, middleware.ID(c, "id"),
		pantry.Patch{Quantity: in.Quantity, UseBy: in.UseBy, UseSoon: in.UseSoon, Closed: in.Closed},
		clock.OrgToday(h.db, org), clock.Now())
	if err != nil {
		pantryError(c, err)
		return
	}
	action := "edited"
	switch {
	case in.Closed != nil && *in.Closed:
		action = "closed"
	case in.UseSoon != nil && *in.UseSoon:
		action = "use_soon"
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "pantry_item_changed", map[string]any{"action": action, "via": "app"})
	c.JSON(http.StatusOK, v)
}

// TaskPantry — GET /admin/api/tasks/:id/pantry?recipe_id=: F-P4 — перед заменой блюда: что под него уже куплено
// и в какие еды до срока его можно переставить.
func (h *AdminHandler) TaskPantry(c *gin.Context) {
	task, ok := h.mealTask(c)
	if !ok {
		return
	}
	id, err := strconv.ParseUint(c.Query("recipe_id"), 10, 32)
	if err != nil || id == 0 {
		bad(c, "bad_input", "recipe_id is required")
		return
	}
	var r models.Recipe
	if err := h.orgDB(c).First(&r, uint(id)).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "recipe not found"})
		return
	} else if err != nil {
		serverError(c, err)
		return
	}
	org := task.OrganizationID
	now := clock.OrgNow(h.db, org)
	items, err := pantry.ForRecipe(h.db, org, r, clock.Day(now))
	if err != nil {
		serverError(c, err)
		return
	}
	days, err := pantry.SwapDays(h.db, org, *task, r, items, now)
	if err != nil {
		serverError(c, err)
		return
	}
	if len(items) > 0 {
		trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "pantry_swap_warned", map[string]any{"days": len(days)})
	}
	c.JSON(http.StatusOK, gin.H{"recipe_id": r.ID, "recipe": r.Name, "items": items, "days": days})
}

// usePantry — F-P2: отметили еду — из «дома» списываются продукты её блюд; сняли отметку — возвращаются.
// Это подсказка: сбой не мешает отметке (только в журнал).
func (h *HelperHandler) usePantry(task *models.ScheduleTask, done bool) {
	err := h.db.Transaction(func(tx *gorm.DB) error {
		// Строка задачи под замком: две отметки подряд (двойное нажатие, повтор запроса) или «отметили — сняли»
		// вперемешку идут по очереди, и решает итоговое состояние задачи, а не то, что видел каждый запрос.
		var cur models.ScheduleTask
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "completed").First(&cur, task.ID).Error; err != nil {
			return err
		}
		if cur.Completed != done {
			return nil
		}
		if !done {
			return pantry.UndoTask(tx, task.OrganizationID, task.ID, clock.Now())
		}
		var t models.ScheduleTask
		if err := tx.Preload("Recipes").Preload("Recipe").First(&t, task.ID).Error; err != nil {
			return err
		}
		return pantry.UseTask(tx, task.OrganizationID, t, clock.Now())
	})
	if err != nil {
		log.Printf("pantry: task %d done=%v: %v", task.ID, done, err)
	}
}
