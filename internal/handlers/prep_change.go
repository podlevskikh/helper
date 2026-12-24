package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/shopping"
)

// Количество, выбор посуды и пересчёт готовок впрок (контракт §4.1, §4.2, §4.4). Сами правки — batches/prep_change.go.

// maxRecalculate — готовок в одном «Пересчитать»: столько в окне приложения не бывает.
const maxRecalculate = 100

// changeError — ответ на ошибку правки: готовку тем временем приготовили или посуда изменилась — 409, остальное — как
// у дня заготовки.
func changeError(c *gin.Context, err error) {
	for _, known := range []error{batches.ErrAnswered, batches.ErrFitChanged} {
		if errors.Is(err, known) {
			c.JSON(http.StatusConflict, gin.H{"error": known.Error(), "code": known.Error()})
			return
		}
	}
	switch {
	case errors.Is(err, batches.ErrBadChoice):
		bad(c, "bad_choice", "choice: reduce, two_pots, buy_pot or keep")
	case errors.Is(err, shopping.ErrBadOpID):
		bad(c, "bad_op_id", "client_id is required")
	case errors.Is(err, shopping.ErrEmpty):
		bad(c, "bad_item", "item is required")
	case errors.Is(err, shopping.ErrOpReused):
		c.JSON(http.StatusConflict, gin.H{"error": "client_id was already used for another request", "code": "op_reused"})
	case errors.Is(err, shopping.ErrNotHere):
		c.JSON(http.StatusForbidden, gin.H{"error": "not a member of this organization"})
	default:
		prepError(c, err)
	}
}

// changePrepCook — правка готовки :id и в ответ её день целиком. saved — правка записана.
func (h *AdminHandler) changePrepCook(c *gin.Context, change func(tx *gorm.DB, org, id uint, actor *uint) error) (saved bool) {
	org, id, uid := h.orgID(c), middleware.ID(c, "id"), currentUserID(c)
	var ck models.Cook
	if err := h.db.Select("id", "task_id").Where("organization_id = ? AND prep", org).First(&ck, id).Error; err != nil {
		changeError(c, err)
		return
	}
	batches.SyncNow(h.db, org) // порции на еду — сегодняшние
	before, err := shopping.Returned(h.db, org)
	if err != nil {
		changeError(c, err)
		return
	}
	if err := h.batchTx(c, func(tx *gorm.DB) error { return change(tx, org, id, &uid) }); err != nil {
		changeError(c, err)
		return
	}
	if v, ok := h.prepView(c, ck.TaskID); ok {
		if after, err := shopping.Returned(h.db, org); err == nil {
			v.ShoppingGrowth = shopping.ReturnedMore(before, after)
		}
		c.JSON(http.StatusOK, v)
	}
	return true
}

// ChangePrepCook — PUT /admin/api/prep-cooks/:id {packs, pack_servings, place}: «Изменить количество». Поля нет — не
// меняем.
func (h *AdminHandler) ChangePrepCook(c *gin.Context) {
	var in struct {
		Packs        *int           `json:"packs"`
		PackServings *models.Halves `json:"pack_servings"`
		Place        *string        `json:"place"`
	}
	badBody := c.ShouldBindJSON(&in) != nil
	var was, now cookNow
	saved := h.changePrepCook(c, cookChange(&was, &now, func(tx *gorm.DB, org, id uint, actor *uint) error {
		if badBody { // после проверки, что готовка своя: чужому дому — 404
			return batches.ErrBadParts
		}
		return batches.ChangePrepCook(tx, org, id, batches.PrepAmountIn{Packs: in.Packs, PackServings: in.PackServings, Place: in.Place}, actor)
	}))
	if dir := amountDir(was, now); saved && dir != "" {
		homeEvent(c, h.db, h.orgID(c), "prep_cook_changed", map[string]any{"dir": dir})
	}
}

// SetPrepCookFit — PUT /admin/api/prep-cooks/:id/fit {choice}: «Что можно сделать», когда партия не помещается. «Купить
// кастрюлю» — ещё item, quantity и client_id.
func (h *AdminHandler) SetPrepCookFit(c *gin.Context) {
	var in struct {
		Choice   string `json:"choice"`
		Item     string `json:"item"`
		Quantity string `json:"quantity"`
		ClientID string `json:"client_id"`
	}
	badBody := c.ShouldBindJSON(&in) != nil
	if in.Choice == kitchen.ChoiceBuyPot {
		// Живой список нужен до транзакции: заведённый внутри, уже после блокировки партий, он ждал бы по кругу тех, кто
		// успел его увидеть и ждёт партии.
		if _, err := shopping.LiveID(h.db, h.orgID(c), currentUserID(c)); err != nil {
			changeError(c, err)
			return
		}
	}
	var was, now cookNow
	saved := h.changePrepCook(c, cookChange(&was, &now, func(tx *gorm.DB, org, id uint, actor *uint) error {
		if badBody {
			return batches.ErrBadChoice
		}
		return batches.SetPrepCookFit(tx, org, id, batches.PrepFitIn(in), actor)
	}))
	if props := fitProps(in.Choice, was, now); saved && props != nil {
		homeEvent(c, h.db, h.orgID(c), "prep_fit_choice", props)
	}
}

// RecalculateKitchen — POST /admin/api/kitchen-equipment/recalculate {cook_ids}: «Пересчитать готовку впрок?».
func (h *AdminHandler) RecalculateKitchen(c *gin.Context) {
	var in struct {
		CookIDs []uint `json:"cook_ids"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || len(in.CookIDs) == 0 || len(in.CookIDs) > maxRecalculate {
		bad(c, "bad_input", "cook_ids is required")
		return
	}
	org, uid := h.orgID(c), currentUserID(c)
	batches.SyncNow(h.db, org)
	var changed []batches.Recalculated
	if err := h.batchTx(c, func(tx *gorm.DB) error {
		var err error
		changed, err = batches.RecalculateKitchen(tx, org, in.CookIDs, &uid)
		return err
	}); err != nil {
		changeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"changed": changed})
}
