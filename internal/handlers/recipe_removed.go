package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/recipestore"
	"podlevskikh/awesomeProject/internal/routines"
)

// Убранные рецепты, «Поправить» и правило оценок (docs/work/recipe-cleanup/PRD.md во фронте). Права — manage_recipes
// (маршруты в router.go); чужой дом — 404.

// errNoRecipe — рецепта нет в доме из запроса.
var errNoRecipe = errors.New("recipe not found")

// lockedRecipe — рецепт дома под замком строки до конца транзакции (два «Убрать» подряд не заменят меню дважды).
func (h *AdminHandler) lockedRecipe(c *gin.Context, tx *gorm.DB, id uint) (*models.Recipe, error) {
	var r models.Recipe
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("organization_id = ?", h.orgID(c)).First(&r, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errNoRecipe
	}
	return &r, err
}

// recipeChange — шаг над рецептом в транзакции с подписью журнала; ответ — 404 или 500, если не вышло.
func (h *AdminHandler) recipeChange(c *gin.Context, reason string, fn func(tx *gorm.DB, r *models.Recipe) error) (*models.Recipe, bool) {
	id := middleware.ID(c, "id")
	var out *models.Recipe
	err := h.tagged(c, recipelog.CauseRecipeEdit, reason, func(tx *gorm.DB) error {
		r, err := h.lockedRecipe(c, tx, id)
		if err != nil {
			return err
		}
		out = r
		return fn(tx, r)
	})
	if errors.Is(err, errNoRecipe) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return nil, false
	}
	if err != nil {
		serverError(c, err)
		return nil, false
	}
	return out, true
}

// GetRecipeMenuUse — GET /admin/api/recipes/:id/menu-use: где рецепт стоит в меню с завтрашнего дня (вопрос «Убрать?»).
// Ответ: {uses: [{date, meal}]}.
func (h *AdminHandler) GetRecipeMenuUse(c *gin.Context) {
	var r models.Recipe
	if err := h.orgDB(c).First(&r, middleware.ID(c, "id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return
	}
	uses, err := recipestore.Uses(h.db, r)
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"uses": uses})
}

// RemoveRecipe — POST /admin/api/recipes/:id/remove: «Убрать из моих рецептов». С завтрашнего дня в меню похожее
// блюдо. Ответ: {recipe, replaced: [{date, meal, recipe_id, recipe_name}]}. Уже убранный — тот же ответ, replaced пуст.
func (h *AdminHandler) RemoveRecipe(c *gin.Context) {
	var replaced []recipestore.Replaced
	r, ok := h.recipeChange(c, recipelog.ReasonRecipeRemoved, func(tx *gorm.DB, r *models.Recipe) error {
		var err error
		replaced, err = recipestore.Remove(tx, r, recipestore.RemovedManual)
		return err
	})
	if !ok {
		return
	}
	if replaced == nil {
		replaced = []recipestore.Replaced{}
	}
	h.db.Preload("MealTimes").First(r, r.ID)
	c.JSON(http.StatusOK, gin.H{"recipe": oneRecipeWithPhotos(c, h.db, h.Photos, *r), "replaced": replaced})
}

// RestoreRecipe — POST /admin/api/recipes/:id/restore: «Вернуть в мои рецепты». Оценка снимается, меню само не меняется
// (рецепт снова в подборе: пустые блюда получат его, как после правки). Ответ — рецепт.
func (h *AdminHandler) RestoreRecipe(c *gin.Context) {
	r, ok := h.recipeChange(c, recipelog.ReasonRecipeRestored, func(tx *gorm.DB, r *models.Recipe) error {
		return recipestore.Restore(tx, r)
	})
	if !ok {
		return
	}
	routines.FillRecipes(h.rdb(c, recipelog.CauseRecipeEdit), r.OrganizationID)
	h.db.Preload("MealTimes").First(r, r.ID)
	c.JSON(http.StatusOK, oneRecipeWithPhotos(c, h.db, h.Photos, *r))
}

// RecipeFixDone — POST /admin/api/recipes/:id/fix-done: «Оставить как есть» — рецепт уходит из «Поправить», оценка
// остаётся. Ответ — рецепт.
func (h *AdminHandler) RecipeFixDone(c *gin.Context) {
	r, ok := h.recipeChange(c, recipelog.ReasonRecipeEdit, func(tx *gorm.DB, r *models.Recipe) error {
		now := clock.Now()
		r.FixDoneAt = &now
		return tx.Model(&models.Recipe{}).Where("id = ?", r.ID).UpdateColumn("fix_done_at", now).Error
	})
	if !ok {
		return
	}
	h.db.Preload("MealTimes").First(r, r.ID)
	c.JSON(http.StatusOK, oneRecipeWithPhotos(c, h.db, h.Photos, *r))
}

// rateView — ответ оценки: прежние id и rating, состояние рецепта и что сделало правило.
func rateView(r *models.Recipe, res recipestore.RateResult) gin.H {
	out := gin.H{"id": r.ID, "rating": r.Rating, "rated_at": r.RatedAt, "is_active": r.IsActive,
		"removed_at": r.RemovedAt, "removed_reason": r.RemovedReason}
	if res.Removed {
		out["replaced"] = res.Replaced
	}
	if res.Restored {
		out["restored"] = true
		out["reverted"] = res.Reverted
	}
	return out
}
