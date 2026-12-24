// Package shopping — один живой список покупок на дом, походы, меню и память дома.
//
// Живой список — строка shopping_lists со статусом open, ровно одна на дом. Все изменения идут под её блокировкой
// (Session), поэтому две отметки, два добавления или правка и подстройка под меню не разъезжаются.
// Поход — закрытая строка shopping_lists: туда переезжает купленное, а некупленное остаётся (в историю — копии).
package shopping

import (
	"errors"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/quantity"
)

var (
	ErrNotFound = errors.New("not found")
	ErrNotHere  = errors.New("not a member of this home anymore")
	ErrEmpty    = errors.New("item is required")
	ErrTooLong  = errors.New("quantity is too long")
	ErrOpReused = errors.New("op_id was already used for another request")
)

// TakenError — пункт уже отметил другой человек (или купил и закончил поход).
type TakenError struct{ UserID *uint }

func (*TakenError) Error() string { return "already in someone else's cart" }

// ExistsError — такое название уже в списке.
type ExistsError struct{ Item models.ShoppingListItem }

func (*ExistsError) Error() string { return "already in the list" }

// Session — работа со списком дома под блокировкой. Actor — кто меняет (nil — сервер сам).
type Session struct {
	tx    *gorm.DB
	Org   uint
	Actor *uint
	Now   time.Time
	Live  models.ShoppingList

	items []*models.ShoppingListItem // активные: и некупленные, и в корзинах
	depts map[string]string          // отделы, выбранные домом (ключ продукта → отдел); nil — ещё не читали
	langs map[uint]*string           // язык рецепта блюда меню (dish_id → lang), чтобы не читать дважды
	// covered — пункты, где ручное количество покрыло меню при пересчёте (собирает Collect; nil — не собираем).
	covered map[uint]Covered
}

// authorLang — язык того, кто пишет название (models/lang.go); сервер сам — неизвестен.
func (s *Session) authorLang() *string { return models.AuthorLangPtr(s.tx, s.Actor) }

// dishLang — язык названия, собранного из меню: язык рецепта блюда (ShoppingMenuDish), nil — неизвестен.
func (s *Session) dishLang(dishID uint) *string {
	if l, ok := s.langs[dishID]; ok {
		return l
	}
	if s.langs == nil {
		s.langs = map[uint]*string{}
	}
	var r models.Recipe
	err := s.tx.Model(&models.Recipe{}).Select("recipes.id", "recipes.lang").
		Joins("JOIN shopping_menu_dishes d ON d.recipe_id = recipes.id").Where("d.id = ?", dishID).Take(&r).Error
	if err != nil {
		r.Lang = nil
	}
	s.langs[dishID] = r.Lang
	return r.Lang
}

// Do выполняет fn под блокировкой живого списка; списка ещё нет — создаёт.
func Do(db *gorm.DB, org uint, actor *uint, fn func(*Session) error) error {
	return db.Transaction(func(tx *gorm.DB) error {
		s, err := open(tx, org, actor)
		if err != nil {
			return err
		}
		return fn(s)
	})
}

func open(tx *gorm.DB, org uint, actor *uint) (*Session, error) {
	s := &Session{tx: tx, Org: org, Actor: actor, Now: clock.Now()}
	if err := s.lock(); err != nil {
		return nil, err
	}
	// Пока ждали блокировку, человека могли убрать из дома или он удалил аккаунт.
	if actor != nil {
		var n int64
		if err := tx.Model(&models.Membership{}).Where("organization_id = ? AND user_id = ? AND status = ?", org, *actor,
			models.MembershipActive).Count(&n).Error; err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, ErrNotHere
		}
	}
	return s, s.load()
}

func (s *Session) lock() error {
	find := func() error {
		return s.tx.Raw("SELECT * FROM shopping_lists WHERE organization_id = ? AND status = ? FOR UPDATE",
			s.Org, models.ShoppingListOpen).Scan(&s.Live).Error
	}
	if err := find(); err != nil || s.Live.ID != 0 {
		return err
	}
	var by uint
	if s.Actor != nil {
		by = *s.Actor
	}
	// FOR SHARE: дом, который прямо сейчас удаляют, нового списка не получит.
	if err := s.tx.Exec(`INSERT INTO shopping_lists (organization_id, list_date, status, created_by_user_id, sent_at, viewed_at, created_at, updated_at)
		SELECT id, ?, ?, ?, ?, ?, ?, ? FROM organizations WHERE id = ? FOR SHARE
		ON CONFLICT (organization_id) WHERE status = 'open' DO NOTHING`,
		clock.OrgToday(s.tx, s.Org).Format(dateFormat), models.ShoppingListOpen, by, s.Now, s.Now, s.Now, s.Now, s.Org).Error; err != nil {
		return err
	}
	if err := find(); err != nil {
		return err
	}
	if s.Live.ID == 0 {
		return ErrNotFound
	}
	return nil
}

