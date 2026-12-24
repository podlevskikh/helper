package models

import "time"

// Состояния обращения к модели (RecipeLinkCall.State).
const (
	RecipeLinkPending = "pending" // модель читает; деньги зарезервированы по худшему случаю
	RecipeLinkDone    = "done"    // модель ответила
	RecipeLinkSpent   = "spent"   // ответила, но рецепта из ответа не собрать (обрыв на пределе, отказ): попытка потрачена
	RecipeLinkFailed  = "failed"  // наш сбой: попытку не тратит, но в общий предел обращений входит
)

// RecipeLinkCall — разбор рецепта по ссылке или скриншоту: чья попытка и что вышло. По строкам считаем лимит недели.
// Ни ссылки, ни картинок не храним: Key — хэш запроса, Result (готовый черновик) стирается через сутки.
// Дом удалили — строка остаётся с OrganizationID 0, человека удалили — с UserID 0 и отпечатком почты в Key: иначе лимит
// обнуляли бы удалением.
type RecipeLinkCall struct {
	ID             uint      `gorm:"primaryKey"`
	OrganizationID uint      `gorm:"not null;index:idx_recipe_link_org,priority:1"`
	UserID         uint      `gorm:"not null;index"`
	Key            string    `gorm:"type:char(64);not null;index"`
	State          string    `gorm:"type:varchar(10);not null"`
	USD            float64   `gorm:"not null;default:0"` // как в RecipeLinkSpend: доля дома и человека
	Result         string    `gorm:"type:text;not null;default:''"`
	CreatedAt      time.Time `gorm:"index:idx_recipe_link_org,priority:2"`
}

// RecipeLinkSpend — цена одного обращения к модели, без дома и человека: по сумме — потолки месяца и суток.
// Остаётся и после удаления дома, иначе удалением аккаунта можно было бы обнулить потолок.
type RecipeLinkSpend struct {
	ID           uint `gorm:"primaryKey"`
	Model        string
	Images       int
	InputTokens  int64
	OutputTokens int64
	USD          float64   // до ответа модели — худший случай, после — по факту
	Settled      bool      // цена по факту
	CreatedAt    time.Time `gorm:"index"`
}
