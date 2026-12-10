package shopping

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/quantity"
)

// Migrate — открытые списки и черновики сливаются в один живой список на дом; уникальность — на уровне базы.
// Таблицы закрыты от записи до конца транзакции: старый сервер, который ещё отвечает во время выкатки, ждёт.
func Migrate(tx *gorm.DB) error {
	if err := lockTables(tx); err != nil {
		return err
	}
	// Пункты, которые вписали руками: подстройка под меню их не убирает.
	if err := tx.Exec(`UPDATE shopping_list_items SET manual = true, manual_qty = COALESCE(quantity, '')
		WHERE NOT COALESCE(from_menu, false) AND list_id IN (SELECT id FROM shopping_lists WHERE status IN ('draft', 'open'))`).Error; err != nil {
		return err
	}
	var orgs []uint
	if err := tx.Raw("SELECT DISTINCT organization_id FROM shopping_lists ORDER BY 1").Scan(&orgs).Error; err != nil {
		return err
	}
	for _, org := range orgs {
		if err := Merge(tx, org); err != nil {
			return fmt.Errorf("дом %d: %w", org, err)
		}
		if err := recordOld(tx, org); err != nil {
			return fmt.Errorf("дом %d, меню: %w", org, err)
		}
	}
	return tx.Exec("CREATE UNIQUE INDEX IF NOT EXISTS idx_shopping_lists_live ON shopping_lists (organization_id) WHERE status = 'open'").Error
}

