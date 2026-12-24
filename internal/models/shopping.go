package models

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/kitchen"
)

// Покупки: один живой список на дом (пакет shopping).

// Ответы на «Добавить в „Кухню“?» у купленной посуды (ShoppingListItem.EquipmentAnswer).
const (
	EquipmentAdded = "added"
	EquipmentNo    = "no"
)

// PotEquipment — ShoppingListItem.Equipment для кастрюли на size литров.
func PotEquipment(size int) string { return fmt.Sprintf("%s:%d", kitchen.Pot, size) }

// EquipmentSize — код и размер посуды из ShoppingListItem.Equipment; ok=false — обычная покупка.
func (it ShoppingListItem) EquipmentSize() (code string, size int, ok bool) {
	code, n, _ := strings.Cut(it.Equipment, ":")
	size, err := strconv.Atoi(n)
	return code, size, err == nil && code != "" && size > 0
}

// EquipmentOpen — такую посуду второй раз в список не кладём: её ещё не купили или купили и не ответили про «Кухню».
func (it ShoppingListItem) EquipmentOpen() bool {
	return it.Equipment != "" && (!it.Purchased || it.EquipmentAnswer == "")
}

// MarkInShopping отмечает «Купить кастрюлю», если такая уже в живом списке дома (то же условие — EquipmentOpen).
func MarkInShopping(db *gorm.DB, org uint, f *kitchen.Fit) {
	if f == nil {
		return
	}
	o := f.Option(kitchen.ChoiceBuyPot)
	if o == nil {
		return
	}
	var n int64
	err := db.Model(&ShoppingListItem{}).Joins("JOIN shopping_lists l ON l.id = shopping_list_items.list_id AND l.status = ?", ShoppingListOpen).
		Where("shopping_list_items.organization_id = ? AND equipment = ? AND (NOT purchased OR equipment_answer = '')", org, PotEquipment(o.Size)).
		Count(&n).Error
	o.InShopping = err == nil && n > 0
}

// ShoppingTrip — идущий поход человека: с первой отметки до «Закончить» (или 2 часа без отметок).
type ShoppingTrip struct {
	ID             uint      `gorm:"primaryKey"`
	OrganizationID uint      `gorm:"uniqueIndex:idx_shopping_trip;not null"`
	UserID         uint      `gorm:"uniqueIndex:idx_shopping_trip;not null"`
	StartedAt      time.Time `gorm:"not null"`       // первая отметка (время телефона)
	LastMarkAt     time.Time `gorm:"not null"`       // последняя отметка (время телефона)
	LastSeenAt     time.Time `gorm:"index;not null"` // когда последняя отметка дошла до сервера
}

// ShoppingOp — обработанный запрос: повтор с тем же op_id (связь пропала, приложение повторило) ничего не делает дважды.
type ShoppingOp struct {
	ID             uint   `gorm:"primaryKey"`
	OrganizationID uint   `gorm:"uniqueIndex:idx_shopping_op;not null"`
	UserID         uint   `gorm:"uniqueIndex:idx_shopping_op;not null"`
	OpID           string `gorm:"uniqueIndex:idx_shopping_op;type:varchar(64);not null"`
	Kind           string `gorm:"type:varchar(16);not null"`
	ItemID         *uint
	Result         string    `gorm:"type:text"`
	CreatedAt      time.Time `gorm:"index"`
}

// ShoppingEvent — количество пункта изменили (для «Изменений» в походе).
type ShoppingEvent struct {
	ID             uint `gorm:"primaryKey"`
	OrganizationID uint `gorm:"index:idx_shopping_event;not null"`
	ItemID         uint `gorm:"index;not null"`
	UserID         *uint
	PrevQuantity   string
	CreatedAt      time.Time `gorm:"index:idx_shopping_event;not null"`
}

// ShoppingMenuDish — «день + приём пищи + блюдо» собрано в список: кем, когда и на сколько порций.
// Removed — блюдо с этого дня убрали (строка остаётся: «Вернуть» не докупает уже купленное).
type ShoppingMenuDish struct {
	ID             uint   `gorm:"primaryKey"`
	OrganizationID uint   `gorm:"uniqueIndex:idx_shopping_menu_dish;not null"`
	Date           string `gorm:"uniqueIndex:idx_shopping_menu_dish;type:varchar(10);not null"`
	Meal           string `gorm:"uniqueIndex:idx_shopping_menu_dish;not null"`
	RecipeID       uint   `gorm:"uniqueIndex:idx_shopping_menu_dish;not null"`
	Recipe         string `gorm:"not null"`
	Servings       Halves `gorm:"column:servings_half"` // в половинках
	Removed        bool   `gorm:"default:false"`
	Collect        string `gorm:"type:varchar(64)"`
	// BaseReady — собирали, когда основа блюда была забронирована: продукты, которые она заменяет, не покупали.
	BaseReady     bool `gorm:"not null;default:false"`
	AddedByUserID *uint
	CreatedAt     time.Time
}

// ShoppingNeed — сколько продукта нужно блюду. Снимок рецепта на момент сбора: правка рецепта собранное не трогает.
// ItemID — пункт, куда это вошло (nil — пока никуда: «есть дома» или блюдо убрали).
type ShoppingNeed struct {
	ID             uint    `gorm:"primaryKey"`
	OrganizationID uint    `gorm:"index;not null"`
	DishID         uint    `gorm:"index;not null"`
	Name           string  `gorm:"not null"`
	Per            float64 `gorm:"not null;default:0"` // на порцию
	Amount         float64 `gorm:"not null;default:0"` // сколько из этого на ItemID
	Unit           string
	Raw            string
	Pantry         bool  `gorm:"default:false"` // обычно есть дома — в список не клали
	Hidden         bool  `gorm:"default:false"` // «проверьте» уже показали в прошлом походе
	ItemID         *uint `gorm:"index"`
}

// ShoppingMemory — память дома о продукте: «дома есть» или «покупаем» (главнее слов).
type ShoppingMemory struct {
	ID             uint   `gorm:"primaryKey"`
	OrganizationID uint   `gorm:"uniqueIndex:idx_shopping_memory;not null"`
	Key            string `gorm:"uniqueIndex:idx_shopping_memory;not null"`
	Mode           string `gorm:"type:varchar(8)"`  // "" | have | buy
	Dept           string `gorm:"type:varchar(16)"` // отдел магазина, выбранный домом ("" — не выбирали)
	Streak         int    `gorm:"default:0"`        // в скольких сборах подряд продукт удалили из списка
	LastCollect    string `gorm:"type:varchar(64)"` // сбор, из которого удалили последний раз
	LastIncluded   string `gorm:"type:varchar(64)"` // сбор, в который попал последний раз
	UpdatedAt      time.Time
}

const (
	ShoppingHave = "have"
	ShoppingBuy  = "buy"
)
