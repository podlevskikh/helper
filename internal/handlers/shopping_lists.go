package handlers

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/shopping"
)

// ── Старые маршруты /shopping-lists (сборки 3–5 и открытые вкладки) ─────────
//
// Список теперь один живой на дом (shopping.go). Здесь он показан одной открытой записью: создание и сбор из меню
// кладут пункты в него, «Отправить» и «Посмотрел» ничего не делают, «Закрыть» заканчивает поход. Закрытые — история.

type shoppingListView struct {
	models.ShoppingList
	AuthorName   string `json:"author_name"`
	ClosedByName string `json:"closed_by_name,omitempty"`
	Total        int    `json:"total"`
	Purchased    int    `json:"purchased"`
}

func isHelperRole(c *gin.Context) bool {
	return middleware.MustMembership(c).Role == models.RoleHelper
}

func currentUserID(c *gin.Context) uint {
	v, _ := c.Get(middleware.ContextKeyUserID)
	uid, _ := v.(uint)
	return uid
}

func validListDate(s string) bool {
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// userNames — как людей зовут в этом доме.
func (h *HelperHandler) userNames(orgID uint, ids []uint) map[uint]string {
	return shopping.Names(h.db, orgID, ids)
}

func (h *HelperHandler) listViews(lists []models.ShoppingList) []shoppingListView {
	ids := []uint{}
	listIDs := []uint{}
	for _, l := range lists {
		ids = append(ids, l.CreatedByUserID)
		if l.ClosedByUserID != nil {
			ids = append(ids, *l.ClosedByUserID)
		}
		listIDs = append(listIDs, l.ID)
	}
	var orgID uint // списки всегда одного дома (orgDB)
	if len(lists) > 0 {
		orgID = lists[0].OrganizationID
	}
	names := h.userNames(orgID, ids)

	type cnt struct {
		ListID    uint
		Total     int
		Purchased int
	}
	counts := map[uint]cnt{}
	if len(listIDs) > 0 {
		var rows []cnt
		h.db.Model(&models.ShoppingListItem{}).
			Select("list_id, COUNT(*) AS total, SUM(CASE WHEN purchased THEN 1 ELSE 0 END) AS purchased").
			Where("list_id IN ?", listIDs).Group("list_id").Scan(&rows)
		for _, r := range rows {
			counts[r.ListID] = r
		}
	}

	out := make([]shoppingListView, 0, len(lists))
	for _, l := range lists {
		v := shoppingListView{ShoppingList: l, AuthorName: names[l.CreatedByUserID]}
		if l.ClosedByUserID != nil {
			v.ClosedByName = names[*l.ClosedByUserID]
		}
		v.Total = counts[l.ID].Total
		v.Purchased = counts[l.ID].Purchased
		out = append(out, v)
	}
	return out
}

// loadList — список дома по номеру. Слитые списки — это живой; черновиков больше нет.
func (h *HelperHandler) loadList(c *gin.Context) (*models.ShoppingList, bool) {
	id, ok := pathID(c, "id")
	if !ok {
		return nil, false
	}
	var l models.ShoppingList
	err := h.orgDB(c).First(&l, id).Error
	if err == nil && l.Status == models.ShoppingListMerged {
		l = models.ShoppingList{}
		err = h.orgDB(c).Where("status = ?", models.ShoppingListOpen).First(&l).Error
	}
	if err != nil || l.Status == models.ShoppingListDraft {
		c.JSON(http.StatusNotFound, gin.H{"error": "list not found"})
		return nil, false
	}
	return &l, true
}

// openList — живой список по номеру из адреса; закрытый — 409.
func (h *HelperHandler) openList(c *gin.Context) (*models.ShoppingList, bool) {
	l, ok := h.loadList(c)
	if ok && l.Status == models.ShoppingListClosed {
		c.JSON(http.StatusConflict, gin.H{"error": "list is closed"})
		return nil, false
	}
	return l, ok
}

func (h *HelperHandler) writeList(c *gin.Context, status int, id uint) {
	var l models.ShoppingList
	if err := h.db.Preload("Items", func(db *gorm.DB) *gorm.DB {
		return db.Order("position ASC, id ASC")
	}).First(&l, id).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if l.Status == models.ShoppingListOpen {
		if err := h.fillLive(c, &l); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}
	c.JSON(status, h.listViews([]models.ShoppingList{l})[0])
}

// fillLive — живой список глазами сборок 3–5: порядок, «есть дома», дни меню; у пункта «из меню» там одно число,
// поэтому составное количество («1 л + 2 уп.») показываем обычным пунктом — текстом.
func (h *HelperHandler) fillLive(c *gin.Context, l *models.ShoppingList) error {
	items, err := shopping.Live(h.db, l.OrganizationID, currentUserID(c))
	if err != nil {
		return err
	}
	l.MenuFrom, l.MenuTo = "", ""
	// Общий список новым не бывает: без этого у сборок 3–5 не гаснет метка «новый список».
	if l.ViewedAt == nil {
		at := l.CreatedAt
		l.ViewedAt = &at
	}
	for i := range items {
		it := &items[i]
		for _, src := range menu.DecodeSources(it.Sources) {
			if l.MenuFrom == "" || src.Date < l.MenuFrom {
				l.MenuFrom = src.Date
			}
			if src.Date > l.MenuTo {
				l.MenuTo = src.Date
			}
		}
		if it.FromMenu && it.BuyAmount == 0 && it.Quantity != "" {
			it.FromMenu = false
		}
	}
	names, err := shopping.Pantry(h.db, l.OrganizationID, items)
	if err != nil {
		return err
	}
	l.MenuPantry = strings.Join(names, "\n")
	l.Items = items
	return nil
}

func (h *HelperHandler) writeLive(c *gin.Context, status int) {
	id, err := shopping.LiveID(h.db, h.orgID(c), currentUserID(c))
	if h.shopOK(c, err) {
		h.writeList(c, status, id)
	}
}

// GET /shopping-lists?status=open|closed
// open: живой список одной записью; closed: последние 50 походов.
func (h *HelperHandler) GetShoppingLists(c *gin.Context) {
	h.shopFresh(c)
	q := h.orgDB(c).Where("status = ?", models.ShoppingListOpen)
	if c.Query("status") == models.ShoppingListClosed {
		q = h.orgDB(c).Where("status = ?", models.ShoppingListClosed).Order("closed_at DESC").Limit(50)
	} else if _, err := shopping.LiveID(h.db, h.orgID(c), currentUserID(c)); !h.shopOK(c, err) {
		return
	}
	var lists []models.ShoppingList
	if err := q.Find(&lists).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	for i := range lists {
		if lists[i].Status == models.ShoppingListOpen {
			if err := h.fillLive(c, &lists[i]); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			lists[i].Items = nil
		}
	}
	c.JSON(http.StatusOK, h.listViews(lists))
}

type newListItem struct {
	Item     string `json:"item"`
	Quantity string `json:"quantity"`
}

// POST /shopping-lists {list_date?, items?} — пункты в живой список.
func (h *HelperHandler) CreateShoppingList(c *gin.Context) {
	var body struct {
		ListDate string        `json:"list_date"`
		Items    []newListItem `json:"items"`
	}
	if !bindOptional(c, &body) {
		return
	}
	if body.ListDate != "" && !validListDate(body.ListDate) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "list_date must be YYYY-MM-DD"})
		return
	}
	if len(body.Items) > 300 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "too many items"})
		return
	}
	if h.shopDo(c, func(s *shopping.Session) error {
		for _, it := range body.Items {
			if menu.Key(it.Item) == "" {
				continue
			}
			if _, _, err := s.Add("", it.Item, it.Quantity, true); err != nil {
				return err
			}
		}
		return nil
	}) {
		h.writeLive(c, http.StatusCreated)
	}
}