const dateFormat = "2006-01-02"

func (s *Session) load() error {
	s.items = nil
	if err := s.tx.Where("list_id = ?", s.Live.ID).Order("id ASC").Find(&s.items).Error; err != nil {
		return err
	}
	// Пункт, который не держится ни на одном блюде: вписан прежней версией сервера во время выкатки или собран из меню
	// давно. Его количество — человеческое: подстройка прибавляет к нему, а не переписывает его.
	var linked []uint
	if err := s.tx.Model(&models.ShoppingNeed{}).Where("organization_id = ? AND item_id IS NOT NULL", s.Org).
		Distinct().Pluck("item_id", &linked).Error; err != nil {
		return err
	}
	has := map[uint]bool{}
	for _, id := range linked {
		has[id] = true
	}
	for _, it := range s.items {
		if !it.Manual && !it.Edited && it.PastAt == nil && !has[it.ID] { // у пункта блока «Блюда уже прошли» долей нет нарочно
			it.Manual, it.ManualQty = true, it.Quantity
		}
	}
	return nil
}

func (s *Session) save(it *models.ShoppingListItem) error { return s.tx.Save(it).Error }

func (s *Session) active(id uint) *models.ShoppingListItem {
	for _, it := range s.items {
		if it.ID == id {
			return it
		}
	}
	return nil
}

// same — некупленный пункт с таким же названием (то, что уже в корзине, не считается: нужно ещё).
func (s *Session) same(key string) *models.ShoppingListItem {
	for _, it := range s.items {
		if !it.Purchased && menu.Key(it.Item) == key {
			return it
		}
	}
	return nil
}

// sameFood — то же для меню: продукт не складывается с посудой, как бы её ни переименовали.
func (s *Session) sameFood(key string) *models.ShoppingListItem {
	for _, it := range s.items {
		if !it.Purchased && it.Equipment == "" && menu.Key(it.Item) == key {
			return it
		}
	}
	return nil
}

// drop — убрать из активных (в памяти).
func (s *Session) drop(it *models.ShoppingListItem) {
	for i, x := range s.items {
		if x.ID == it.ID {
			s.items = append(s.items[:i:i], s.items[i+1:]...)
			return
		}
	}
}

// Обрезаем то, что не бывает названием продукта.
const (
	maxItem = 200
	maxQty  = 100
	maxSum  = 400 // сложенное количество
)

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, "\x00", "")), " ")
	if r := []rune(s); len(r) > max {
		s = strings.TrimSpace(string(r[:max]))
	}
	return s
}

// sameUser — тот же человек (nil — неизвестно кто).
func sameUser(a, b *uint) bool { return a != nil && b != nil && *a == *b }

// setAmounts — поля, по которым пункты из меню показывают сборки 3–5: одно число в граммах, миллилитрах или штуках.
func setAmounts(it *models.ShoppingListItem) {
	it.NeedAmount, it.BuyAmount, it.Unit = 0, 0, ""
	if p := quantity.Parse(it.Quantity); it.FromMenu && len(p) == 1 && p[0].Amount > 0 {
		if b := quantity.Base(p[0]); len(b.Unit) <= 16 {
			it.NeedAmount, it.BuyAmount, it.Unit = b.Amount, b.Amount, b.Unit
		}
	}
}

// setQuantity меняет количество и пишет событие для «Изменений» у тех, кто в магазине.
func (s *Session) setQuantity(it *models.ShoppingListItem, q string) error {
	prev := it.Quantity
	it.Quantity = q
	setAmounts(it)
	if it.ID == 0 || quantity.Equal(quantity.Parse(prev), quantity.Parse(q)) {
		return nil
	}
	return s.tx.Create(&models.ShoppingEvent{OrganizationID: s.Org, ItemID: it.ID, UserID: s.Actor, PrevQuantity: prev, CreatedAt: s.Now}).Error
}

// remove — пункт уходит из списка. auto — убрала подстройка под меню.
func (s *Session) remove(it *models.ShoppingListItem, auto bool) error {
	return s.removeWhy(it, auto, "")
}

