package shopping

import (
	"errors"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/quantity"
)

// Что видит приложение (договор — docs/work/shopping/PRD.md во фронте).

type DishView struct {
	Recipe string `json:"recipe"`
	Date   string `json:"date"`
}

type ItemView struct {
	ID                uint            `json:"id"`
	Item              string          `json:"item"`
	Category          string          `json:"category"` // отдел магазина: menu.Departments или "other"
	Quantity          string          `json:"quantity"`
	Parts             []quantity.Part `json:"parts"`
	FromMenu          bool            `json:"from_menu"`
	Dishes            []DishView      `json:"dishes"`
	ByName            string          `json:"by_name"`
	ByUserID          *uint           `json:"by_user_id"`
	CreatedAt         time.Time       `json:"created_at"`
	Purchased         bool            `json:"purchased"`
	PurchasedAt       *time.Time      `json:"purchased_at"`
	PurchasedByName   string          `json:"purchased_by_name"`
	PurchasedByUserID *uint           `json:"purchased_by_user_id"`
	Lang              string          `json:"lang,omitempty"` // язык названия (models/lang.go); нет — неизвестен
	// Только у пунктов блока «Блюда уже прошли» (ListView.Past): когда попал в блок и когда уйдёт сам.
	PastAt    *time.Time `json:"past_at,omitempty"`
	PastUntil *time.Time `json:"past_until,omitempty"`
	// Equipment — посуда, которую купить предложила готовка впрок; у обычной покупки поля нет.
	Equipment *EquipmentView `json:"equipment,omitempty"`
}

// EquipmentView — что за посуда: {"code": "pot", "size": 8}.
type EquipmentView struct {
	Code string `json:"code"`
	Size int    `json:"size"`
}

// EquipmentAsk — «Кастрюля на 8 л теперь есть?»: купили, а про «Кухню» не ответили.
type EquipmentAsk struct {
	ItemID uint `json:"item_id"`
	EquipmentView
}

type ChangeView struct {
	Kind         string          `json:"kind"` // added | quantity | removed
	Item         ItemView        `json:"item"`
	ByName       string          `json:"by_name"`
	At           time.Time       `json:"at"`
	PrevQuantity string          `json:"prev_quantity"`
	PrevParts    []quantity.Part `json:"prev_parts"`
}

type TripView struct {
	StartedAt time.Time `json:"started_at"`
}

type ListView struct {
	Items []ItemView `json:"items"`
	// Past — блок «Блюда уже прошли»: не куплены, а все их блюда прошли. Не входят в items, «Купить · N» и поход.
	Past    []ItemView   `json:"past"`
	Changes []ChangeView `json:"changes"`
	Trip    *TripView    `json:"trip"`
	Pantry  []string     `json:"pantry"`
	Me      uint         `json:"me"`
	// EquipmentAsk — о какой посуде спросить; заполняет обработчик и только тем, кто правит «Кухню».
	EquipmentAsk []EquipmentAsk `json:"equipment_ask"`
}

// Names — как людей зовут в этом доме (имя в команде, иначе из аккаунта; пусто → часть email до @).
func Names(db *gorm.DB, org uint, ids []uint) map[uint]string {
	out := map[uint]string{}
	if len(ids) == 0 {
		return out
	}
	var users []models.User
	db.Where("id IN ?", ids).Find(&users)
	for _, u := range users {
		name := strings.TrimSpace(u.Name)
		if name == "" {
			name = strings.Split(u.Email, "@")[0]
		}
		out[u.ID] = name
	}
	var named []models.Membership
	db.Select("user_id", "display_name").Where("organization_id = ? AND user_id IN ? AND display_name <> ''", org, ids).Find(&named)
	for _, m := range named {
		out[m.UserID] = m.DisplayName
	}
	return out
}

// Name — имя одного человека ("" — неизвестно).
func Name(db *gorm.DB, org uint, id *uint) string {
	if id == nil || *id == 0 {
		return ""
	}
	return Names(db, org, []uint{*id})[*id]
}

