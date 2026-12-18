package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipelog"
)

// Еда без лишнего, часть A (готовое; только дома пачки): «Вышло меньше / больше» (CR-08), «Осталось» (CR-09, NEW-03).
// Отмечают все в доме, кто видит еду готовки (помощник тоже): это учёт, а не правка меню. Контракт — api-batches.md.

// readyError — ответ на ошибку готового.
func readyError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, batches.ErrLinkOff):
		c.JSON(http.StatusNotFound, gin.H{"error": "not found", "code": "prep_link_off"})
		return
	case errors.Is(err, batches.ErrBadYield), errors.Is(err, batches.ErrBadLeft), errors.Is(err, batches.ErrBadRole):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": err.Error()})
		return
	}
	stockError(c, err)
}

// mayMarkCook — готовка этого дома, и её задачу человек видит (помощник — свою).
func mayMarkCook(c *gin.Context, tx *gorm.DB, org, id uint) error {
	var ck models.Cook
	if err := tx.Where("organization_id = ? AND task_id <> 0", org).First(&ck, id).Error; err != nil {
		return err
	}
	var t models.ScheduleTask
	if err := tx.Where("organization_id = ?", org).First(&t, ck.TaskID).Error; err != nil {
		return err
	}
	if hiddenFromMember(c, &t) {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// CookYield — GET /admin/api/cooks/:id/yield: шторка «Сколько порций вышло?» — по плану, куда лишние, «Поправить рецепт».
func (h *AdminHandler) CookYield(c *gin.Context) {
	org, id := h.orgID(c), middleware.ID(c, "id")
	if err := mayMarkCook(c, h.db, org, id); err != nil {
		readyError(c, err)
		return
	}
	v, err := batches.YieldInfo(h.db, org, id, middleware.Can(middleware.MustMembership(c), middleware.CapManageSchedule))
	if err != nil {
		readyError(c, err)
		return
	}
	c.JSON(http.StatusOK, v)
}

// SetCookYield — POST /admin/api/cooks/:id/yield {servings_half | servings, extra_to?, task_id?, fix_recipe?}.
func (h *AdminHandler) SetCookYield(c *gin.Context) {
	var in struct {
		models.ServingsIn
		ExtraTo   string `json:"extra_to"`
		TaskID    uint   `json:"task_id"`
		FixRecipe *bool  `json:"fix_recipe"`
		Pieces    *int   `json:"pieces"` // штучное блюдо (NEW-05): сколько штук вышло вместо порций
	}
	org, id := h.orgID(c), middleware.ID(c, "id")
	if !batches.HasCook(h.db, org, id) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_yield", "servings_half is required")
		return
	}
	n, given := in.Resolve(0)
	switch in.ExtraTo {
	case "", batches.ExtraTomorrow, batches.ExtraFridge, batches.ExtraFreezer, batches.ExtraDiscard:
	default:
		bad(c, "bad_extra_to", "extra_to must be tomorrow|fridge|freezer|discard")
		return
	}
	if !models.ValidPieces(in.Pieces) {
		bad(c, "bad_pieces", "pieces must be 0..1000")
		return
	}
	if !given && in.Pieces == nil {
		bad(c, "bad_yield", "servings_half or pieces is required")
		return
	}
	uid, plan := currentUserID(c), middleware.Can(middleware.MustMembership(c), middleware.CapManageSchedule)
	var res *batches.YieldResult
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		if err := mayMarkCook(c, tx, org, id); err != nil {
			return err
		}
		var err error
		res, err = batches.SetYield(tx, org, id, batches.YieldIn{Servings: n, To: in.ExtraTo, TaskID: in.TaskID, Fix: in.FixRecipe, Pieces: in.Pieces, Plan: plan}, &uid)
		return err
	}); err != nil {
		readyError(c, err)
		return
	}
	who := eventWho{c: c, home: org, role: memberRole(c), day: true}
	if res.Extra > 0 {
		trackEvent(h.db, who, "cook_more_set", map[string]any{"to": res.To, "extra": int(res.Extra)})
	}
	if res.Discarded > 0 {
		trackEvent(h.db, who, "ready_discarded", map[string]any{"reason": "more_discard", "servings": res.Discarded.Servings()})
	}
	out := gin.H{"id": res.Cook.ID, "state": res.Cook.State, "total": res.Cook.Total, "yield": res.Cook.Yield,
		"extra": res.Extra, "extra_to": res.To, "recipe_fixed": res.Fixed, "pieces": res.Cook.Pieces}
	if res.Fit != nil {
		out["extra_meal"] = res.Fit
	}
	if res.Fixed {
		out["recipe_servings"] = res.Servings
	}
	c.JSON(http.StatusOK, out)
}