// removeWhy — то же с причиной (ReasonPast). Убрал сервер сам — автора нет.
func (s *Session) removeWhy(it *models.ShoppingListItem, auto bool, reason string) error {
	by := s.Actor
	if auto && reason != "" {
		by = nil
	}
	it.ListID, it.RemovedAt, it.RemovedByUserID, it.RemovedAuto, it.RemovedReason = nil, &s.Now, by, auto, reason
	it.PastAt = nil
	it.Purchased, it.PurchasedAt, it.PurchasedByUserID = false, nil, nil
	s.drop(it)
	return s.save(it)
}

// revive — убранный пункт снова в списке.
func (s *Session) revive(it *models.ShoppingListItem) {
	it.ListID, it.RemovedAt, it.RemovedByUserID, it.RemovedAuto, it.RemovedReason, it.PastAt = &s.Live.ID, nil, nil, false, "", nil
	it.Category = s.itemCategory(it) // вернулся после смены словаря или выбора отдела — отдел нынешний
	s.items = append(s.items, it)
}

// roleAdded — поле added_by сборок 3–5.
func (s *Session) roleAdded() string {
	if s.Actor == nil {
		return "menu"
	}
	var m models.Membership
	s.tx.Select("role").Where("organization_id = ? AND user_id = ?", s.Org, *s.Actor).First(&m)
	if m.Role == models.RoleHelper {
		return "helper"
	}
	return "admin"
}

// Add — «+»: новый пункт. Такой уже есть — merge складывает количество, иначе ExistsError.
// opID — повтор запроса возвращает тот же пункт. created — пункт появился.
func (s *Session) Add(opID, name, qty string, merge bool) (it models.ShoppingListItem, created bool, err error) {
	if opID != "" {
		if op, ok, err := s.op(opID); err != nil {
			return it, false, err
		} else if ok {
			if op.ItemID == nil || op.Kind != "add" {
				return it, false, ErrOpReused
			}
			err := s.tx.Where("organization_id = ?", s.Org).First(&it, *op.ItemID).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				err = ErrNotFound
			}
			return it, false, err
		}
	}
	name, qty = oneLine(name, maxItem), oneLine(qty, maxQty)
	if menu.Key(name) == "" {
		return it, false, ErrEmpty
	}
	p := s.same(menu.Key(name))
	if p != nil && p.PastAt != nil { // в блоке «Блюда уже прошли»: вписали снова — нужен, с этим количеством
		if err := s.unpast(p, qty); err != nil {
			return it, false, err
		}
		if err := s.save(p); err != nil {
			return it, false, err
		}
		if opID != "" {
			if err := s.saveOp(opID, "add", &p.ID, ""); err != nil {
				return it, false, err
			}
		}
		return *p, true, nil
	}
	if p != nil && !merge {
		return it, false, &ExistsError{Item: *p}
	}
	if p != nil {
		p.ManualQty = quantity.Format(quantity.Sum(quantity.Parse(p.ManualQty), quantity.Parse(qty)))
		p.Manual = true
		if qty != "" {
			sum := quantity.Format(quantity.Sum(quantity.Parse(p.Quantity), quantity.Parse(qty)))
			if len([]rune(sum)) > maxSum {
				return it, false, ErrTooLong
			}
			if err := s.setQuantity(p, sum); err != nil {
				return it, false, err
			}
		}
		if err := s.save(p); err != nil {
			return it, false, err
		}
	} else {
		if p, err = s.create(name, qty, ""); err != nil {
			return it, false, err
		}
		created = true
	}
	if opID != "" {
		if err := s.saveOp(opID, "add", &p.ID, ""); err != nil {
			return it, false, err
		}
	}
	return *p, created, nil
}

// create — новый ручной пункт. equipment — посуда для «Кухни» (models.PotEquipment); пусто — обычная покупка.
func (s *Session) create(name, qty, equipment string) (*models.ShoppingListItem, error) {
	at := s.Now
	p := &models.ShoppingListItem{OrganizationID: s.Org, ListID: &s.Live.ID, Item: name, Quantity: qty, ManualQty: qty, Manual: true,
		AddedBy: s.roleAdded(), AddedByUserID: s.Actor, SortAt: &at, CreatedAt: s.Now, Lang: s.authorLang(), Equipment: equipment}
	p.Category = s.itemCategory(p)
	if err := s.tx.Create(p).Error; err != nil {
		return nil, err
	}
	s.items = append(s.items, p)
	return p, nil
}

