package models

import "time"

// MCPOp — уже сделанный запрос ИИ-приложения: повтор с тем же номером возвращает тот же ответ, а не делает второй раз.
// Живёт двое суток.
type MCPOp struct {
	ID             uint   `gorm:"primaryKey"`
	OrganizationID uint   `gorm:"index;not null"`
	UserID         uint   `gorm:"index;not null"`
	OpID           string `gorm:"uniqueIndex;type:varchar(64);not null"`
	// Result — ответ; пусто — начали и не закончили (сервер перезапустился посреди запроса).
	Result    string    `gorm:"type:text"`
	CreatedAt time.Time `gorm:"index"`
}

// MealPin — приём пищи на день составили руками: пересборка дней (правка «Распорядка») его не трогает.
type MealPin struct {
	ID             uint `gorm:"primaryKey"`
	OrganizationID uint `gorm:"index;not null"`
	TaskID         uint `gorm:"uniqueIndex;not null"`
	Dishes         bool // руками ставили блюда (иначе — только порции)
	CreatedAt      time.Time
}
