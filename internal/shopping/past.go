package shopping

import (
	"encoding/json"
	"sort"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// Прошедшие дни (решение владелицы 21.12.2026, docs/покупки-доработки/решение-21-12.md).
//
// Доля блюда прошла, когда день блюда раньше сегодняшнего дня дома; сегодняшние блюда считаются до конца дня.
// Некупленная доля прошедшего блюда списку больше не нужна: продукт нашёлся дома, блюдо заменили или не готовили,
// купили без отметки — ответ один, а спрашивать некого. Поэтому подстройка отвязывает такие доли сама: смешанный пункт
// уменьшается до будущих долей и ручной части, а пункт, у которого долей не осталось, уходит из «Купить» в блок
// «Блюда уже прошли» и через PastKeep убирается сам. Купленное, лежащее в корзине и правленое руками не трогаем.
// «Обычно есть дома» это не учит: «прошло» — не «удалили, потому что есть».

// PastKeep — сколько пункт держится в блоке «Блюда уже прошли», прежде чем уйти сам («пару дней достаточно»).
const PastKeep = 48 * time.Hour

// ReasonPast — пункт убран, потому что его блюда прошли.
const ReasonPast = "past"

// pastPending — есть ли что делать с прошедшими днями: некупленные доли прошедших блюд в живом списке или пункты
// блока, которым пора уйти. Один запрос: его делает каждое чтение списка.
func pastPending(db *gorm.DB, org uint) (bool, error) {
	var yes bool
	err := db.Raw(`SELECT EXISTS (
			SELECT 1 FROM shopping_needs n
			JOIN shopping_list_items i ON i.id = n.item_id
			JOIN shopping_lists l ON l.id = i.list_id AND l.status = 'open'
			JOIN shopping_menu_dishes d ON d.id = n.dish_id
			WHERE n.organization_id = ? AND d.date < ? AND NOT i.purchased AND NOT i.edited AND i.past_at IS NULL
		) OR EXISTS (
			SELECT 1 FROM shopping_list_items i JOIN shopping_lists l ON l.id = i.list_id AND l.status = 'open'
			WHERE i.organization_id = ? AND i.past_at <= ?
		)`, org, clock.OrgToday(db, org).Format(dateFormat), org, clock.Now().Add(-PastKeep)).Scan(&yes).Error
	return yes, err
}

// settlePast отвязывает некупленные доли прошедших блюд и убирает пункты блока, которым пора.
func (s *Session) settlePast() error {
	ids := []uint{}
	for _, it := range s.items {
		if !it.Purchased && !it.Edited && it.PastAt == nil {
			ids = append(ids, it.ID)
		}
	}
	if len(ids) > 0 {
		var needs []models.ShoppingNeed
		if err := s.tx.Where(`item_id IN ? AND dish_id IN (SELECT id FROM shopping_menu_dishes WHERE organization_id = ? AND date < ?)`,
			ids, s.Org, clock.OrgToday(s.tx, s.Org).Format(dateFormat)).Order("id").Find(&needs).Error; err != nil {
			return err
		}
		touched := map[uint]bool{}
		gone := make([]uint, 0, len(needs))
		for _, n := range needs {
			touched[*n.ItemID] = true
			gone = append(gone, n.ID)
		}
		if len(gone) > 0 {
			if err := s.tx.Model(&models.ShoppingNeed{}).Where("id IN ?", gone).Update("item_id", nil).Error; err != nil {
				return err
			}
		}
		order := make([]uint, 0, len(touched))
		for id := range touched {
			order = append(order, id)
		}
		sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
		for _, id := range order {
			it := s.active(id)
			var left int64
			if err := s.tx.Model(&models.ShoppingNeed{}).Where("item_id = ?", id).Count(&left).Error; err != nil {
				return err
			}
			if left == 0 && !it.Manual {
				// В блок: количество и «для чего» (Sources) — как были, по ним человек и решает.
				at := s.Now
				it.PastAt = &at
				if err := s.save(it); err != nil {
					return err
				}
				continue
			}
			if err := s.recompute(it, nil); err != nil {
				return err
			}
		}
	}
	old := s.Now.Add(-PastKeep)
	for _, it := range append([]*models.ShoppingListItem(nil), s.items...) {
		if it.PastAt != nil && !it.PastAt.After(old) {
			if err := s.removeWhy(it, true, ReasonPast); err != nil {
				return err
			}
		}
	}
	return nil
}

// unpast — пункт блока снова нужен человеку: он ручной, с количеством qty, и наверху списка.
func (s *Session) unpast(it *models.ShoppingListItem, qty string) error {
	at := s.Now
	it.PastAt, it.SortAt = nil, &at
	it.Manual, it.ManualQty = true, qty
	it.FromMenu, it.Sources = false, ""
	return s.setQuantity(it, qty)
}

// Keep — «Ещё нужно»: пункт блока «Блюда уже прошли» возвращается в список ручным, с тем же количеством. Пункт не из
// блока — как есть (повтор нажатия).
func (s *Session) Keep(id uint) (models.ShoppingListItem, error) {
	it := s.active(id)
	if it == nil {
		return models.ShoppingListItem{}, ErrNotFound
	}
	if it.PastAt == nil {
		return *it, nil
	}
	if err := s.unpast(it, it.Quantity); err != nil {
		return models.ShoppingListItem{}, err
	}
	return *it, s.save(it)
}

// Cleared — ответ «Убрать все».
type Cleared struct {
	Removed int `json:"removed"`
}

// ClearPast — «Убрать все»: пункты блока уходят (причина past, убрал человек); память дома не учится.
func (s *Session) ClearPast(opID string) (Cleared, error) {
	var c Cleared
	if op, ok, err := s.op(opID); err != nil {
		return c, err
	} else if ok {
		if op.Kind != "past_clear" {
			return c, ErrOpReused
		}
		return c, json.Unmarshal([]byte(op.Result), &c)
	}
	for _, it := range append([]*models.ShoppingListItem(nil), s.items...) {
		if it.PastAt == nil {
			continue
		}
		if err := s.removeWhy(it, false, ReasonPast); err != nil {
			return c, err
		}
		c.Removed++
	}
	raw, _ := json.Marshal(c)
	return c, s.saveOp(opID, "past_clear", nil, string(raw))
}
