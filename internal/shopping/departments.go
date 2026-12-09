package shopping

import (
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
)

// Отделы магазина: словарь (menu.Category) + память дома. Человек выбрал отдел в редакторе — дом запоминает
// его по названию продукта, и этот выбор главнее словаря: и в нынешнем списке, и в будущих сборах.

var ErrBadCategory = errors.New("unknown department")

// DeptOut — отдел для ответа: старые и пустые значения — «Другое».
func DeptOut(cat string) string {
	if menu.IsDepartment(cat) {
		return cat
	}
	return menu.CatOther
}

func houseDepts(db *gorm.DB, org uint) (map[string]string, error) {
	var rows []models.ShoppingMemory
	if err := db.Where("organization_id = ? AND dept <> ''", org).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Key] = r.Dept
	}
	return out, nil
}

// category — отдел продукта в этом доме.
func (s *Session) category(name string) string {
	if s.depts == nil {
		d, err := houseDepts(s.tx, s.Org)
		if err != nil { // память недоступна — словарь всё равно разложит
			d = map[string]string{}
		}
		s.depts = d
	}
	if d := s.depts[menu.Key(name)]; d != "" {
		return d
	}
	return menu.Category(name)
}

// chosen — отдел продукта выбирали руками.
func (s *Session) chosen(name string) bool {
	s.category(name)
	return s.depts[menu.Key(name)] != ""
}

// SetCategory — человек выбрал отдел: пункт и некупленные пункты с тем же названием переезжают, дом запоминает.
func (s *Session) SetCategory(id uint, cat string) (models.ShoppingListItem, error) {
	if !menu.IsDepartment(cat) {
		return models.ShoppingListItem{}, ErrBadCategory
	}
	it := s.active(id)
	if it == nil {
		return models.ShoppingListItem{}, ErrNotFound
	}
	keys := append(s.productKeys(it), menu.Key(it.Item))
	s.category(it.Item) // загрузить память
	for _, k := range keys {
		m := models.ShoppingMemory{OrganizationID: s.Org, Key: k, Dept: cat, UpdatedAt: s.Now}
		if err := s.tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "organization_id"}, {Name: "key"}},
			DoUpdates: clause.AssignmentColumns([]string{"dept", "updated_at"})}).Create(&m).Error; err != nil {
			return models.ShoppingListItem{}, err
		}
		s.depts[k] = cat
	}
	same := menu.Key(it.Item)
	for _, x := range s.items {
		if x == it || (!x.Purchased && x.RemovedAt == nil && menu.Key(x.Item) == same && x.Category != cat) {
			x.Category = cat
			if err := s.save(x); err != nil {
				return models.ShoppingListItem{}, err
			}
		}
	}
	return *it, nil
}

// Recategorize — разовая миграция: некупленные пункты живых списков раскладываются нынешним словарём и памятью домов.
func Recategorize(tx *gorm.DB) error {
	var items []models.ShoppingListItem
	if err := tx.Where("purchased = false AND removed_at IS NULL AND list_id IN (SELECT id FROM shopping_lists WHERE status = 'open')").
		Find(&items).Error; err != nil {
		return err
	}
	depts := map[uint]map[string]string{}
	for _, it := range items {
		d, ok := depts[it.OrganizationID]
		if !ok {
			var err error
			if d, err = houseDepts(tx, it.OrganizationID); err != nil {
				return err
			}
			depts[it.OrganizationID] = d
		}
		cat := d[menu.Key(it.Item)]
		if cat == "" {
			cat = menu.Category(it.Item)
		}
		if cat != it.Category {
			if err := tx.Model(&models.ShoppingListItem{}).Where("id = ?", it.ID).UpdateColumn("category", cat).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
