package handlers

import (
	"errors"
	"io"
	"log"
	"net/http"
	"podlevskikh/awesomeProject/internal/batches"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/quantity"
	"podlevskikh/awesomeProject/internal/shopping"
)

// ── Покупки: один живой список (пакет shopping) ─────────────────────────────
//
// Договор с приложением — docs/work/shopping/PRD.md во фронте. Прежние /shopping-lists — shopping_lists.go.

// shopDo выполняет изменение под блокировкой списка дома и отвечает на ошибки договора. true — получилось.
func (h *HelperHandler) shopDo(c *gin.Context, fn func(s *shopping.Session) error) bool {
	uid := currentUserID(c)
	return h.shopOK(c, shopping.Do(h.db, h.orgID(c), &uid, fn))
}

func (h *HelperHandler) shopOK(c *gin.Context, err error) bool {
	var taken *shopping.TakenError
	var exists *shopping.ExistsError
	switch {
	case err == nil:
		return true
	case errors.As(err, &taken):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "taken", "by_name": shopping.Name(h.db, h.orgID(c), taken.UserID)})
	case errors.As(err, &exists):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "exists", "item": shopping.View(h.db, exists.Item)})
	case errors.Is(err, shopping.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
	case errors.Is(err, shopping.ErrNotHere):
		c.JSON(http.StatusForbidden, gin.H{"error": "not a member of this organization"})
	case errors.Is(err, shopping.ErrOpReused):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "op_reused"})
	case errors.Is(err, shopping.ErrNotBought):
		c.JSON(http.StatusConflict, gin.H{"error": "the item is not bought", "code": err.Error()})
	case errors.Is(err, shopping.ErrTooLong):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "too_long"})
	case errors.Is(err, shopping.ErrBadCategory):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "code": "bad_category"})
	case errors.Is(err, shopping.ErrEmpty):
		c.JSON(http.StatusBadRequest, gin.H{"error": "item is required"})
	default:
		serverError(c, err)
	}
	return false
}

// shopFresh — перед чтением и отметками: заканчивает забытые походы и подстраивает список под меню.
func (h *HelperHandler) shopFresh(c *gin.Context) {
	done, err := shopping.Expire(h.db, h.orgID(c))
	if err != nil {
		log.Printf("shopping: expire org %d: %v", h.orgID(c), err)
	}
	notifyTrips(h.db, h.orgID(c), done)
	batches.SyncNow(h.db, h.orgID(c))
	if err := shopping.SyncNow(h.db, h.orgID(c)); err != nil {
		log.Printf("shopping: sync org %d: %v", h.orgID(c), err)
	}
}

// notifyTrips — пуш помощникам «Куплено 7 из 10».
func notifyTrips(db *gorm.DB, orgID uint, done []shopping.Finished) {
	for _, f := range done {
		if f.TripID != nil {
			notify.TripFinished(db, orgID, f.UserID, *f.TripID, f.Bought, f.Total)
		}
	}
}

// RunShopping — фоновый проход ведущего сервера: походы без отметок два часа; черновики, которые успела создать
// прежняя версия во время выкатки.
func RunShopping(db *gorm.DB) {
	expire, drafts := shopping.Stale(db)
	for _, org := range expire {
		done, err := shopping.Expire(db, org)
		if err != nil {
			log.Printf("shopping: expire org %d: %v", org, err)
		}
		notifyTrips(db, org, done)
	}
	for _, org := range drafts {
		if err := shopping.Absorb(db, org); err != nil {
			log.Printf("shopping: drafts org %d: %v", org, err)
		}
	}
	shopping.Prune(db)
}

func pathID(c *gin.Context, name string) (uint, bool) {
	n, err := strconv.ParseUint(c.Param(name), 10, 31)
	if err != nil || n == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return 0, false
	}
	return uint(n), true
}

// bindOp читает тело и проверяет op_id (пустой — 400).
func bindOp(c *gin.Context, body any, id func() string) bool {
	if err := c.ShouldBindJSON(body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return false
	}
	if id != nil && !shopping.ValidOpID(id()) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "op_id is required", "code": "bad_op_id"})
		return false
	}
	return true
}

// GET /shopping
func (h *HelperHandler) GetShopping(c *gin.Context) {
	h.shopFresh(c)
	v, err := shopping.Get(h.db, h.orgID(c), currentUserID(c))
	if err == nil && middleware.Can(middleware.MustMembership(c), middleware.CapManageRoutines) {
		v.EquipmentAsk, err = shopping.EquipmentAsks(h.db, h.orgID(c), clock.Now())
	}
	if h.shopOK(c, err) {
		c.JSON(http.StatusOK, v)
	}
}

