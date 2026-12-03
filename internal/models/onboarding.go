package models

import "time"

// OnboardingPlan — день, собранный при знакомстве (POST /orgs/:id/plan). Повтор с тем же DraftID в том же доме
// ничего не создаёт и отвечает сохранённым Result. FirstDoneAt — первая отметка задачи в доме после сохранения
// (метрика «дом ожил», событие first_done). Без автора: строка про дом, удаляется вместе с ним.
type OnboardingPlan struct {
	ID             uint       `gorm:"primaryKey"`
	OrganizationID uint       `gorm:"not null;uniqueIndex:idx_onboarding_plan_draft"`
	DraftID        string     `gorm:"type:varchar(64);not null;uniqueIndex:idx_onboarding_plan_draft"`
	Result         string     `gorm:"type:text;not null"` // JSON ответа
	FirstDoneAt    *time.Time ``
	CreatedAt      time.Time  ``
}

// AppEvent — событие для метрик онбординга (PRD §9): имя, поля из белого списка (числа и короткие ключи), платформа.
// Ни аккаунта, ни дома: связать событие с человеком нельзя.
type AppEvent struct {
	ID        uint      `gorm:"primaryKey"`
	Name      string    `gorm:"type:varchar(32);not null;index"`
	Props     string    `gorm:"type:text;not null;default:'{}'"` // JSON
	Platform  string    `gorm:"type:varchar(8);not null;default:''"`
	CreatedAt time.Time `gorm:"index"`
}