// GET /shopping-lists/:id
func (h *HelperHandler) GetShoppingListByID(c *gin.Context) {
	l, ok := h.loadList(c)
	if !ok {
		return
	}
	if l.Status == models.ShoppingListOpen {
		h.shopFresh(c)
	}
	h.writeList(c, http.StatusOK, l.ID)
}

// POST /shopping-lists/:id/send — отправлять больше нечего.
func (h *HelperHandler) SendShoppingList(c *gin.Context) {
	if l, ok := h.loadList(c); ok {
		h.writeList(c, http.StatusOK, l.ID)
	}
}

// POST /shopping-lists/:id/viewed
func (h *HelperHandler) MarkShoppingListViewed(c *gin.Context) {
	if _, ok := h.loadList(c); ok {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// POST /shopping-lists/:id/items {item, quantity} — такой же пункт уже есть: количества складываются.
func (h *HelperHandler) AddShoppingListEntry(c *gin.Context) {
	if _, ok := h.openList(c); !ok {
		return
	}
	var body newListItem
	if err := c.ShouldBindJSON(&body); err != nil || menu.Key(body.Item) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "item is required"})
		return
	}
	var it models.ShoppingListItem
	if h.shopDo(c, func(s *shopping.Session) (err error) {
		it, _, err = s.Add("", body.Item, body.Quantity, true)
		return err
	}) {
		c.JSON(http.StatusCreated, it)
	}
}

