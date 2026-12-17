package handlers

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/routines"
)

// Запас (задача 06; PRD автоплана 3, 10 «Запас»). Видят все в доме. Положить пакет, «Съели», «Выбросили» —
// manage_stock (и помощник). «В еду» и «Из запаса» меняют блюдо дня — manage_schedule, как «на два раза».

// stockError — ответ на ошибку запаса: правила хранения и выбора — 400 с кодом.
func stockError(c *gin.Context, err error) {
	if errors.Is(err, batches.ErrPackInMeal) {
		c.JSON(http.StatusForbidden, gin.H{"error": "pack_in_meal", "code": "pack_in_meal"})
		return
	}
	for _, known := range []error{models.ErrFridgeTooLong, models.ErrFreezerTooLong, models.ErrExpired, models.ErrKidStockOff,
		models.ErrSalted, models.ErrThawLate, models.ErrPackTaken, models.ErrFreezerNotOK, models.ErrBadBestBefore,
		batches.ErrRecipeGone, batches.ErrBadPlace, batches.ErrBadState} {
		if errors.Is(err, known) {
			c.JSON(http.StatusBadRequest, gin.H{"error": known.Error(), "code": known.Error()})
			return
		}
	}
	batchError(c, err)
}

// GetStock — GET /admin/api/stock: пакеты в запасе и отданные в еду; включено ли детской еде.
func (h *AdminHandler) GetStock(c *gin.Context) {
	org := h.orgID(c)
	batches.SyncNow(h.db, org)
	list, err := batches.Stock(h.db, org)
	if err != nil {
		serverError(c, err)
		return
	}
	out := gin.H{"packs": list, "kid_stock_enabled": models.KidStockOn(h.db, org)}
	if features.PrepLink(org) { // строки админу об изменениях готового (еда без лишнего)
		notes, err := batches.Notes(h.db, org, 0)
		if err != nil {
			serverError(c, err)
			return
		}
		out["notes"] = notes
		cooks, err := batches.CookStocks(h.db, org) // готовки с остатком — вкладка «Холодильник» (NEW-03)
		if err != nil {
			serverError(c, err)
			return
		}
		out["cooks"] = cooks
	}
	c.JSON(http.StatusOK, out)
}

