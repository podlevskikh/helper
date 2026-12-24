package handlers

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipestore"
)

// Рецепт и кухня: войдёт ли партия, подсказка «Отметить, что нужно?» и событие о метках
// (docs/заготовки/разработка-24-12/02-контракт.md, §2–§4, §6).

// Сколько порций спрашивают у RecipeFit: в партии до 12 заготовок по 20 порций.
const (
	maxFitPack     = 20
	maxFitServings = kitchen.MaxPacks * maxFitPack
)

// RecipeFit — GET /admin/api/recipes/:id/fit?servings=12&pack_servings=2: войдёт ли столько порций в посуду дома, до
// сохранения. Ничего не пишет. pack_servings нет — как в рецепте. Ответ {"fit": …}, null — сказать нечего.
func (h *AdminHandler) RecipeFit(c *gin.Context) {
	var r models.Recipe
	if err := h.orgDB(c).Select("id", "needs", "batch").First(&r, middleware.ID(c, "id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return
	}
	total, ok := queryHalves(c, "servings", maxFitServings)
	if !ok {
		return
	}
	var pack kitchen.Halves
	if c.Query("pack_servings") != "" {
		if pack, ok = queryHalves(c, "pack_servings", maxFitPack); !ok {
			return
		}
	}
	k := models.LoadKitchen(h.db, h.orgID(c))
	fit := k.Fit(kitchen.Portion{Batch: r.Batch, Needs: r.Needs, Total: total, PackServings: pack})
	models.MarkInShopping(h.db, h.orgID(c), fit)
	c.JSON(http.StatusOK, gin.H{"fit": fit})
}

// queryHalves — порции из адреса: 0,5…limit с шагом 0,5. Иначе — 400 bad_servings с именем поля.
func queryHalves(c *gin.Context, name string, limit int) (kitchen.Halves, bool) {
	x, err := strconv.ParseFloat(c.Query(name), 64)
	if n := kitchen.Halves(x * 2); err == nil && x >= 0.5 && x <= float64(limit) && float64(n) == x*2 {
		return n, true
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": name + " must be 0.5–" + strconv.Itoa(limit) + " in steps of 0.5",
		"code": "bad_servings", "field": name})
	return 0, false
}

// SuggestRecipeNeeds — POST /admin/api/recipes/needs-suggest {"name", "instructions"}: что, похоже, нужно рецепту, —
// для подсказки в форме. Её зовут, пока человек пишет: ни базы, ни записи, ни событий. Ответ {"needs": [[…]]}, пустой список — не нашли.
func (h *AdminHandler) SuggestRecipeNeeds(c *gin.Context) {
	var in struct {
		Name         string `json:"name"`
		Instructions string `json:"instructions"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if recipeTooLong(models.Recipe{Name: in.Name, Instructions: in.Instructions}) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "recipe text is too long", "code": "too_long"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"needs": kitchen.Suggest(in.Name, in.Instructions)})
}

// Откуда взялись метки (recipe_needs_set.from). «mcp» пишет сам коннектор, из запроса его не берём.
const (
	needsFromForm   = "form"
	needsFromHint   = "hint"
	needsFromImport = "import"
)

// needsSource — from из запроса по белому списку; нет поля или незнакомое — форма.
func needsSource(from string) string {
	if from == needsFromHint {
		return needsFromHint
	}
	return needsFromForm
}

func countNeeds(n kitchen.Needs) recipestore.NeedsSet {
	switch {
	case n == nil:
		return recipestore.NeedsSet{}
	case len(n) == 0:
		return recipestore.NeedsSet{None: 1}
	}
	return recipestore.NeedsSet{Some: 1}
}

// needsSet — событие recipe_needs_set, одно на действие: kind some, если хоть у одного рецепта пачки есть вещи, count —
// скольким рецептам записали. Никому (метки сняли или не трогали) — события нет.
func needsSet(c *gin.Context, db *gorm.DB, org uint, from string, set recipestore.NeedsSet) {
	n := set.Some + set.None
	if n == 0 {
		return
	}
	kind := "none"
	if set.Some > 0 {
		kind = "some"
	}
	trackEvent(db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "recipe_needs_set",
		map[string]any{"kind": kind, "from": from, "count": n})
}
