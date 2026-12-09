package models

import "time"

// IngredientFix — подсказка модели к продукту, который правила не узнали: «chiken» → «Chicken».
// Общий кэш для всех домов: одна и та же строка второй раз в модель не идёт. Fix == Line — подсказки нет.
type IngredientFix struct {
	ID        uint   `gorm:"primaryKey"`
	Line      string `gorm:"uniqueIndex;not null"`
	Fix       string `gorm:"not null"`
	Model     string `gorm:"not null"`
	CreatedAt time.Time
}

// IngredientAICall — один запрос к модели: сколько строк, токенов и долларов. По сумме за месяц — лимит.
type IngredientAICall struct {
	ID           uint `gorm:"primaryKey"`
	Lines        int
	InputTokens  int64
	OutputTokens int64
	USD          float64
	CreatedAt    time.Time `gorm:"index"`
}
