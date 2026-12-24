package shopping

import (
	"fmt"

	"gorm.io/gorm"
)

// Growing — блюда собранных дней dates (ГГГГ-ММ-ДД), чьи продукты ждут «Взять из меню»: сам список не растёт (SHOP-48).
// Ключ — «день еда рецепт порции»; сравнить до и после правки — узнать, что добавила она (shopping_growth, С5).
func Growing(db *gorm.DB, org uint, dates []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(dates) == 0 {
		return out, nil
	}
	ch, err := diff(db, org)
	if err != nil {
		return nil, err
	}
	for _, d := range dates {
		for _, c := range growth(ch, d, d) {
			// Блюдо переехало из другой еды: докупают, только если порций стало больше или пропала основа.
			if c.rec != nil && !c.rec.Removed && c.servings <= c.rec.Servings && !c.lostBase() {
				continue
			}
			out[fmt.Sprint(c.cur.key, c.servings)] = true
		}
	}
	return out, nil
}

// Returned — собранные блюда, у которых пропала основа: их продукты ждут «Взять из меню». Сравнивают до и после правки
// (ReturnedMore), чтобы сказать «Продукты вернулись».
func Returned(db *gorm.DB, org uint) (map[string]bool, error) {
	ch, err := diff(db, org)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, c := range ch {
		if c.lostBase() {
			out[fmt.Sprint(c.cur.key)] = true
		}
	}
	return out, nil
}

// ReturnedMore — в after есть блюда, которых не было в before.
func ReturnedMore(before, after map[string]bool) bool {
	for k := range after {
		if !before[k] {
			return true
		}
	}
	return false
}