func namesFor(db *gorm.DB, org uint, items []models.ShoppingListItem, more ...*uint) map[uint]string {
	seen := map[uint]bool{}
	add := func(p *uint) {
		if p != nil && *p != 0 {
			seen[*p] = true
		}
	}
	for _, it := range items {
		add(it.AddedByUserID)
		add(it.PurchasedByUserID)
		add(it.RemovedByUserID)
	}
	for _, p := range more {
		add(p)
	}
	ids := make([]uint, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	return Names(db, org, ids)
}

func nameIn(names map[uint]string, id *uint) string {
	if id == nil {
		return ""
	}
	return names[*id]
}

func parts(q string) []quantity.Part {
	if p := quantity.Parse(q); p != nil {
		return p
	}
	return []quantity.Part{}
}

func view(it models.ShoppingListItem, names map[uint]string) ItemView {
	v := ItemView{ID: it.ID, Item: it.Item, Category: DeptOut(it.Category), Quantity: it.Quantity, Parts: parts(it.Quantity), FromMenu: it.FromMenu, Dishes: []DishView{},
		ByName: nameIn(names, it.AddedByUserID), ByUserID: it.AddedByUserID, CreatedAt: it.CreatedAt, Purchased: it.Purchased,
		PurchasedAt: it.PurchasedAt, PurchasedByName: nameIn(names, it.PurchasedByUserID), PurchasedByUserID: it.PurchasedByUserID,
		Lang: models.LangStr(it.Lang)}
	if it.PastAt != nil {
		until := it.PastAt.Add(PastKeep)
		v.PastAt, v.PastUntil = it.PastAt, &until
	}
	if code, size, ok := it.EquipmentSize(); ok {
		v.Equipment = &EquipmentView{Code: code, Size: size}
	}
	seen := map[DishView]bool{}
	for _, src := range menu.DecodeSources(it.Sources) {
		d := DishView{Recipe: src.Recipe, Date: src.Date}
		if !src.Removed && !seen[d] {
			seen[d] = true
			v.Dishes = append(v.Dishes, d)
		}
	}
	return v
}

// PlainView — пункт без имён людей.
func PlainView(it models.ShoppingListItem) ItemView { return view(it, nil) }

// View — один пункт.
func View(db *gorm.DB, it models.ShoppingListItem) ItemView {
	return view(it, namesFor(db, it.OrganizationID, []models.ShoppingListItem{it}))
}

// LiveID — номер живого списка; нет — создаёт.
func LiveID(db *gorm.DB, org uint, actor uint) (uint, error) {
	var id uint
	if err := db.Model(&models.ShoppingList{}).Select("id").Where("organization_id = ? AND status = ?", org, models.ShoppingListOpen).
		Scan(&id).Error; err != nil || id != 0 {
		return id, err
	}
	err := Do(db, org, &actor, func(s *Session) error {
		id = s.Live.ID
		return nil
	})
	return id, err
}

// Live — активные пункты по порядку, без блока «Блюда уже прошли».
func Live(db *gorm.DB, org uint, actor uint) ([]models.ShoppingListItem, error) {
	items, _, err := LiveAndPast(db, org, actor)
	return items, err
}

// LiveAndPast — активные пункты и отдельно блок «Блюда уже прошли», одним чтением.
func LiveAndPast(db *gorm.DB, org uint, actor uint) (items, past []models.ShoppingListItem, err error) {
	id, err := LiveID(db, org, actor)
	if err != nil {
		return nil, nil, err
	}
	var rows []*models.ShoppingListItem
	if err := db.Where("list_id = ?", id).Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	items, past = []models.ShoppingListItem{}, []models.ShoppingListItem{}
	for _, it := range sorted(rows) {
		if it.PastAt != nil {
			past = append(past, it)
		} else {
			items = append(items, it)
		}
	}
	return items, past, nil
}

// Get — живой список глазами человека me. Читает одним снимком: список и «Изменения» не расходятся.
func Get(db *gorm.DB, org, me uint) (ListView, error) {
	v := ListView{Items: []ItemView{}, Past: []ItemView{}, Changes: []ChangeView{}, Me: me, EquipmentAsk: []EquipmentAsk{}}
	items, past, err := LiveAndPast(db, org, me)
	if err != nil {
		return v, err
	}
	names := namesFor(db, org, append(append([]models.ShoppingListItem{}, items...), past...))
	for _, it := range items {
		v.Items = append(v.Items, view(it, names))
	}
	for _, it := range past {
		v.Past = append(v.Past, view(it, names))
	}
	if v.Pantry, err = Pantry(db, org, items); err != nil {
		return v, err
	}
	var trip models.ShoppingTrip
	err = db.Where("organization_id = ? AND user_id = ?", org, me).First(&trip).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	v.Trip = &TripView{StartedAt: trip.StartedAt}
	v.Changes, err = changes(db, org, me, trip.StartedAt, items)
	return v, err
}

// changes — что другие изменили с начала похода. Отмеченное из «Изменений» уходит.
func changes(db *gorm.DB, org, me uint, since time.Time, items []models.ShoppingListItem) ([]ChangeView, error) {
	var events []models.ShoppingEvent
	if err := db.Where("organization_id = ? AND created_at > ? AND (user_id IS NULL OR user_id <> ?)", org, since, me).
		Order("created_at, id").Find(&events).Error; err != nil {
		return nil, err
	}
	var gone []models.ShoppingListItem
	// Блок «Блюда уже прошли» в походе не виден: и его уборка — не «Изменения».
	if err := db.Where(`organization_id = ? AND removed_at > ? AND created_at <= ? AND (removed_by_user_id IS NULL OR removed_by_user_id <> ?)
		AND (removed_reason IS NULL OR removed_reason <> ?)`, org, since, since, me, ReasonPast).Find(&gone).Error; err != nil {
		return nil, err
	}
	people := []*uint{}
	first := map[uint]models.ShoppingEvent{}
	last := map[uint]models.ShoppingEvent{}
	for _, e := range events {
		if _, ok := first[e.ItemID]; !ok {
			first[e.ItemID] = e
		}
		last[e.ItemID] = e
		people = append(people, e.UserID)
	}
	names := namesFor(db, org, append(append([]models.ShoppingListItem{}, items...), gone...), people...)
	out := []ChangeView{}
	for _, it := range items {
		if it.Purchased {
			continue
		}
		if it.CreatedAt.After(since) && (it.AddedByUserID == nil || *it.AddedByUserID != me) {
			out = append(out, ChangeView{Kind: "added", Item: view(it, names), ByName: nameIn(names, it.AddedByUserID), At: it.CreatedAt,
				PrevParts: []quantity.Part{}})
			continue
		}
		e, ok := last[it.ID]
		if !ok {
			continue
		}
		prev := first[it.ID].PrevQuantity
		if quantity.Equal(quantity.Parse(prev), quantity.Parse(it.Quantity)) { // вернули как было
			continue
		}
		out = append(out, ChangeView{Kind: "quantity", Item: view(it, names), ByName: nameIn(names, e.UserID), At: e.CreatedAt,
			PrevQuantity: prev, PrevParts: parts(prev)})
	}
	for _, it := range gone {
		out = append(out, ChangeView{Kind: "removed", Item: view(it, names), ByName: nameIn(names, it.RemovedByUserID), At: *it.RemovedAt,
			PrevParts: []quantity.Part{}})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	return out, nil
}

// ── История ──────────────────────────────────────────────────────────────────

type TripRow struct {
	ID         uint      `json:"id"`
	FinishedAt time.Time `json:"finished_at"`
	ByName     string    `json:"by_name"`
	Bought     int       `json:"bought"`
	Total      int       `json:"total"`
	Names      []string  `json:"names"`
}

type TripDetail struct {
	ID         uint       `json:"id"`
	FinishedAt time.Time  `json:"finished_at"`
	ByName     string     `json:"by_name"`
	Bought     int        `json:"bought"`
	Total      int        `json:"total"`
	MenuFrom   string     `json:"menu_from"`
	MenuTo     string     `json:"menu_to"`
	Menu       []ItemView `json:"menu"`
	Other      []ItemView `json:"other"`
	Left       []ItemView `json:"left"`
}

const (
	historyPage  = 30
	historyNames = 5
)

func finishedAt(l models.ShoppingList) time.Time {
	if l.ClosedAt != nil {
		return *l.ClosedAt
	}
	return l.UpdatedAt
}

// History — походы, новые сверху; before — номер последнего уже показанного (0 — с начала).
func History(db *gorm.DB, org, before uint) ([]TripRow, error) {
	q := db.Where("organization_id = ? AND status = ?", org, models.ShoppingListClosed)
	if before != 0 {
		var l models.ShoppingList
		err := db.Where("organization_id = ? AND status = ?", org, models.ShoppingListClosed).First(&l, before).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		q = q.Where("(COALESCE(closed_at, updated_at), id) < (?, ?)", finishedAt(l), l.ID)
	}
	var lists []models.ShoppingList
	if err := q.Order("COALESCE(closed_at, updated_at) DESC, id DESC").Limit(historyPage).Find(&lists).Error; err != nil {
		return nil, err
	}
	out := make([]TripRow, 0, len(lists))
	if len(lists) == 0 {
		return out, nil
	}
	ids := []uint{}
	people := []*uint{}
	for _, l := range lists {
		ids = append(ids, l.ID)
		people = append(people, l.ClosedByUserID)
	}
	var items []models.ShoppingListItem
	if err := db.Select("id", "list_id", "item", "purchased").Where("list_id IN ?", ids).Order("position, id").Find(&items).Error; err != nil {
		return nil, err
	}
	names := namesFor(db, org, nil, people...)
	at := map[uint]int{}
	for _, l := range lists {
		at[l.ID] = len(out)
		out = append(out, TripRow{ID: l.ID, FinishedAt: finishedAt(l), ByName: nameIn(names, l.ClosedByUserID), Names: []string{}})
	}
	for _, it := range items {
		r := &out[at[*it.ListID]]
		r.Total++
		if it.Purchased {
			r.Bought++
			if len(r.Names) < historyNames {
				r.Names = append(r.Names, it.Item)
			}
		}
	}
	return out, nil
}

// Trip — один поход.
func Trip(db *gorm.DB, org, id uint) (TripDetail, error) {
	d := TripDetail{Menu: []ItemView{}, Other: []ItemView{}, Left: []ItemView{}}
	var l models.ShoppingList
	err := db.Where("organization_id = ? AND status = ?", org, models.ShoppingListClosed).
		Preload("Items", func(db *gorm.DB) *gorm.DB { return db.Order("position, id") }).First(&l, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, err
	}
	names := namesFor(db, org, l.Items, l.ClosedByUserID)
	d.ID, d.FinishedAt, d.ByName, d.MenuFrom, d.MenuTo = l.ID, finishedAt(l), nameIn(names, l.ClosedByUserID), l.MenuFrom, l.MenuTo
	var mine []*models.ShoppingListItem
	for i := range l.Items {
		it := l.Items[i]
		d.Total++
		switch v := view(it, names); {
		case !it.Purchased:
			d.Left = append(d.Left, v)
		case it.FromMenu:
			d.Bought++
			d.Menu = append(d.Menu, v)
			mine = append(mine, &l.Items[i])
		default:
			d.Bought++
			d.Other = append(d.Other, v)
		}
	}
	if from, to := menuDates(mine); from != "" {
		d.MenuFrom, d.MenuTo = from, to
	}
	return d, nil
}
