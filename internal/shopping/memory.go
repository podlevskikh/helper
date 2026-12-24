package shopping

import (
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
)

// Память дома о продуктах из меню — главнее слов: удалили из списка в двух сборах подряд — «дома есть»;
// нажали «+» у «Обычно есть дома» — «покупаем».

// haveStreak — в скольких сборах подряд продукт удаляют, прежде чем он считается «дома есть».
const haveStreak = 2

func memories(db *gorm.DB, org uint) (map[string]string, error) {
	var rows []models.ShoppingMemory
	if err := db.Where("organization_id = ? AND mode <> ''", org).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Key] = r.Mode
	}
	return out, nil
}

// atHome — продукт не кладём в список: дома есть.
func atHome(mem map[string]string, n menu.Need) bool {
	switch mem[menu.Key(n.Name)] {
	case models.ShoppingHave:
		return true
	case models.ShoppingBuy:
		return false
	}
	return n.Pantry
}

func (s *Session) memory(key string) (models.ShoppingMemory, error) {
	m := models.ShoppingMemory{OrganizationID: s.Org, Key: key}
	err := s.tx.Where("organization_id = ? AND key = ?", s.Org, key).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = nil
	}
	return m, err
}

func (s *Session) remember(m models.ShoppingMemory) error {
	m.UpdatedAt = s.Now
	return s.tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "organization_id"}, {Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"mode", "streak", "last_collect", "last_included", "updated_at"})}).Create(&m).Error
}

// forgotten — продукт из меню удалили из списка. Два удаления в одном сборе — одно.
func (s *Session) forgotten(it *models.ShoppingListItem) error {
	if it.Collect == "" {
		return nil
	}
	for _, k := range s.productKeys(it) {
		m, err := s.memory(k)
		if err != nil {
			return err
		}
		if m.LastCollect == it.Collect {
			continue
		}
		m.Streak++
		m.LastCollect, m.LastIncluded = it.Collect, it.Collect
		if m.Streak >= haveStreak {
			m.Mode, m.Streak = models.ShoppingHave, 0
		}
		if err := s.remember(m); err != nil {
			return err
		}
	}
	return nil
}

// bought — продукт из меню купили: «подряд» прервалось.
func (s *Session) bought(it *models.ShoppingListItem) error {
	for _, k := range s.productKeys(it) {
		if err := s.tx.Model(&models.ShoppingMemory{}).Where("organization_id = ? AND key = ? AND streak > 0", s.Org, k).
			Updates(map[string]any{"streak": 0, "updated_at": s.Now}).Error; err != nil {
			return err
		}
	}
	return nil
}

// productKeys — названия продуктов в рецептах (пункт могли переименовать).
func (s *Session) productKeys(it *models.ShoppingListItem) []string {
	var names []string
	s.tx.Model(&models.ShoppingNeed{}).Where("item_id = ?", it.ID).Distinct().Order("name").Pluck("name", &names) // порядок — для «Дома»: ключ записи — первый
	if len(names) == 0 {
		return []string{menu.Key(it.Item)}
	}
	seen := map[string]bool{}
	out := []string{}
	for _, n := range names {
		if k := menu.Key(n); !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// included — продукт попал в сбор. Прошлый сбор с ним остался в списке или куплен — «подряд» прервалось.
func (s *Session) included(key, collect string) error {
	m, err := s.memory(key)
	if err != nil || m.ID == 0 || m.LastIncluded == collect {
		return err
	}
	if m.LastIncluded != m.LastCollect {
		m.Streak = 0
	}
	m.LastIncluded = collect
	return s.remember(m)
}

// pantryNeeds — «обычно есть дома» для собранных дней, с сегодняшнего.
func pantryNeeds(db *gorm.DB, org uint) ([]models.ShoppingNeed, error) {
	var rows []models.ShoppingNeed
	err := db.Where(`organization_id = ? AND pantry AND item_id IS NULL AND dish_id IN (SELECT id FROM shopping_menu_dishes
		WHERE organization_id = ? AND NOT removed AND servings_half > 0 AND date >= ?)`, org, org, clock.OrgToday(db, org).Format(dateFormat)).
		Order("id").Find(&rows).Error
	return rows, err
}

// Pantry — названия для «Обычно есть дома, проверьте»: ещё не в списке и не показанные до прошлого похода.
func Pantry(db *gorm.DB, org uint, items []models.ShoppingListItem) ([]string, error) {
	rows, err := pantryNeeds(db, org)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, it := range items {
		seen[menu.Key(it.Item)] = true
	}
	out := []string{}
	for _, n := range rows {
		if k := menu.Key(n.Name); !n.Hidden && !seen[k] {
			seen[k] = true
			out = append(out, n.Name)
		}
	}
	return out, nil
}

// TakePantry — «+ Соль»: продукт в список и «покупаем» в память. Количество — сколько нужно собранным блюдам.
func (s *Session) TakePantry(name string) (models.ShoppingListItem, error) {
	name = oneLine(name, maxItem)
	key := menu.Key(name)
	if key == "" {
		return models.ShoppingListItem{}, ErrEmpty
	}
	m, err := s.memory(key)
	if err != nil {
		return models.ShoppingListItem{}, err
	}
	m.Mode, m.Streak = models.ShoppingBuy, 0
	if err := s.remember(m); err != nil {
		return models.ShoppingListItem{}, err
	}
	rows, err := pantryNeeds(s.tx, s.Org)
	if err != nil {
		return models.ShoppingListItem{}, err
	}
	var take []*models.ShoppingNeed
	collect := ""
	for i := range rows {
		if menu.Key(rows[i].Name) != key {
			continue
		}
		rows[i].Pantry = false
		take = append(take, &rows[i])
		var d models.ShoppingMenuDish
		if s.tx.First(&d, rows[i].DishID).Error == nil {
			collect = d.Collect
		}
	}
	if len(take) == 0 {
		if it := s.same(key); it != nil {
			if it.PastAt != nil { // в блоке «Блюда уже прошли» — снова нужен
				if err := s.unpast(it, it.Quantity); err != nil {
					return models.ShoppingListItem{}, err
				}
				return *it, s.save(it)
			}
			return *it, nil
		}
		it, _, err := s.Add("", name, "", true)
		return it, err
	}
	if _, err := s.attach(take, collect); err != nil {
		return models.ShoppingListItem{}, err
	}
	if it := s.sameFood(key); it != nil {
		return *it, nil
	}
	return models.ShoppingListItem{}, ErrNotFound
}
