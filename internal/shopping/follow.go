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
// было. Вызывать до SyncTx, под LockLive.
func Follow(tx *gorm.DB, org uint, recipe uint, meal string, from, to time.Time) error {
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
	return Do(tx, org, nil, func(s *Session) error {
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
			if err = s.tx.Model(&models.ShoppingNeed{}).Where("dish_id = ?", d.ID).Update("dish_id", there.ID).Error; err == nil {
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
