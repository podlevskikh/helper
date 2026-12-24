package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/shopping"
)

// Еда в дне: порции на один день, замена блюда и «Вернуть». Меняет тот, у кого manage_schedule.
// Список покупок подстраивается в той же транзакции.

// mealTask — задача еды этого дома с блюдами (и старым полем recipe_id).
func (h *AdminHandler) mealTask(c *gin.Context) (*models.ScheduleTask, bool) {
	var task models.ScheduleTask
	if err := h.orgDB(c).Preload("Recipes").Preload("Recipe").First(&task, middleware.ID(c, "id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return nil, false
	}
	if task.TaskType != "meal" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "only meal tasks", "code": "not_meal"})
		return nil, false
	}
	return &task, true
}

// respondMealTask — задача целиком, с порциями «обычно» и заменами.
func (h *AdminHandler) respondMealTask(c *gin.Context, id uint) {
	var task models.ScheduleTask
	if err := h.db.Preload("Recipes").Preload("Recipe").First(&task, id).Error; err != nil {
		serverError(c, err)
		return
	}
	list := []models.ScheduleTask{task}
	models.FillMealInfo(h.db, list)
	c.JSON(http.StatusOK, list[0])
}

// SetTaskServings — PUT /admin/api/tasks/:id/servings {servings_half} (старое приложение — {servings} числом):
// сколько порций готовить в этот день. 0 — «как обычно».
func (h *AdminHandler) SetTaskServings(c *gin.Context) {
	task, ok := h.mealTask(c) // сначала задача: чужая — 404, а не ошибка ввода
	if !ok {
		return
	}
	var input models.ServingsIn
	err := c.ShouldBindJSON(&input)
	n, given := input.Resolve(task.Servings)
	if err != nil || !given {
		c.JSON(http.StatusBadRequest, gin.H{"error": "servings is required"})
		return
	}
	if n < 0 || n > models.MaxMealServings {
		c.JSON(http.StatusBadRequest, gin.H{"error": "servings must be 0..20", "code": "bad_servings"})
		return
	}
	// «Как обычно» у задачи «Ритма дома» — стандартные порции регулярной задачи.
	if n == 0 && task.RoutineID != nil {
		var dishes []models.RoutineDish
		h.db.Where("routine_id = ?", *task.RoutineID).Find(&dishes)
		if len(dishes) > 0 {
			n = models.StandardServings(dishes)
		}
	}
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := batches.Lock(tx, task.OrganizationID); err != nil {
			return err
		}
		if err := tx.Model(&models.ScheduleTask{}).Where("id = ?", task.ID).Update("servings_half", n).Error; err != nil {
			return err
		}
		if err := syncBatches(tx, task.OrganizationID); err != nil {
			return err
		}
		return syncShopping(c, tx, task.OrganizationID)
	})
	if err != nil {
		serverError(c, err)
		return
	}
	h.respondMealTask(c, task.ID)
}

// hasDish — блюдо входит в задачу (в meal_recipes или, если их нет, в старом recipe_id).
func hasDish(task *models.ScheduleTask, recipeID uint) bool {
	for _, r := range menu.TaskRecipes(*task) {
		if r.ID == recipeID {
			return true
		}
	}
	return false
}

// syncShopping — меню поменяли: собранное в списке покупок подстраивается в той же транзакции.
func syncShopping(c *gin.Context, tx *gorm.DB, orgID uint) error {
	uid := currentUserID(c)
	return shopping.SyncTx(tx, orgID, &uid)
}

// syncBases — syncShopping там, где партии трогать не нужно: в доме с пачкой сначала брони основ (новое блюдо — новая
// бронь), от них зависят продукты.
func syncBases(c *gin.Context, tx *gorm.DB, orgID uint) error {
	if features.PrepLink(orgID) {
		if err := syncBatches(tx, orgID); err != nil {
			return err
		}
	}
	return syncShopping(c, tx, orgID)
}

// syncBatches — порции или блюда поменяли: партии «на два раза» приводятся к задачам.
func syncBatches(tx *gorm.DB, orgID uint) error {
	if err := batches.Lock(tx, orgID); err != nil {
		return err
	}
	return batches.SyncTx(tx, orgID)
}

// errDishGone — пока ждали очереди, блюда в еде не стало (поставили готовое, заменили).
var errDishGone = errors.New("the dish is not in this meal")

