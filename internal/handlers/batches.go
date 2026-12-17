package handlers

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/routines"
)

// «На два раза»: приготовить блюдо и на другие еды (до трёх еды с своей, в том числе в тот же день). Меняет тот, у кого
// manage_schedule; помощник видит в задаче и отвечает на «приготовили?».
// Правила — helper/docs/work/meal-prep/step-1-twice.md.

// batchError — ответ на ошибку выбора.
func batchError(c *gin.Context, err error) {
	for _, known := range []error{batches.ErrNotInMeal, batches.ErrReady, batches.ErrCompleted, batches.ErrPast, batches.ErrBadDay, batches.ErrAnswered, batches.ErrNotYet,
		batches.ErrTooMany, batches.ErrSalty, batches.ErrBadParts, batches.ErrTableOnly, models.ErrFreezerNotOK} {
		if errors.Is(err, known) {
			c.JSON(http.StatusBadRequest, gin.H{"error": known.Error(), "code": known.Error()})
			return
		}
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	serverError(c, err)
}

// batchTx — правка партий одной транзакцией: партии приводятся к задачам, покупки — к меню.
func (h *AdminHandler) batchTx(c *gin.Context, f func(tx *gorm.DB) error) error {
	org := h.orgID(c)
	return h.db.Transaction(func(tx *gorm.DB) error {
		if err := batches.Lock(tx, org); err != nil {
			return err
		}
		if err := f(tx); err != nil {
			return err
		}
		if err := batches.SyncTx(tx, org); err != nil {
			return err
		}
		return syncShopping(c, tx, org)
	})
}

// BatchDays — GET /admin/api/tasks/:id/batch-days?recipe_id=&same_day=1: на какую еду можно оставить часть.
// same_day=1 — и еда того же дня (часть «сразу»): новое приложение; старое показало бы её «морозилкой».
func (h *AdminHandler) BatchDays(c *gin.Context) {
	task, ok := h.mealTask(c)
	if !ok {
		return
	}
	recipe, err := strconv.ParseUint(c.Query("recipe_id"), 10, 32)
	if err != nil || recipe == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "recipe_id is required"})
		return
	}
	batches.SyncNow(h.db, task.OrganizationID)
	routines.EnsureDays(h.db, task.OrganizationID, batches.Days)
	meal, list, err := batches.Options(h.db, task.OrganizationID, task.ID, uint(recipe), c.Query("same_day") == "1")
	if err != nil {
		batchError(c, err)
		return
	}
	n := models.DishServings(h.db, []uint{task.ID})[task.ID][uint(recipe)]
	if n == 0 {
		if n = meal.Servings; n == 0 {
			n = models.DefaultMealServings
		}
	}
	var rec models.Recipe
	if err := h.db.Where("organization_id = ?", task.OrganizationID).First(&rec, recipe).Error; err != nil {
		batchError(c, err)
		return
	}
	salty, err := batches.SaltySource(h.db, meal, rec) // блюдо в детской еде не «малышу до соли»: на несколько раз нельзя
	if err != nil {
		batchError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"servings": n, "days": list, "max_parts": models.MaxCookParts, "salty": salty})
}

// SetBatch — PUT /admin/api/tasks/:id/batch {recipe_id, eat_task_ids}: приготовить и на эти еды (до двух; пусто — на
// один раз). Старое приложение шлёт одну eat_task_id: части становятся ровно этой (как раньше «сменить день»).
func (h *AdminHandler) SetBatch(c *gin.Context) {
	task, ok := h.mealTask(c)
	if !ok {
		return
	}
	var in struct {
		RecipeID   uint   `json:"recipe_id"`
		EatTaskID  uint   `json:"eat_task_id"`
		EatTaskIDs []uint `json:"eat_task_ids"`
		// Заготовки в морозилку из этой готовки (NEW-04, дома пачки): сколько и по сколько порций (половинки);
		// нет packs — заготовки не трогаем, 0 — убрать; по умолчанию по порции одной еды (порции блюда здесь).
		Packs            *int `json:"packs"`
		PackServingsHalf *int `json:"pack_servings_half"`
	}
	err := c.ShouldBindJSON(&in)
	eats := in.EatTaskIDs
	if in.EatTaskIDs == nil && in.EatTaskID != 0 {
		eats = []uint{in.EatTaskID}
	}
	if err != nil || in.RecipeID == 0 || eats == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "recipe_id and eat_task_ids are required"})
		return
	}
	var packs []models.Halves
	if in.Packs != nil {
		if *in.Packs < 0 || *in.Packs > models.MaxPrepParts {
			c.JSON(http.StatusBadRequest, gin.H{"error": "packs must be 0..6", "code": "bad_parts"})
			return
		}
		n := models.Halves(0)
		if in.PackServingsHalf != nil {
			n = models.Halves(*in.PackServingsHalf)
		} else if n = models.DishServings(h.db, []uint{task.ID})[task.ID][in.RecipeID]; n == 0 {
			if n = task.Servings; n == 0 {
				n = models.DefaultMealServings
			}
		}
		packs = make([]models.Halves, *in.Packs)
		for i := range packs {
			packs[i] = n
		}
	}
	uid := currentUserID(c)
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		return batches.SetPacks(tx, task.OrganizationID, task.ID, in.RecipeID, eats, packs, &uid)
	}); err != nil {
		batchError(c, err)
		return
	}
	h.respondMealTask(c, task.ID)
}

// CancelBatch — DELETE /admin/api/batches/:id: отменить вторую часть; на втором дне снова прежнее блюдо.
func (h *AdminHandler) CancelBatch(c *gin.Context) {
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		_, err := batches.Cancel(tx, h.orgID(c), middleware.ID(c, "id"))
		return err
	}); err != nil {
		batchError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "cancelled"})
}

// AnswerBatch — POST /admin/api/batches/:id/answer {cooked}: готовку не отметили — приготовили или нет.
// Отвечает и помощник: только о еде, которую видит, и когда настал её день. Раньше «нет» было бы отменой, а это не его право.
func (h *AdminHandler) AnswerBatch(c *gin.Context) {
	var b models.Batch
	if err := h.orgDB(c).First(&b, middleware.ID(c, "id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var in struct {
		Cooked *bool `json:"cooked"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.Cooked == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cooked is required"})
		return
	}
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		if !middleware.Can(middleware.MustMembership(c), middleware.CapManageSchedule) {
			if err := helperMayAnswer(c, tx, b.ID); err != nil {
				return err
			}
		}
		_, err := batches.Answer(tx, h.orgID(c), b.ID, *in.Cooked)
		return err
	}); err != nil {
		batchError(c, err)
		return
	}
	h.respondMealTask(c, b.EatTaskID)
}

// helperMayAnswer — вопрос «приготовили?» стоит у помощника на экране: еда его, не отмечена, её день настал.
func helperMayAnswer(c *gin.Context, tx *gorm.DB, id uint) error {
	var b models.Batch
	if err := tx.First(&b, id).Error; err != nil {
		return err
	}
	var eat models.ScheduleTask
	if err := tx.Where("organization_id = ?", b.OrganizationID).First(&eat, b.EatTaskID).Error; err != nil {
		return err
	}
	if hiddenFromMember(c, &eat) {
		return gorm.ErrRecordNotFound
	}
	if eat.Completed {
		return batches.ErrCompleted
	}
	if b.EatDate.After(clock.OrgToday(tx, b.OrganizationID)) {
		return batches.ErrNotYet
	}
	return nil
}
