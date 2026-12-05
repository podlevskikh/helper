package models

import "time"

// ToolSubscriber — почта с анкеты helperday.app/tool: человек сам оставил её и отметил согласие на письма
// (галочка не стоит заранее, лист от неё не зависит). Ответы анкеты здесь не храним — только почту и язык писем.
// Не подтвердили по ссылке за 7 дней — удаляем (RunToolMail); отписались — удаляем сразу.
// Политика конфиденциальности фронта, раздел о сайте, — до выкатки. PRD: docs/work/rules-tool/PRD.md фронта.
type ToolSubscriber struct {
	ID          uint      `gorm:"primaryKey"`
	Email       string    `gorm:"type:varchar(254);not null;uniqueIndex"`
	Lang        string    `gorm:"type:varchar(8);not null;default:'en'"`
	Token       string    `gorm:"type:varchar(64);not null;uniqueIndex"`
	CreatedAt   time.Time `gorm:"index"`
	ConfirmedAt *time.Time
	// Письмо через неделю после подтверждения ушло.
	WeekSentAt *time.Time
}