// beforeReplace — блюдо from сейчас заменят: если оно на два раза, партия отменяется. Отвечает, какое блюдо теперь
// на этом месте (0 — никакого) и номер пустого блюда, которое оставило готовое (0 — нет). Под блокировкой
// перечитывает блюда задачи: нет блюда — errDishGone.
func beforeReplace(tx *gorm.DB, task *models.ScheduleTask, from uint) (uint, int, error) {
	if err := batches.Lock(tx, task.OrganizationID); err != nil {
		return from, 0, err
	}
	reload := func() error {
		var fresh models.ScheduleTask
		if err := tx.Preload("Recipes").Preload("Recipe").First(&fresh, task.ID).Error; err != nil {
			return err
		}
		*task = fresh
		return nil
	}
	if err := reload(); err != nil {
		return from, 0, err
	}
	if !hasDish(task, from) {
		return from, 0, errDishGone
	}
	now, at, changed, err := batches.BeforeReplaceAt(tx, task.ID, from)
	if err != nil || !changed {
		return now, at, err
	}
	if err := reload(); err != nil {
		return now, at, err
	}
	if now != 0 && !hasDish(task, now) {
		now = 0
	}
	return now, at, nil
}

// SwapTaskRecipe — POST /admin/api/tasks/:id/swap {from_recipe_id, to_recipe_id}: заменить блюдо на этот день.
func (h *AdminHandler) SwapTaskRecipe(c *gin.Context) {
	task, ok := h.mealTask(c)
	if !ok {
		return
	}
	var input struct {
		From uint `json:"from_recipe_id"`
		To   uint `json:"to_recipe_id"`
		// Готовое без еды (CR-05, дома пачки): выбор из 409 orphan_ready — tomorrow|day_after|freezer|discard|fridge.
		OrphanChoice string `json:"orphan_choice"`
		OrphanTaskID uint   `json:"orphan_task_id"`
	}
	if err := c.ShouldBindJSON(&input); err != nil || input.From == 0 || input.To == 0 || input.From == input.To {
		c.JSON(http.StatusBadRequest, gin.H{"error": "from_recipe_id and to_recipe_id are required and must differ"})
		return
	}
	if !hasDish(task, input.From) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "the dish is not in this meal", "code": "not_in_meal"})
		return
	}
	if hasDish(task, input.To) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "the dish is already in this meal", "code": "already_in_meal"})
		return
	}
	var to models.Recipe
	if err := h.orgDB(c).First(&to, input.To).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return
	}
	err := h.swapDish(c, task, input.From, to, orphanIn{choice: input.OrphanChoice, taskID: input.OrphanTaskID,
		ask: features.ClientHas(c, features.ConfirmOrphan)})
	if errors.Is(err, errDishGone) {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "not_in_meal"})
		return
	}
	var ask *orphanAsk
	if errors.As(err, &ask) { // готовое без места: спросить человека, ничего не поменяли
		c.JSON(http.StatusConflict, gin.H{"error": "orphan_ready", "code": "orphan_ready", "orphan": ask.o})
		return
	}
	if errors.Is(err, batches.ErrBadOrphan) {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": err.Error()})
		return
	}
	if err != nil {
		serverError(c, err)
		return
	}
	warePlaced(c, h.db, task.OrganizationID, placedMeal, task.ID, to.ID)
	h.respondMealTask(c, task.ID)
}

// swapDish — заменить блюдо from в еде на to на этот день (одна транзакция): готовка «на несколько раз» отменяется,
// партии и список покупок подстраиваются, исходное блюдо дня запоминается для «Вернуть». Повторная замена — от
// нового блюда, исходное остаётся прежним; замена обратно на исходное снимает замену (WP-64).
func (h *AdminHandler) swapDish(c *gin.Context, task *models.ScheduleTask, fromID uint, to models.Recipe, o orphanIn) error {
	var orph *batches.Orphan
	choice := ""
	err := h.tagged(c, recipelog.CauseMenu, recipelog.ReasonSwap, func(tx *gorm.DB) error {
		if err := batches.Lock(tx, task.OrganizationID); err != nil {
			return err
		}
		var err error
		if orph, err = batches.OrphanCheck(tx, task.OrganizationID, task.ID, fromID); err != nil {
			return err
		}
		if orph != nil && orph.Fit == nil && o.choice == "" && o.ask {
			return &orphanAsk{o: orph}
		}
		if err := h.swapTx(c, tx, task, fromID, to); err != nil || orph == nil {
			return err
		}
		if choice, err = batches.ResolveOrphan(tx, task.OrganizationID, orph, o.choice, o.taskID); err != nil {
			return err
		}
		return tx.Model(&models.MealSwap{}).Where("task_id = ? AND current_recipe_id = ?", task.ID, to.ID).
			Update("orphan_batch_id", orph.BatchID).Error
	})
	if err == nil && orph != nil {
		trackEvent(h.db, eventWho{c: c, home: task.OrganizationID, role: memberRole(c), day: true}, "ready_orphan_choice",
			map[string]any{"choice": choice})
	}
	return err
}