// AddPack — POST /admin/api/stock {recipe_id?, servings_half, place, best_before?, before_salt, label?}: «+ Пакет».
// Без рецепта (покупное) — только с названием label.
func (h *AdminHandler) AddPack(c *gin.Context) {
	var in struct {
		RecipeID uint `json:"recipe_id"`
		models.ServingsIn
		Place      string `json:"place"`
		BestBefore string `json:"best_before"` // ГГГГ-ММ-ДД; пусто — самый долгий срок по правилам; покупное — с упаковки
		BeforeSalt bool   `json:"before_salt"`
		Label      string `json:"label"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || (in.RecipeID == 0 && strings.TrimSpace(in.Label) == "") {
		bad(c, "bad_input", "recipe_id or label is required")
		return
	}
	n, given := in.Resolve(0)
	if !given || !models.ValidServings(n) {
		bad(c, "bad_servings", "servings_half must be 1..40")
		return
	}
	in.Label = strings.TrimSpace(in.Label)
	if len([]rune(in.Label)) > 120 {
		bad(c, "bad_label", "label is too long")
		return
	}
	p := batches.PackIn{RecipeID: in.RecipeID, Servings: n, Place: in.Place, BeforeSalt: in.BeforeSalt, Label: in.Label}
	if in.BestBefore != "" {
		d, err := time.Parse("2006-01-02", in.BestBefore)
		if err != nil {
			bad(c, "bad_date", "best_before must be YYYY-MM-DD")
			return
		}
		p.BestBefore = &d
	}
	uid := currentUserID(c)
	org := h.orgID(c)
	var b *models.Batch
	if err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := batches.Lock(tx, org); err != nil {
			return err
		}
		var err error
		b, err = batches.AddPack(tx, org, p, &uid)
		return err
	}); err != nil {
		stockError(c, err)
		return
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "stock_pack_added",
		map[string]any{"place": b.Place, "bought": b.RecipeID == 0, "dated": p.BestBefore != nil})
	c.JSON(http.StatusCreated, h.packView(c, b.ID))
}

func (h *AdminHandler) packView(c *gin.Context, id uint) any {
	list, _ := batches.Stock(h.db, h.orgID(c))
	for _, v := range list {
		if v.ID == id {
			return v
		}
	}
	return gin.H{"id": id}
}

// ClosePack — POST /admin/api/stock/:id/close {state: eaten | discarded}: «Съели» или «Выбросили».
func (h *AdminHandler) ClosePack(c *gin.Context) {
	var in struct {
		State string `json:"state"`
	}
	org := h.orgID(c)
	if !batches.HasPack(h.db, org, middleware.ID(c, "id")) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_state", "state must be eaten|discarded")
		return
	}
	var b *models.Batch
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		var err error
		canPlan := middleware.Can(middleware.MustMembership(c), middleware.CapManageSchedule)
		b, err = batches.ClosePack(tx, org, middleware.ID(c, "id"), in.State, canPlan)
		return err
	}); err != nil {
		stockError(c, err)
		return
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "stock_pack_closed", map[string]any{"how": b.State, "place": b.Place})
	if b.State == models.BatchDiscarded && features.PrepLink(org) {
		reason := "manual"
		if b.BeforeSalt && b.Place == models.PlaceFridge {
			reason = "kid_window" // детская порция после 2 дней (П-1): «Выбросить» в предложении
		}
		trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "ready_discarded",
			map[string]any{"reason": reason, "servings": int(b.Servings), "place": b.Place})
	}
	c.JSON(http.StatusOK, gin.H{"id": b.ID, "state": b.State})
}

// PackMeals — GET /admin/api/stock/:id/meals: «В еду…» — еда ближайших дней; куда нельзя — с кодом причины.
func (h *AdminHandler) PackMeals(c *gin.Context) {
	org := h.orgID(c)
	batches.SyncNow(h.db, org)
	routines.EnsureDays(h.db, org, batches.Days)
	list, err := batches.PackMeals(h.db, org, middleware.ID(c, "id"))
	if err != nil {
		stockError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"meals": list})
}

// PutPack — PUT /admin/api/stock/:id/meal {task_id, replace_recipe_id?}: пакет целиком в еду (вместо блюда).
func (h *AdminHandler) PutPack(c *gin.Context) {
	var in struct {
		TaskID  uint   `json:"task_id"`
		Replace uint   `json:"replace_recipe_id"`
		Source  string `json:"source"` // откуда: stock — экран «Запас», meal — «Из запаса» в еде (для метки)
	}
	org := h.orgID(c)
	if !batches.HasPack(h.db, org, middleware.ID(c, "id")) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.TaskID == 0 {
		bad(c, "bad_input", "task_id is required")
		return
	}
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		return batches.PutPack(tx, org, middleware.ID(c, "id"), in.TaskID, in.Replace)
	}); err != nil {
		stockError(c, err)
		return
	}
	src := "stock"
	if in.Source == "meal" {
		src = "meal"
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "stock_pack_to_meal", map[string]any{"source": src})
	h.respondMealTask(c, in.TaskID)
}

// TaskPacks — GET /admin/api/tasks/:id/packs: «Из запаса» — пакеты, которые можно поставить в эту еду.
func (h *AdminHandler) TaskPacks(c *gin.Context) {
	task, ok := h.mealTask(c)
	if !ok {
		return
	}
	batches.SyncNow(h.db, task.OrganizationID)
	list, err := batches.TaskPacks(h.db, task.OrganizationID, task.ID)
	if err != nil {
		stockError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"packs": list, "kid_stock_enabled": models.KidStockOn(h.db, task.OrganizationID)})
}
