package shopping

import (
	"fmt"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
)

// RekeyMemory — память дома о продуктах («есть дома», «покупаем») под новый menu.Key: слова в единственном числе,
// без нарезки и «or B» (чистые названия, 09.12.2026). Иначе «сметана» из старой памяти не совпала бы с «сметан».
// Два старых ключа дали один новый («scallion» и «scallions») — остаётся запись с выбором «есть дома / покупаем»,
// среди них — тронутая последней (счётчики удалений без выбора не важны).
func RekeyMemory(tx *gorm.DB) error {
	var rows []models.ShoppingMemory
	if err := tx.Order("organization_id, (mode <> '') DESC, updated_at DESC, id DESC").Find(&rows).Error; err != nil {
		return fmt.Errorf("память покупок: чтение: %w", err)
	}
	type slot struct {
		org uint
		key string
	}
	kept := map[slot]bool{}
	var drop []uint
	moves := map[uint]string{}
	for _, m := range rows {
		k := menu.Key(m.Key)
		s := slot{m.OrganizationID, k}
		if k == "" || kept[s] {
			drop = append(drop, m.ID)
			continue
		}
		kept[s] = true
		if k != m.Key {
			moves[m.ID] = k
		}
	}
	if len(drop) > 0 {
		if err := tx.Delete(&models.ShoppingMemory{}, drop).Error; err != nil {
			return fmt.Errorf("память покупок: повторы: %w", err)
		}
	}
	// Сначала временные ключи: новый ключ одной записи может быть старым ключом другой.
	for id := range moves {
		if err := tx.Model(&models.ShoppingMemory{}).Where("id = ?", id).UpdateColumn("key", gorm.Expr("'~' || id")).Error; err != nil {
			return fmt.Errorf("память покупок %d: временный ключ: %w", id, err)
		}
	}
	for id, k := range moves {
		if err := tx.Model(&models.ShoppingMemory{}).Where("id = ?", id).UpdateColumn("key", k).Error; err != nil {
			return fmt.Errorf("память покупок %d: новый ключ: %w", id, err)
		}
	}
	return nil
}