// orphanIn — что делать с готовым, которое замена оставит без еды (CR-05): выбор человека и можно ли спросить (409).
type orphanIn struct {
	choice string
	taskID uint
	ask    bool // клиент умеет orphan_ready (X-App-Features: confirm_orphan)
}

// orphanAsk — нужен выбор человека: 409 orphan_ready с вариантами.
type orphanAsk struct{ o *batches.Orphan }

func (e *orphanAsk) Error() string { return "orphan_ready" }

// swapTx — замена блюда в транзакции tx (swapDish).
func (h *AdminHandler) swapTx(c *gin.Context, tx *gorm.DB, task *models.ScheduleTask, fromID uint, to models.Recipe) error {
	uid := currentUserID(c)
	{
		from, at, err := beforeReplace(tx, task, fromID)
		switch {
		case err != nil:
			return err
		case from == to.ID: // вернулось то, чем и заменяли
			return syncBases(c, tx, task.OrganizationID)
		case from == 0: // готовое было лишним блюдом — просто ставим новое
			if !features.PrepLink(task.OrganizationID) {
				at = 0 // без пачки — как было: ещё одно блюдо
			}
			// Готовое стояло в пустом блюде (часть дня заготовки или готовки плана): новое — на его место, иначе
			// пустое блюдо снова займёт часть из плана, и в еде будет два блюда.
			if err := batches.AddDishAt(tx, task, at, to); err != nil {
				return err
			}
			return syncBases(c, tx, task.OrganizationID)
		}
		if err := batches.ReplaceDish(tx, task, from, to); err != nil {
			return err
		}
		if err := syncBatches(tx, task.OrganizationID); err != nil {
			return err
		}
		if err := syncShopping(c, tx, task.OrganizationID); err != nil {
			return err
		}
		// Повторная замена: исходное блюдо дня остаётся прежним; вернули исходное — замены больше нет.
		var sw models.MealSwap
		err = tx.Where("task_id = ? AND current_recipe_id = ?", task.ID, from).First(&sw).Error
		if err == nil {
			if sw.OriginalRecipeID == to.ID {
				return tx.Delete(&sw).Error
			}
			return tx.Model(&sw).Update("current_recipe_id", to.ID).Error
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		sw = models.MealSwap{OrganizationID: task.OrganizationID, TaskID: task.ID,
			OriginalRecipeID: from, CurrentRecipeID: to.ID}
		if uid != 0 {
			sw.CreatedByUserID = &uid
		}
		return tx.Create(&sw).Error
	}
}

// UndoTaskSwap — POST /admin/api/tasks/:id/swap/undo {recipe_id}: вернуть исходное блюдо дня.
func (h *AdminHandler) UndoTaskSwap(c *gin.Context) {
	task, ok := h.mealTask(c)
	if !ok {
		return
	}
	var input struct {
		RecipeID uint `json:"recipe_id"`
	}
	if err := c.ShouldBindJSON(&input); err != nil || input.RecipeID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "recipe_id is required"})
		return
	}
	var sw models.MealSwap
	if err := h.db.Where("task_id = ? AND current_recipe_id = ?", task.ID, input.RecipeID).First(&sw).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "no swap for this dish", "code": "no_swap"})
		return
	}
	var original models.Recipe
	if err := h.orgDB(c).First(&original, sw.OriginalRecipeID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Original recipe not found", "code": "original_gone"})
		return
	}
	err := h.tagged(c, recipelog.CauseMenu, recipelog.ReasonSwapUndo, func(tx *gorm.DB) error {
		if err := batches.Lock(tx, task.OrganizationID); err != nil {
			return err
		}
		if _, _, err := beforeReplace(tx, task, input.RecipeID); err != nil {
			return err
		}
		if hasDish(task, original.ID) { // исходное блюдо уже стоит в задаче — только убираем замену
			if err := tx.Exec("DELETE FROM meal_recipes WHERE schedule_task_id = ? AND recipe_id = ?", task.ID, input.RecipeID).Error; err != nil {
				return err
			}
		} else {
			if err := batches.ReplaceDish(tx, task, input.RecipeID, original); err != nil {
				return err
			}
		}
		if sw.OrphanBatchID != nil { // готовое, которое замена оставила без еды, — обратно, если его не трогали (CR-05)
			if err := batches.UndoOrphan(tx, task.OrganizationID, *sw.OrphanBatchID, task.ID, original.ID); err != nil {
				return err
			}
		}
		if err := syncBases(c, tx, task.OrganizationID); err != nil {
			return err
		}
		return tx.Delete(&sw).Error
	})
	if errors.Is(err, errDishGone) { // поверх замены стоит готовое: сначала отменяют его
		c.JSON(http.StatusNotFound, gin.H{"error": "no swap for this dish", "code": "no_swap"})
		return
	}
	if err != nil {
		serverError(c, err)
		return
	}
	h.respondMealTask(c, task.ID)
}