// POST /shopping/items {client_id, item, quantity, merge}
func (h *HelperHandler) AddShoppingItem(c *gin.Context) {
	var body struct {
		ClientID string `json:"client_id"`
		Item     string `json:"item"`
		Quantity string `json:"quantity"`
		Merge    bool   `json:"merge"`
	}
	if !bindOp(c, &body, func() string { return body.ClientID }) {
		return
	}
	var it models.ShoppingListItem
	var created bool
	if !h.shopDo(c, func(s *shopping.Session) (err error) {
		it, created, err = s.Add(body.ClientID, body.Item, body.Quantity, body.Merge)
		return err
	}) {
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	c.JSON(status, shopping.View(h.db, it))
}

// PATCH /shopping/items/:id {item?, quantity?}
func (h *HelperHandler) EditShoppingItem(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	var body struct {
		Item     *string `json:"item"`
		Quantity *string `json:"quantity"`
		Category *string `json:"category"`
	}
	if !bindOp(c, &body, nil) {
		return
	}
	var it models.ShoppingListItem
	if h.shopDo(c, func(s *shopping.Session) (err error) {
		if it, err = s.Edit(id, body.Item, body.Quantity); err != nil || body.Category == nil {
			return err
		}
		it, err = s.SetCategory(id, *body.Category)
		return err
	}) {
		c.JSON(http.StatusOK, shopping.View(h.db, it))
	}
}

// DELETE /shopping/items/:id
func (h *HelperHandler) DeleteShoppingItem(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	if h.shopDo(c, func(s *shopping.Session) error { return s.Delete(id) }) {
		c.Status(http.StatusNoContent)
	}
}

// POST /shopping/items/:id/tick {op_id, done, at, force?}
func (h *HelperHandler) TickShoppingItem(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	var n int64 // сначала пункт: чужой — 404, а не ошибка ввода
	if err := h.orgDB(c).Model(&models.ShoppingListItem{}).Where("id = ?", id).Count(&n).Error; err != nil || n == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var body struct {
		OpID  string    `json:"op_id"`
		Done  *bool     `json:"done"`
		At    time.Time `json:"at"`
		Force bool      `json:"force"`
	}
	if !bindOp(c, &body, func() string { return body.OpID }) {
		return
	}
	if body.Done == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "done is required"})
		return
	}
	h.shopFresh(c)
	var it models.ShoppingListItem
	if h.shopDo(c, func(s *shopping.Session) (err error) {
		it, err = s.Tick(body.OpID, id, *body.Done, body.At, body.Force)
		return err
	}) {
		c.JSON(http.StatusOK, shopping.View(h.db, it))
	}
}

// POST /shopping/items/:id/keep — «Ещё нужно»: пункт блока «Блюда уже прошли» снова в списке, ручным.
func (h *HelperHandler) KeepShoppingItem(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	var it models.ShoppingListItem
	if h.shopDo(c, func(s *shopping.Session) (err error) {
		it, err = s.Keep(id)
		return err
	}) {
		c.JSON(http.StatusOK, shopping.View(h.db, it))
	}
}

// POST /shopping/past/clear {op_id} — «Убрать все» в блоке «Блюда уже прошли».
func (h *HelperHandler) ClearShoppingPast(c *gin.Context) {
	var body struct {
		OpID string `json:"op_id"`
	}
	if !bindOp(c, &body, func() string { return body.OpID }) {
		return
	}
	var r shopping.Cleared
	if h.shopDo(c, func(s *shopping.Session) (err error) {
		r, err = s.ClearPast(body.OpID)
		return err
	}) {
		c.JSON(http.StatusOK, r)
	}
}

// POST /shopping/finish {op_id}
func (h *HelperHandler) FinishShopping(c *gin.Context) {
	var body struct {
		OpID string `json:"op_id"`
	}
	if !bindOp(c, &body, func() string { return body.OpID }) {
		return
	}
	var f shopping.Finished
	if !h.shopDo(c, func(s *shopping.Session) (err error) {
		f, err = s.Finish(body.OpID)
		return err
	}) {
		return
	}
	if f.UserID != nil { // не повтор
		notifyTrips(h.db, h.orgID(c), []shopping.Finished{f})
		if f.Pantry > 0 {
			trackEvent(h.db, eventWho{c: c, home: h.orgID(c), role: memberRole(c), day: true}, "pantry_from_trip", map[string]any{"items": f.Pantry})
		}
	}
	c.JSON(http.StatusOK, f)
}

// GET /shopping/history?before=<id последнего показанного>
func (h *HelperHandler) GetShoppingHistory(c *gin.Context) {
	var before uint64
	if q := c.Query("before"); q != "" {
		var err error
		if before, err = strconv.ParseUint(q, 10, 31); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "before must be a trip id"})
			return
		}
	}
	rows, err := shopping.History(h.db, h.orgID(c), uint(before))
	if h.shopOK(c, err) {
		c.JSON(http.StatusOK, rows)
	}
}

// GET /shopping/history/:id
func (h *HelperHandler) GetShoppingTrip(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	d, err := shopping.Trip(h.db, h.orgID(c), id)
	if h.shopOK(c, err) {
		c.JSON(http.StatusOK, d)
	}
}

type addedView struct {
	ByName string    `json:"by_name"`
	At     time.Time `json:"at"`
}