// PackLeft — POST /admin/api/stock/:id/left {servings_half | servings}: «Осталось N» у пакета; 0 — закончилось.
func (h *AdminHandler) PackLeft(c *gin.Context) {
	var in struct {
		models.ServingsIn
		Pieces *int `json:"pieces"` // штучное блюдо (NEW-05): осталось штук
	}
	org, id := h.orgID(c), middleware.ID(c, "id")
	if !batches.HasPack(h.db, org, id) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_left", "servings_half is required")
		return
	}
	n, given := in.Resolve(0)
	if !models.ValidPieces(in.Pieces) {
		bad(c, "bad_pieces", "pieces must be 0..1000")
		return
	}
	if in.Pieces != nil {
		var err error
		if n, err = batches.PiecesLeft(h.db, org, id, false, *in.Pieces); err != nil {
			readyError(c, err)
			return
		}
		given = true
	}
	if !given {
		bad(c, "bad_left", "servings_half is required")
		return
	}
	var res *batches.LeftResult
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		var err error
		res, err = batches.PackLeft(tx, org, id, n, middleware.Can(middleware.MustMembership(c), middleware.CapManageSchedule))
		return err
	}); err != nil {
		readyError(c, err)
		return
	}
	b := res.Pack
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "stock_pack_closed",
		map[string]any{"how": "left", "place": b.Place, "finished": b.Servings == 0})
	c.JSON(http.StatusOK, gin.H{"id": b.ID, "state": b.State, "servings": b.Servings, "left_meal": res.Dropped})
}

// CookLeft — POST /admin/api/cooks/:id/left {servings_half | servings, mark_id?}: «Осталось N» у готовки (NEW-03).
// mark_id — id отметки на клиенте: повтор той же отметки (сеть, офлайн-очередь) ничего не меняет.
func (h *AdminHandler) CookLeft(c *gin.Context) {
	var in struct {
		models.ServingsIn
		MarkID string `json:"mark_id"`
		Pieces *int   `json:"pieces"` // штучное блюдо (NEW-05): осталось штук
	}
	org, id := h.orgID(c), middleware.ID(c, "id")
	if !batches.HasCook(h.db, org, id) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.MarkID == "" || len(in.MarkID) > 64 {
		bad(c, "bad_left", "servings_half and mark_id (up to 64 chars) are required")
		return
	}
	n, given := in.Resolve(0)
	if !models.ValidPieces(in.Pieces) {
		bad(c, "bad_pieces", "pieces must be 0..1000")
		return
	}
	if !given && in.Pieces == nil {
		bad(c, "bad_left", "servings_half is required")
		return
	}
	uid := currentUserID(c)
	var res *batches.CookLeftResult
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		if err := mayMarkCook(c, tx, org, id); err != nil {
			return err
		}
		var err error
		if in.Pieces != nil { // штуки в порции — после проверки, что готовку ей видно
			if n, err = batches.PiecesLeft(tx, org, id, true, *in.Pieces); err != nil {
				return err
			}
		}
		res, err = batches.CookLeft(tx, org, id, n, in.MarkID, &uid)
		return err
	}); err != nil {
		readyError(c, err)
		return
	}
	out := gin.H{"id": res.Cook.ID, "state": res.Cook.State, "total": res.Cook.Total, "yield": res.Cook.Yield, "left": res.Left}
	if res.Extra != nil {
		out["extra_pack_id"] = res.Extra.ID
	}
	c.JSON(http.StatusOK, out)
}

// UndoCookYield — POST /admin/api/cooks/:id/yield/undo: «Вернуть» ответ «Вышло N» (макет X1–X4). С ответа что-то
// трогали (порцию съели, переставили, еду отметили) — 409 undo_unsafe, приложение кнопку не показывает.
func (h *AdminHandler) UndoCookYield(c *gin.Context) {
	org, id := h.orgID(c), middleware.ID(c, "id")
	if !batches.HasCook(h.db, org, id) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var ck *models.Cook
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		if err := mayMarkCook(c, tx, org, id); err != nil {
			return err
		}
		var err error
		ck, err = batches.UndoYield(tx, org, id)
		return err
	}); err != nil {
		undoError(c, err)
		return
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "ready_undo", map[string]any{"what": "yield"})
	c.JSON(http.StatusOK, models.CookViewOf(h.db, *ck))
}

// ReopenPack — POST /admin/api/stock/:id/reopen: «Вернуть» после «Выбросить» (макет A5): порция снова в запасе.
func (h *AdminHandler) ReopenPack(c *gin.Context) {
	org, id := h.orgID(c), middleware.ID(c, "id")
	if !batches.HasPack(h.db, org, id) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var b *models.Batch
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		var err error
		b, err = batches.ReopenPack(tx, org, id)
		return err
	}); err != nil {
		undoError(c, err)
		return
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "ready_undo", map[string]any{"what": "discard"})
	c.JSON(http.StatusOK, gin.H{"id": b.ID, "state": b.State})
}

func undoError(c *gin.Context, err error) {
	if errors.Is(err, batches.ErrUndoUnsafe) || errors.Is(err, batches.ErrNotDiscarded) {
		c.JSON(http.StatusConflict, gin.H{"error": "nothing to undo or it was already changed", "code": err.Error()})
		return
	}
	readyError(c, err)
}

