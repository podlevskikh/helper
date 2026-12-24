package shopping

import (
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// Follow — блюдо recipe приёма meal переехало из дня from в день to (готовку впрок перенесли): собранное едет за ним.
// Сама подстройка (diff) узнаёт перенос только между собранными днями: в новом дне, из которого ничего не брали, блюдо
// для неё — не взятое, а в старом — убранное, и продукты ушли бы из списка. Перенос — не отказ от покупки, поэтому
// количества, купленное и правленое не меняются ни в собранных днях, ни за ними; обратный перенос возвращает всё как
// было. moved — сколько порций переехало, stay — сколько того же блюда готовят в старом дне другой готовкой впрок:
// запись дня у них общая, и за переехавшей едет только её доля. Вызывать до SyncTx, под LockLive.
func Follow(tx *gorm.DB, org uint, recipe uint, meal string, from, to time.Time, moved, stay models.Halves) error {
	was, now := from.Format(dateFormat), to.Format(dateFormat)
	if was == now {
		return nil
	}
	at := func(date string) (d models.ShoppingMenuDish, err error) {
		err = tx.Where("organization_id = ? AND date = ? AND meal = ? AND recipe_id = ?", org, date, meal, recipe).Limit(1).Find(&d).Error
		return d, err
	}
	d, err := at(was)
	if err != nil || d.ID == 0 {
		return err
	}
	there, err := at(now)
	if err != nil {
		return err
	}
	split := stay > 0 && !d.Removed
	if split {
		if moved = min(moved, d.Servings); moved <= 0 {
			return nil
		}
		split = moved < d.Servings // собрано не больше переехавшего (вторую добавили позже) — едет вся запись
	}
	return Do(tx, org, nil, func(s *Session) error {
		if split {
			if d, err = s.split(d, moved); err != nil {
				return err
			}
			if there.Removed { // место занято записью отменённой готовки: списку она уже ничего не даёт
				if err := s.dropDish(there.ID); err != nil {
					return err
				}
				there = models.ShoppingMenuDish{}
			}
		}
		date := func(id uint, v string) error {
			return s.tx.Model(&models.ShoppingMenuDish{}).Where("id = ?", id).Update("date", v).Error
		}
		switch {
		case there.ID == 0:
			err = date(d.ID, now)
		case there.Removed: // то же блюдо того дня отменили раньше: записи меняются днями
			if err = date(there.ID, "~"); err == nil {
				err = date(d.ID, now)
			}
			if err == nil {
				err = date(there.ID, was)
			}
		case d.Removed:
			return nil // отменённое переносить незачем
		default: // то же блюдо там уже собрано: одна запись на обе готовки
			if err = s.join(d.ID, there.ID); err == nil {
				err = s.tx.Model(&there).Update("servings_half", there.Servings+d.Servings).Error
			}
			if err == nil {
				err = s.tx.Delete(&d).Error
			}
			d = there
		}
		if err != nil {
			return err
		}
		return s.followed(d.ID, was)
	})
}

// split — moved порций собранного блюда d отдельной записью (день ставит Follow; пока — «~»). Доли делятся как
// порции и держатся за те же пункты, поэтому сумма у каждого пункта, купленного и нет, прежняя.
func (s *Session) split(d models.ShoppingMenuDish, moved models.Halves) (models.ShoppingMenuDish, error) {
	part := d
	part.ID, part.Date, part.Servings = 0, "~", moved
	if err := s.tx.Create(&part).Error; err != nil {
		return part, err
	}
	if err := s.tx.Model(&models.ShoppingMenuDish{}).Where("id = ?", d.ID).Update("servings_half", d.Servings-moved).Error; err != nil {
		return part, err
	}
	var needs []models.ShoppingNeed
	if err := s.tx.Where("dish_id = ?", d.ID).Order("id").Find(&needs).Error; err != nil {
		return part, err
	}
	for _, n := range needs {
		share := n
		share.ID, share.DishID, share.Amount = 0, part.ID, n.Amount*float64(moved)/float64(d.Servings)
		if err := s.tx.Create(&share).Error; err != nil {
			return part, err
		}
		if err := s.tx.Model(&models.ShoppingNeed{}).Where("id = ?", n.ID).Update("amount", n.Amount-share.Amount).Error; err != nil {
			return part, err
		}
	}
	return part, nil
}

// join — доли блюда from переходят блюду to; доли одного продукта в одном пункте складываются (обратное split).
func (s *Session) join(from, to uint) error {
	type key struct {
		name, unit, raw string
		per             float64
		pantry, hidden  bool
		item            uint
	}
	at := func(n models.ShoppingNeed) key {
		k := key{n.Name, n.Unit, n.Raw, n.Per, n.Pantry, n.Hidden, 0}
		if n.ItemID != nil {
			k.item = *n.ItemID
		}
		return k
	}
	var all []models.ShoppingNeed
	if err := s.tx.Where("dish_id IN ?", []uint{from, to}).Order("id").Find(&all).Error; err != nil {
		return err
	}
	have := map[key]models.ShoppingNeed{}
	for _, n := range all {
		if n.DishID == to {
			have[at(n)] = n
		}
	}
	for _, n := range all {
		if n.DishID == to {
			continue
		}
		if same, ok := have[at(n)]; ok {
			if err := s.tx.Model(&same).Update("amount", gorm.Expr("amount + ?", n.Amount)).Error; err != nil {
				return err
			}
			if err := s.tx.Delete(&n).Error; err != nil {
				return err
			}
			continue
		}
		if err := s.tx.Model(&n).Update("dish_id", to).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) dropDish(id uint) error {
	if err := s.tx.Where("dish_id = ?", id).Delete(&models.ShoppingNeed{}).Error; err != nil {
		return err
	}
	return s.tx.Delete(&models.ShoppingMenuDish{}, id).Error
}

// followed — пункты блюда dish после переезда из дня was: «для чего» — новый день. День was уже прошёл — его
// некупленные доли settlePast отвязал: они снова нужны.
func (s *Session) followed(dish uint, was string) error {
	var d models.ShoppingMenuDish
	if err := s.tx.First(&d, dish).Error; err != nil {
		return err
	}
	var needs []*models.ShoppingNeed
	if err := s.tx.Where("dish_id = ?", dish).Order("id").Find(&needs).Error; err != nil {
		return err
	}
	passed := was < clock.OrgToday(s.tx, s.Org).Format(dateFormat)
	var loose []*models.ShoppingNeed
	seen := map[uint]bool{}
	for _, n := range needs {
		if n.ItemID == nil {
			if passed && !d.Removed && !n.Pantry && (n.Amount > 0 || n.Per == 0 && d.Servings > 0 && !d.BaseReady) {
				loose = append(loose, n)
			}
			continue
		}
		it := s.active(*n.ItemID)
		if it == nil || it.Purchased || seen[it.ID] {
			continue
		}
		seen[it.ID] = true
		var all []models.ShoppingNeed
		if err := s.tx.Where("item_id = ?", it.ID).Order("id").Find(&all).Error; err != nil {
			return err
		}
		src, err := s.sources(all)
		if err != nil {
			return err
		}
		it.Sources = src
		if err := s.save(it); err != nil {
			return err
		}
	}
	if len(loose) == 0 {
		return nil
	}
	_, err := s.attachTouched(loose, d.Collect, map[uint]bool{}, false)
	return err
}
