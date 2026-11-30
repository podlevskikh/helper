package handlers

import (
	"log"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// Сколько живёт служебное после того, как оно отработало (политика конфиденциальности, «Сколько храним»).
const retentionDays = 30

// RunRetention — раз в час на ведущем сервере: удаляет отработавшее, в чём могли остаться личные данные.
// Меняете сроки — поправьте docs/app-store/privacy-policy.md во фронте.
func RunRetention(db *gorm.DB) {
	old := time.Now().AddDate(0, 0, -retentionDays)
	for _, s := range []struct {
		what string
		q    *gorm.DB
		m    any
	}{
		// Приглашения: имя и почта человека, которого позвали. Ожидающие живут 7 дней (и столько же после продления).
		{"invites", db.Where("expires_at < ?", old), &models.Invite{}},
		{"push_tickets", db.Where("created_at < ?", old), &models.PushTicket{}},
		// Журнал пушей нужен от повторов в тот же день; ещё не отправленное не трогаем.
		{"notifications", db.Where("status <> ? AND created_at < ? AND scheduled_for < ?", models.NotificationQueued, old, old), &models.Notification{}},
		// Дни удаливших аккаунт: без имени, месяц.
		{"staff_former_days", db.Where("former_id IN (?)", db.Model(&models.StaffFormer{}).Select("id").Where("delete_after < ?", time.Now())), &models.StaffFormerDay{}},
		{"staff_formers", db.Where("delete_after < ?", time.Now()), &models.StaffFormer{}},
		// Отзыв Apple не получился за месяц (например, вход через Apple выключен) — токен больше не храним.
		{"apple_revocations", db.Where("created_at < ?", old), &models.AppleRevocation{}},
	} {
		if err := s.q.Delete(s.m).Error; err != nil {
			log.Printf("retention: %s: %v", s.what, err)
		}
	}
}