// MarkCookNotDone — POST /admin/api/cooks/:id/not-done: «Не сделано» (NEW-08). Отмечает тот, кто видит задачу;
// ответ — какие еды ждали готовку и вариант «Сварить в …».
func (h *AdminHandler) MarkCookNotDone(c *gin.Context) {
	h.notDone(c, func(tx *gorm.DB, org, id uint) (any, error) { return batches.MarkNotDone(tx, org, id) }, "mark")
}

// UnmarkCookNotDone — DELETE /admin/api/cooks/:id/not-done: «Снять отметку», план как был.
func (h *AdminHandler) UnmarkCookNotDone(c *gin.Context) {
	h.notDone(c, func(tx *gorm.DB, org, id uint) (any, error) {
		ck, err := batches.UnmarkNotDone(tx, org, id)
		if err != nil {
			return nil, err
		}
		return models.CookViewOf(tx, *ck), nil
	}, "unmark")
}

// ChooseCookNotDone — POST /admin/api/cooks/:id/not-done/choice {choice: redo|other|ok, task_id?} (manage_schedule):
// «Сварить в ср на 2 обеда» или «Подобрать другое». После «Подобрать другое» с купленными продуктами (плашка A3,
// строка ready_bought) тот же выбор отвечает плашке: redo — «Сварить в сб», ok — «Понятно».
func (h *AdminHandler) ChooseCookNotDone(c *gin.Context) {
	var in struct {
		Choice string `json:"choice"`
		TaskID uint   `json:"task_id"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_choice", "choice must be redo|other|ok")
		return
	}
	if org, id := h.orgID(c), middleware.ID(c, "id"); in.Choice == "ok" || in.Choice == "redo" && batches.HasBought(h.db, org, id) {
		h.boughtChoice(c, in.Choice, in.TaskID)
		return
	}
	h.notDone(c, func(tx *gorm.DB, org, id uint) (any, error) {
		return batches.ChooseNotDone(tx, org, id, in.Choice, in.TaskID)
	}, in.Choice)
}

func (h *AdminHandler) notDone(c *gin.Context, f func(tx *gorm.DB, org, id uint) (any, error), how string) {
	org, id := h.orgID(c), middleware.ID(c, "id")
	if !batches.HasCook(h.db, org, id) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var out any
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		if err := mayMarkCook(c, tx, org, id); err != nil {
			return err
		}
		var err error
		out, err = f(tx, org, id)
		return err
	}); err != nil {
		switch {
		case errors.Is(err, batches.ErrNotMarked):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": err.Error()})
		case errors.Is(err, batches.ErrBadChoice), errors.Is(err, batches.ErrNoDepends):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": err.Error()})
		default:
			readyError(c, err)
		}
		return
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "cook_not_done", map[string]any{"how": how})
	c.JSON(http.StatusOK, out)
}

// boughtChoice — ответ на плашку «… уже куплены. Приготовьте до …» (A3): redo ставит блюдо в еду, как «Заменить
// блюдо» (замена дня, партии, покупки; купленное не докупается), ok — «Понятно». Плашка уходит.
func (h *AdminHandler) boughtChoice(c *gin.Context, choice string, taskID uint) {
	org, id := h.orgID(c), middleware.ID(c, "id")
	if !batches.HasCook(h.db, org, id) && !batches.HasBought(h.db, org, id) { // с плашкой готовка уже отменена
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var out any = gin.H{"cook_id": id, "ok": true}
	gone := false // «Сварить в …» некуда: может быть, рецепт удалили — тогда плашка уходит
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		if err := mayMarkCook(c, tx, org, id); err != nil {
			return err
		}
		if choice == "ok" {
			return batches.BoughtOK(tx, org, id)
		}
		if err := recipelog.TagAs(tx, recipeActor(c, recipelog.CauseMenu), recipelog.ReasonSwap); err != nil {
			return err
		}
		p, err := batches.BoughtRedo(tx, org, id, taskID)
		if err != nil {
			gone = errors.Is(err, batches.ErrNoDepends)
			return err
		}
		if p.From != 0 {
			err = h.swapTx(c, tx, p.Task, p.From, p.Recipe)
		} else {
			err = batches.AddDish(tx, p.Task, p.Recipe)
		}
		if err != nil {
			return err
		}
		out = p.View
		return batches.BoughtOK(tx, org, id)
	}); err != nil {
		switch {
		case errors.Is(err, batches.ErrNotMarked):
			c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": err.Error()})
		case errors.Is(err, batches.ErrBadChoice), errors.Is(err, batches.ErrNoDepends):
			if gone {
				if err := batches.DropGoneBought(h.db, org, id); err != nil {
					readyError(c, err)
					return
				}
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": err.Error()})
		default:
			readyError(c, err)
		}
		return
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "cook_not_done", map[string]any{"how": "bought_" + choice})
	c.JSON(http.StatusOK, out)
}