// Edit — правка названия и количества; пишутся только переданные поля. Правленое руками меню больше не трогает.
func (s *Session) Edit(id uint, name, qty *string) (models.ShoppingListItem, error) {
	it := s.active(id)
	if it == nil {
		return models.ShoppingListItem{}, ErrNotFound
	}
	if it.PastAt != nil { // правят пункт блока «Блюда уже прошли» — значит, он нужен
		if err := s.unpast(it, it.Quantity); err != nil {
			return models.ShoppingListItem{}, err
		}
	}
	if name != nil {
		n := oneLine(*name, maxItem)
		if menu.Key(n) == "" {
			return models.ShoppingListItem{}, ErrEmpty
		}
		if n != it.Item {
			keep := s.chosen(it.Item) // отдел, выбранный руками, переименование не сбивает
			it.Item, it.Edited = n, it.Edited || it.FromMenu
			if !keep {
				it.Category = s.itemCategory(it)
			}
			it.Lang = s.authorLang() // название написано заново
		}
	}
	if qty != nil {
		if q := oneLine(*qty, maxQty); q != it.Quantity {
			if err := s.setQuantity(it, q); err != nil {
				return models.ShoppingListItem{}, err
			}
			it.ManualQty, it.Edited = q, it.Edited || it.FromMenu
		}
	}
	return *it, s.save(it)
}

// Delete — смахнули. Чужое из корзины не удаляем; уже удалённое — не ошибка.
func (s *Session) Delete(id uint) error {
	it := s.active(id)
	if it == nil {
		var n int64
		if err := s.tx.Model(&models.ShoppingListItem{}).Where("id = ? AND organization_id = ? AND removed_at IS NOT NULL", id, s.Org).
			Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		return ErrNotFound
	}
	if it.Purchased && it.PurchasedByUserID != nil && !sameUser(it.PurchasedByUserID, s.Actor) {
		return &TakenError{UserID: it.PurchasedByUserID}
	}
	if it.PastAt != nil { // блюда прошли — это не «дома есть»
		return s.removeWhy(it, false, ReasonPast)
	}
	if it.FromMenu && !it.Purchased {
		if err := s.forgotten(it); err != nil {
			return err
		}
	}
	return s.remove(it, false)
}

// Items — активные пункты (и блок «Блюда уже прошли») в том порядке, как показывать: новое сверху, один сбор вместе;
// в корзине — внизу.
func (s *Session) Items() []models.ShoppingListItem { return sorted(s.items) }

func sorted(items []*models.ShoppingListItem) []models.ShoppingListItem {
	out := make([]models.ShoppingListItem, 0, len(items))
	for _, it := range items {
		out = append(out, *it)
	}
	at := func(p *time.Time, def time.Time) time.Time {
		if p != nil {
			return *p
		}
		return def
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Purchased != b.Purchased {
			return b.Purchased
		}
		if a.Purchased {
			if x, y := at(a.PurchasedAt, a.CreatedAt), at(b.PurchasedAt, b.CreatedAt); !x.Equal(y) {
				return x.After(y)
			}
		} else if x, y := at(a.SortAt, a.CreatedAt), at(b.SortAt, b.CreatedAt); !x.Equal(y) {
			return x.After(y)
		}
		if a.Position != b.Position {
			return a.Position < b.Position
		}
		return a.ID > b.ID
	})
	return out
}

// ── Повторы запросов ─────────────────────────────────────────────────────────

func (s *Session) op(id string) (models.ShoppingOp, bool, error) {
	var op models.ShoppingOp
	if s.Actor == nil {
		return op, false, nil
	}
	err := s.tx.Where("organization_id = ? AND user_id = ? AND op_id = ?", s.Org, *s.Actor, id).First(&op).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return op, false, nil
	}
	return op, err == nil, err
}

func (s *Session) saveOp(id, kind string, item *uint, result string) error {
	if s.Actor == nil {
		return nil
	}
	return s.tx.Create(&models.ShoppingOp{OrganizationID: s.Org, UserID: *s.Actor, OpID: id, Kind: kind, ItemID: item,
		Result: result, CreatedAt: s.Now}).Error
}

// ValidOpID — uuid или похожее: короткое, без пробелов.
func ValidOpID(id string) bool {
	return id != "" && len(id) <= 64 && !strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' || r > '~' })
}
