package models

import "time"

// RecipePhoto — фото готового блюда в рецепте (docs/work/recipe-photos/PRD.md во фронте). Сам файл и миниатюра —
// в закрытом бакете (internal/photostore) по ключам Key и ThumbKey. Внешнего ключа на рецепт нет: рецепт удаляется
// пятью путями, строки без рецепта и их файлы убирает ночная уборка (handlers.RunPhotoSweep).
type RecipePhoto struct {
	ID             uint   `gorm:"primaryKey"`
	OrganizationID uint   `gorm:"index;not null"`
	RecipeID       uint   `gorm:"index;not null"`
	Key            string `gorm:"not null"`
	ThumbKey       string `gorm:"not null"`
	Width          int    `gorm:"not null;default:0"`
	Height         int    `gorm:"not null;default:0"`
	Bytes          int64  `gorm:"not null;default:0"`
	// Порядок в рецепте: первое фото — обложка.
	Position    int `gorm:"not null;default:0"`
	CreatedByID *uint
	CreatedAt   time.Time
}

// RecipePhotoUpload — начатая загрузка: телефон получил ссылки на запись и кладёт файлы в бакет. Подтверждение
// (POST /recipes/:id/photos) превращает её в RecipePhoto; неподтверждённые за час удаляет ежечасная уборка вместе с файлами.
type RecipePhotoUpload struct {
	// Случайный номер (photostore.NewToken, 192 бита) — его знает только тот, кто начал загрузку.
	ID             string `gorm:"primaryKey;size:64"`
	OrganizationID uint   `gorm:"index;not null"`
	RecipeID       uint   `gorm:"not null"`
	Key            string `gorm:"not null"`
	ThumbKey       string `gorm:"not null"`
	Bytes          int64  `gorm:"not null"`
	ThumbBytes     int64  `gorm:"not null"`
	Width          int    `gorm:"not null;default:0"`
	Height         int    `gorm:"not null;default:0"`
	CreatedByID    *uint
	CreatedAt      time.Time `gorm:"index"`
	// Загрузку подтвердили или отклонили. Строка живёт до часовой уборки: ссылка на запись ещё действует минуты,
	// и всё, что по ней положат после, уборка удалит по ключам этой строки (иначе в бакете оставались бы ничьи файлы).
	DoneAt *time.Time
}