type planDay struct {
	Date   string             `json:"date"`
	Dishes []string           `json:"dishes"`
	Meals  []shopping.DayMeal `json:"meals"` // приёмы пищи по времени и их блюда; пусто — рецепта нет
	Added  *addedView         `json:"added"`
	// WaitingPlan — блюд нет, день ждёт план недели (автоплан, 09).
	WaitingPlan bool `json:"waiting_plan,omitempty"`
}

func texts(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// GET /shopping/menu?days=N&from=YYYY-MM-DD — что попадёт в список, если добавить N дней с from (нет — с сегодня).
func (h *HelperHandler) GetMenuPlan(c *gin.Context) {
	n, ok := menuDays(c.DefaultQuery("days", "4"))
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "days must be 1..7"})
		return
	}
	from, ok := h.menuFrom(c, c.Query("from"))
	if !ok {
		return
	}
	if !from.IsZero() {
		shopping.EnsureFrom(h.db, h.orgID(c), from, n)
	}
	h.shopFresh(c)
	uid := currentUserID(c)
	p, err := shopping.PreviewFrom(h.db, h.orgID(c), &uid, from, n)
	if !h.shopOK(c, err) {
		return
	}
	var ids []uint
	for _, d := range p.Days {
		if d.AddedBy != nil {
			ids = append(ids, *d.AddedBy)
		}
	}
	names := shopping.Names(h.db, h.orgID(c), ids)
	days := make([]planDay, 0, len(p.Days))
	for _, d := range p.Days {
		v := planDay{Date: d.Date, Dishes: d.Dishes, Meals: d.Meals, WaitingPlan: d.Waiting}
		if d.Added {
			v.Added = &addedView{At: d.AddedAt}
			if d.AddedBy != nil {
				v.Added.ByName = names[*d.AddedBy]
			}
		}
		days = append(days, v)
	}
	orNone := func(p []quantity.Part) []quantity.Part {
		if p == nil {
			return []quantity.Part{}
		}
		return p
	}
	add := make([]gin.H, 0, len(p.Add))
	for _, x := range p.Add {
		add = append(add, gin.H{"item": x.Item, "quantity": x.Quantity, "parts": orNone(x.Parts)})
	}
	more := make([]gin.H, 0, len(p.More))
	for _, x := range p.More {
		more = append(more, gin.H{"item": x.Item, "parts": orNone(x.Parts), "prev_parts": orNone(x.PrevParts)})
	}
	noProducts := p.NoProducts
	if noProducts == nil {
		noProducts = []shopping.DishRef{}
	}
	covered := p.Covered
	if covered == nil {
		covered = []shopping.Covered{}
	}
	// empty — почему добавить нечего: no_meals / no_recipes / no_products, "" — есть что добавить или всё уже добавлено.
	// changed_days — уже добавленные дни, где меню выросло (они есть и в new_days); changed_products — сколько продуктов
	// это добавит или увеличит; covered — вписанное руками покрывает меню (в списке большее, а не сумма).
	c.JSON(http.StatusOK, gin.H{"from": p.From, "to": p.To, "days": days, "new_days": texts(p.NewDays), "add": add, "more": more,
		"bought": texts(p.Bought), "pantry": texts(p.Pantry), "no_products": noProducts, "empty": p.Empty,
		"changed_days": texts(p.ChangedDays), "changed_products": p.Grown, "covered": covered})
}

// POST /shopping/menu {days, from?, op_id}
func (h *HelperHandler) AddMenuDays(c *gin.Context) {
	var body struct {
		Days int    `json:"days"`
		From string `json:"from"`
		OpID string `json:"op_id"`
	}
	if !bindOp(c, &body, func() string { return body.OpID }) {
		return
	}
	if body.Days < 1 || body.Days > shopping.MaxDays {
		c.JSON(http.StatusBadRequest, gin.H{"error": "days must be 1..7"})
		return
	}
	from, ok := h.menuFrom(c, body.From)
	if !ok {
		return
	}
	if !from.IsZero() {
		shopping.EnsureFrom(h.db, h.orgID(c), from, body.Days)
	}
	h.shopFresh(c)
	var days []string
	if h.shopDo(c, func(s *shopping.Session) (err error) {
		days, err = s.CollectOnce(body.OpID, from, body.Days)
		return err
	}) {
		c.JSON(http.StatusOK, gin.H{"added_days": texts(days)})
	}
}

// POST /shopping/pantry {item}
func (h *HelperHandler) TakeFromPantry(c *gin.Context) {
	var body struct {
		Item string `json:"item"`
	}
	if !bindOp(c, &body, nil) {
		return
	}
	var it models.ShoppingListItem
	if h.shopDo(c, func(s *shopping.Session) (err error) {
		it, err = s.TakePantry(body.Item)
		return err
	}) {
		c.JSON(http.StatusOK, shopping.View(h.db, it))
	}
}

// bindOptional — тело может быть пустым (сборки 3–5).
func bindOptional(c *gin.Context, body any) bool {
	if err := c.ShouldBindJSON(body); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return false
	}
	return true
}