// PATCH /shopping-lists/:id/items/:itemId {item?, quantity?, purchased?, buy_amount?}
func (h *HelperHandler) UpdateShoppingListEntry(c *gin.Context) {
	if _, ok := h.openList(c); !ok {
		return
	}
	id, ok := pathID(c, "itemId")
	if !ok {
		return
	}
	var body struct {
		Item      *string  `json:"item"`
		Quantity  *string  `json:"quantity"`
		Purchased *bool    `json:"purchased"`
		BuyAmount *float64 `json:"buy_amount"` // пункт из меню: сколько берём (в единицах пункта)
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if body.BuyAmount != nil && (*body.BuyAmount < 0 || *body.BuyAmount > 1e6) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "buy_amount out of range"})
		return
	}
	var it models.ShoppingListItem
	if h.shopDo(c, func(s *shopping.Session) (err error) {
		if body.BuyAmount != nil {
			q, err := s.OldAmount(id, *body.BuyAmount)
			if err != nil {
				return err
			}
			body.Quantity = &q
		}
		if it, err = s.Edit(id, body.Item, body.Quantity); err != nil {
			return err
		}
		if body.Purchased != nil {
			// Чужую отметку сборки 3–5 снимали без вопроса; поставленную другим считали своей.
			it, err = s.OldTick(id, *body.Purchased)
		}
		return err
	}) {
		c.JSON(http.StatusOK, it)
	}
}

// DELETE /shopping-lists/:id/items/:itemId
func (h *HelperHandler) DeleteShoppingListEntry(c *gin.Context) {
	if _, ok := h.openList(c); !ok {
		return
	}
	id, ok := pathID(c, "itemId")
	if !ok {
		return
	}
	if h.shopDo(c, func(s *shopping.Session) error { return s.Delete(id) }) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

// POST /shopping-lists/:id/close — «Закончить» для всех отметок живого списка.
func (h *HelperHandler) CloseShoppingList(c *gin.Context) {
	l, ok := h.openList(c)
	if !ok {
		return
	}
	var done []shopping.Finished
	left := 0
	if !h.shopDo(c, func(s *shopping.Session) (err error) {
		done, err = s.FinishAll()
		left = len(s.Items())
		return err
	}) {
		return
	}
	notifyTrips(h.db, h.orgID(c), done)
	resp := gin.H{"closed_id": l.ID}
	if len(done) > 0 {
		resp["closed_id"] = *done[0].TripID
	}
	if left > 0 {
		resp["next_id"] = l.ID
	}
	c.JSON(http.StatusOK, resp)
}

// DELETE /shopping-lists/:id — живой список не удаляется; запись истории — только не помощник.
func (h *HelperHandler) DeleteShoppingList(c *gin.Context) {
	l, ok := h.loadList(c)
	if !ok {
		return
	}
	if l.Status != models.ShoppingListClosed {
		c.JSON(http.StatusConflict, gin.H{"error": "the shopping list is shared and cannot be deleted", "code": "live_list"})
		return
	}
	if isHelperRole(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "only drafts can be deleted"})
		return
	}
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("list_id = ?", l.ID).Delete(&models.ShoppingListItem{}).Error; err != nil {
			return err
		}
		return tx.Delete(&models.ShoppingList{}, l.ID).Error
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// GET /shopping-lists/suggestions — «Часто берём»: самые частые пункты организации
// за последние 90 дней (по тексту без учёта регистра).
func (h *HelperHandler) GetShoppingSuggestions(c *gin.Context) {
	type row struct {
		Item string
		N    int
	}
	var rows []row
	since := time.Now().AddDate(0, 0, -90)
	if err := h.db.Model(&models.ShoppingListItem{}).
		Select("MIN(item) AS item, COUNT(*) AS n").
		Where("organization_id = ? AND list_id IS NOT NULL AND created_at >= ?", h.orgID(c), since).
		// Копии «осталось в списке» в походах — не новые пункты.
		Where("purchased OR list_id IN (?)", h.db.Model(&models.ShoppingList{}).Select("id").Where("status = ?", models.ShoppingListOpen)).
		Group("LOWER(TRIM(item))").Order("n DESC, item ASC").Limit(12).
		Scan(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Item)
	}
	c.JSON(http.StatusOK, out)
}
