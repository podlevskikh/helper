package models

import "time"

// Продукты «Дома» (PRD автоплана 6.8): купленное по списку, внесённое руками и «Использовать на этой неделе».
// Подсказка, а не складской учёт: количество приблизительное, сопоставление с рецептами — по имени продукта.

const (
	PantryShopping = "shopping" // купили по списку («Закончить» поход)
	PantryManual   = "manual"   // внесли руками или через MCP
)

// PantryItem — запись «дома».
type PantryItem struct {
	ID             uint   `gorm:"primaryKey" json:"id"`
	OrganizationID uint   `gorm:"index;not null" json:"-"`
	Product        string `gorm:"type:varchar(120);not null" json:"product"` // как показываем: «Шампиньоны»
	// Key — ключ продукта для сопоставления с рецептами (menu.Key названия для покупок).
	Key string `gorm:"type:varchar(120);not null;index" json:"-"`
	// Amount — сколько осталось (в базовой единице: г, мл, шт…); nil — количество неизвестно.
	Amount *float64 `json:"amount"`
	// Start — сколько было при записи: «осталось меньше 10 %» закрывает запись (F-P2).
	Start *float64 `json:"-"`
	Unit  string   `gorm:"type:varchar(16)" json:"unit,omitempty"`
	// BoughtOn и UseBy — даты дома ГГГГ-ММ-ДД; UseBy пусто — без срока.
	BoughtOn *time.Time `gorm:"type:date" json:"-"`
	UseBy    *time.Time `gorm:"type:date" json:"-"`
	Source   string     `gorm:"type:varchar(16);not null" json:"source"`
	// UseSoon — «Использовать на этой неделе» (F-P7).
	UseSoon bool `gorm:"not null;default:false" json:"use_soon"`
	// ShoppingItemID — из какого пункта списка (одна запись на пункт).
	ShoppingItemID *uint      `gorm:"uniqueIndex" json:"-"`
	ClosedAt       *time.Time `json:"-"`
	// Lang — язык, на котором написано название продукта (models/lang.go); nil — неизвестен.
	Lang      *string   `gorm:"type:varchar(8)" json:"-"`
	CreatedAt time.Time `json:"-"`
	UpdatedAt time.Time `json:"-"`
}

// PantryUse — сколько списала из записи отметка готовки (F-P2): снятая отметка возвращает списанное.
type PantryUse struct {
	ID             uint     `gorm:"primaryKey"`
	OrganizationID uint     `gorm:"index;not null"`
	TaskID         uint     `gorm:"index;not null"`
	ItemID         uint     `gorm:"index;not null"`
	Amount         *float64 // nil — у записи не было количества
	Closed         bool     `gorm:"not null;default:false"` // отметка закрыла запись
	CreatedAt      time.Time
}