// lockTables — прежний сервер пишет эти таблицы в разном порядке, и ожидание может замкнуться: тогда отпускаем и пробуем
// снова (точка сохранения), а не роняем старт.
func lockTables(tx *gorm.DB) error {
	var err error
	for i := 0; i < 10; i++ {
		err = tx.Transaction(func(sp *gorm.DB) error {
			return sp.Exec("LOCK TABLE shopping_lists, shopping_list_items IN SHARE ROW EXCLUSIVE MODE").Error
		})
		var pg *pgconn.PgError
		if err == nil || !errors.As(err, &pg) || pg.Code != "40P01" {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return err
}

// Merge сливает открытые списки и черновики дома в живой. Одинаковое складывается, купленное — в закрытые записи
// (по одной на список), прежние списки остаются строками со статусом merged. Можно повторять.
func Merge(tx *gorm.DB, org uint) error {
	var lists []models.ShoppingList
	if err := tx.Where(`organization_id = ? AND (status IN ? OR (status = ? AND EXISTS
		(SELECT 1 FROM shopping_list_items i WHERE i.list_id = shopping_lists.id)))`, org,
		[]string{models.ShoppingListOpen, models.ShoppingListDraft}, models.ShoppingListMerged).
		Order("CASE status WHEN 'open' THEN 0 WHEN 'draft' THEN 1 ELSE 2 END, id").Find(&lists).Error; err != nil {
		return err
	}
	if len(lists) == 0 {
		return nil
	}
	live := lists[0]
	now := clock.Now()
	if live.Status != models.ShoppingListOpen {
		if err := tx.Model(&models.ShoppingList{}).Where("id = ?", live.ID).
			Updates(map[string]any{"status": models.ShoppingListOpen, "sent_at": now, "viewed_at": now}).Error; err != nil {
			return err
		}
	}
	if live.ViewedAt == nil { // общий список новым не бывает (метка сборок 3–5)
		if err := tx.Model(&models.ShoppingList{}).Where("id = ?", live.ID).UpdateColumn("viewed_at", now).Error; err != nil {
			return err
		}
	}
	winners := []*models.ShoppingListItem{}
	merged := 0
	for _, l := range lists {
		var items []*models.ShoppingListItem
		if err := tx.Where("list_id = ?", l.ID).Order("position, id").Find(&items).Error; err != nil {
			return err
		}
		if l.ID != live.ID {
			var err error
			if items, err = late(tx, items); err != nil {
				return err
			}
		}
		// В живом списке отметка с известным автором — идущий поход; остальное куплено до переезда.
		var bought []*models.ShoppingListItem
		for _, it := range items {
			if it.Purchased && it.PurchasedByUserID == nil {
				bought = append(bought, it)
			}
		}
		if err := closeBought(tx, l, bought); err != nil {
			return err
		}
		for _, it := range items {
			if it.Purchased {
				continue
			}
			if !it.FromMenu && !it.Manual {
				it.Manual, it.ManualQty = true, it.Quantity
			}
			if it.FromMenu && it.BuyAmount != it.NeedAmount {
				it.Edited = true // взяли меньше или с запасом
			}
			if it.SortAt == nil {
				at := it.CreatedAt
				it.SortAt = &at
			}
			it.ListID = &live.ID
			if w := find(winners, it.Item); w != nil {
				if err := fold(tx, w, it, now); err != nil {
					return err
				}
				merged++
				continue
			}
			if err := tx.Model(it).UpdateColumns(map[string]any{"list_id": live.ID, "manual": it.Manual, "manual_qty": it.ManualQty,
				"edited": it.Edited, "sort_at": it.SortAt}).Error; err != nil {
				return err
			}
			winners = append(winners, it)
		}
		if l.ID != live.ID {
			if err := tx.Model(&models.ShoppingList{}).Where("id = ?", l.ID).
				Updates(map[string]any{"status": models.ShoppingListMerged, "parent_list_id": live.ID}).Error; err != nil {
				return err
			}
		}
	}
	if len(lists) > 1 || merged > 0 {
		log.Printf("shopping: дом %d: списков слито %d, одинаковых пунктов сложено %d", org, len(lists), merged)
	}
	return nil
}

// Absorb сливает черновики, которые успела создать прежняя версия во время выкатки.
func Absorb(db *gorm.DB, org uint) error {
	return Do(db, org, nil, func(s *Session) error { return Merge(s.tx, org) })
}

// late — прежняя версия сохранила строку целиком и вернула её в слитый список. Сложенная строка (removed_at) уже учтена
// в живом пункте: некупленная уходит обратно, купленная остаётся купленной.
func late(tx *gorm.DB, items []*models.ShoppingListItem) ([]*models.ShoppingListItem, error) {
	out := []*models.ShoppingListItem{}
	for _, it := range items {
		if it.RemovedAt != nil {
			to := map[string]any{"list_id": nil}
			if it.Purchased {
				to = map[string]any{"removed_at": nil}
				it.RemovedAt = nil
			}
			if err := tx.Model(it).UpdateColumns(to).Error; err != nil {
				return nil, err
			}
			if it.RemovedAt != nil {
				continue
			}
		}
		out = append(out, it)
	}
	return out, nil
}

// exact — название без регистра и ё, но с уточнением в скобках: при переезде «Сыр (пармезан)» и «Сыр (моцарелла)» не
// складываем — уточнение потерялось бы.
func exact(name string) string {
	return strings.ReplaceAll(strings.ToLower(strings.Join(strings.Fields(name), " ")), "ё", "е")
}

func find(items []*models.ShoppingListItem, name string) *models.ShoppingListItem {
	for _, it := range items {
		if exact(it.Item) == exact(name) {
			return it
		}
	}
	return nil
}

// fold складывает пункт it в w. Строка it остаётся (как убранная), её доли меню переходят к w.
func fold(tx *gorm.DB, w, it *models.ShoppingListItem, now time.Time) error {
	w.Quantity = quantity.Format(quantity.Sum(quantity.Parse(w.Quantity), quantity.Parse(it.Quantity)))
	if it.Manual {
		w.ManualQty = quantity.Format(quantity.Sum(quantity.Parse(w.ManualQty), quantity.Parse(it.ManualQty)))
		w.Manual = true
	}
	w.Edited = w.Edited || it.Edited
	w.FromMenu = w.FromMenu || it.FromMenu
	w.Sources = joinSources(w.Sources, it.Sources)
	if it.SortAt != nil && w.SortAt != nil && it.SortAt.After(*w.SortAt) {
		w.SortAt = it.SortAt
	}
	setAmounts(w)
	if err := tx.Save(w).Error; err != nil {
		return err
	}
	if err := tx.Model(&models.ShoppingNeed{}).Where("item_id = ?", it.ID).Update("item_id", w.ID).Error; err != nil {
		return err
	}
	return tx.Model(it).UpdateColumns(map[string]any{"list_id": nil, "removed_at": now, "manual": it.Manual, "manual_qty": it.ManualQty,
		"edited": it.Edited}).Error
}

func joinSources(a, b string) string {
	src := append(menu.DecodeSources(a), menu.DecodeSources(b)...)
	if len(src) == 0 {
		return ""
	}
	return menu.EncodeSources(src)
}

// closeBought — уже купленное в открытом списке уходит закрытой записью. Кто покупал, раньше не хранили.
func closeBought(tx *gorm.DB, l models.ShoppingList, bought []*models.ShoppingListItem) error {
	if len(bought) == 0 {
		return nil
	}
	at := time.Time{}
	for _, it := range bought {
		t := it.UpdatedAt
		if it.PurchasedAt != nil {
			t = *it.PurchasedAt
		}
		if t.After(at) {
			at = t
		}
	}
	c := models.ShoppingList{OrganizationID: l.OrganizationID, ListDate: l.ListDate, Status: models.ShoppingListClosed,
		CreatedByUserID: l.CreatedByUserID, SentAt: &at, ViewedAt: &at, ClosedAt: &at, MenuFrom: l.MenuFrom, MenuTo: l.MenuTo}
	if err := tx.Create(&c).Error; err != nil {
		return err
	}
	ids := []uint{}
	for _, it := range bought {
		ids = append(ids, it.ID)
	}
	return tx.Model(&models.ShoppingListItem{}).Where("id IN ?", ids).UpdateColumn("list_id", c.ID).Error
}

// recordOld — дни с сегодня, которые уже собраны списками «под меню», считаются добавленными: иначе «Взять из меню»
// добавила бы их второй раз. Доли продуктов — из снимка блюд в пунктах (sources).
func recordOld(tx *gorm.DB, org uint) error {
	today := clock.OrgToday(tx, org).Format(dateFormat)
	var n int64
	if err := tx.Model(&models.ShoppingMenuDish{}).Where("organization_id = ?", org).Count(&n).Error; err != nil || n > 0 {
		return err // уже перенесено
	}
	var lists []models.ShoppingList
	if err := tx.Where("organization_id = ? AND status <> ? AND menu_to >= ? AND menu_from <> ''", org, models.ShoppingListDraft, today).
		Order("id").Find(&lists).Error; err != nil {
		return err
	}
	dishes := map[dishKey]*models.ShoppingMenuDish{}
	dish := func(l models.ShoppingList, k dishKey, name string, servings models.Halves) (*models.ShoppingMenuDish, error) {
		if d := dishes[k]; d != nil {
			return d, nil
		}
		d := &models.ShoppingMenuDish{OrganizationID: org, Date: k.date, Meal: k.meal, RecipeID: k.recipe, Recipe: name, Servings: servings,
			CreatedAt: l.CreatedAt}
		if l.CreatedByUserID != 0 {
			by := l.CreatedByUserID
			d.AddedByUserID = &by
		}
		dishes[k] = d
		return d, tx.Create(d).Error
	}
	recipes := map[uint]models.Recipe{}
	add := func(l models.ShoppingList, items []models.ShoppingListItem) error {
		for _, it := range items {
			for _, src := range menu.DecodeSources(it.Sources) {
				// Прошедшие дни — только у живого списка: количество пункта складывается из всех его блюд.
				if src.Removed || src.RecipeID == 0 || (src.Date < today && l.Status == models.ShoppingListClosed) {
					continue
				}
				if _, err := time.Parse(dateFormat, src.Date); err != nil {
					continue
				}
				d, err := dish(l, dishKey{src.Date, src.Meal, src.RecipeID}, src.Recipe, src.Servings)
				if err != nil {
					return err
				}
				if _, ok := recipes[src.RecipeID]; !ok {
					var r models.Recipe
					tx.Where("organization_id = ?", org).Limit(1).Find(&r, src.RecipeID)
					recipes[src.RecipeID] = r
				}
				n := models.ShoppingNeed{OrganizationID: org, DishID: d.ID, Name: oneLine(it.Item, maxItem), Raw: src.PerPortion}
				id := it.ID
				n.ItemID = &id
				if p := menu.Parts(src.PerPortion); len(p) > 0 {
					base := recipes[src.RecipeID].Servings
					if base < 1 {
						base = 1
					}
					n.Unit, n.Per = p[0].Unit, p[0].Amount/float64(base)
					n.Amount = n.Per * src.Servings.Servings()
				}
				if err := tx.Create(&n).Error; err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, l := range lists {
		var items []models.ShoppingListItem
		q := tx.Where("list_id = ? AND from_menu", l.ID)
		if l.Status == models.ShoppingListClosed {
			q = q.Where("purchased") // некупленное перенесено в следующий список
		}
		if err := q.Order("id").Find(&items).Error; err != nil {
			return err
		}
		if err := add(l, items); err != nil {
			return err
		}
	}
	// Пункты живого списка могли прийти из нескольких списков «под меню».
	var live models.ShoppingList
	if err := tx.Where("organization_id = ? AND status = ?", org, models.ShoppingListOpen).Limit(1).Find(&live).Error; err != nil {
		return err
	}
	if live.ID != 0 {
		covered := false
		for _, l := range lists {
			covered = covered || l.ID == live.ID
		}
		if !covered {
			var items []models.ShoppingListItem
			if err := tx.Where("list_id = ? AND from_menu", live.ID).Order("id").Find(&items).Error; err != nil {
				return err
			}
			if err := add(live, items); err != nil {
				return err
			}
		}
	}
	// Блюда собранных дней, от которых в пунктах следа нет (всё «есть дома» или удалено руками), — тоже собраны.
	from, _ := time.Parse(dateFormat, today)
	for _, l := range lists {
		to, err := time.Parse(dateFormat, l.MenuTo)
		if err != nil || to.Before(from) || to.After(from.AddDate(0, 0, 31)) {
			continue
		}
		cur, err := currentDishes(tx, org, from, to)
		if err != nil {
			return err
		}
		for _, c := range cur {
			if c.key.date >= l.MenuFrom && !c.passed && dishes[c.key] == nil {
				if _, err := dish(l, c.key, c.recipe.Name, c.servings); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
