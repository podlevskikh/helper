package handlers

import (
	"log"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipelink"
)

// Сколько живёт служебное после того, как оно отработало (политика конфиденциальности, «Сколько храним»).
const retentionDays = 30

// RunRetention — раз в час на ведущем сервере: удаляет отработавшее, в чём могли остаться личные данные.
// Меняете сроки — поправьте docs/app-store/privacy-policy.md во фронте.
func RunRetention(db *gorm.DB) {
	old := time.Now().AddDate(0, 0, -retentionDays)
	if err := dropExpiredDevices(db, time.Now()); err != nil {
		log.Printf("retention: devices: %v", err)
	}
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
		// Ответы на запросы ИИ-приложений (в них бывают имена и задачи): нужны двое суток, от повторов.
		// Запросы входа по QR живут минуты; сутки — чтобы считать лимит подтверждений и разбирать жалобы.
		{"qr_logins", db.Where("created_at < ?", time.Now().Add(-24*time.Hour)), &models.QRLogin{}},
		{"mcp_ops", db.Where("created_at < ?", time.Now().Add(-48*time.Hour)), &models.MCPOp{}},
		// Отзыв Apple не получился за месяц (например, вход через Apple выключен) — токен больше не храним.
		{"apple_revocations", db.Where("created_at < ?", old), &models.AppleRevocation{}},
		// События онбординга (без людей и домов): для метрик хватает года.
		{"app_events", db.Where("created_at < ?", time.Now().AddDate(-1, 0, 0)), &models.AppEvent{}},
		// Отметки задач для метрик (кто, откуда, без текста): тоже год. Ночные сводки — сколько нужно от повтора.
		{"task_marks", db.Where("created_at < ?", time.Now().AddDate(-1, 0, 0)), &models.TaskMark{}},
		{"home_day_summaries", db.Where("created_at < ?", old), &models.HomeDaySummary{}},
		// Журнал рецептов (кто и почему сменил блюдо): год, как события; с домом уходит весь (deleteOrganization).
		{"recipe_changes", db.Where("created_at < ?", time.Now().AddDate(-1, 0, 0)), &models.RecipeChange{}},
	} {
		if err := s.q.Delete(s.m).Error; err != nil {
			log.Printf("retention: %s: %v", s.what, err)
		}
	}
	// Журнал приглашений живёт, пока живёт само приглашение.
	if err := db.Exec("DELETE FROM invite_events e WHERE NOT EXISTS (SELECT 1 FROM invites i WHERE i.id = e.invite_id)").Error; err != nil {
		log.Printf("retention: invite_events: %v", err)
	}
	if err := db.Exec("DELETE FROM meal_pins p WHERE NOT EXISTS (SELECT 1 FROM schedule_tasks t WHERE t.id = p.task_id)").Error; err != nil {
		log.Printf("retention: meal_pins: %v", err) // приём пищи убрали
	}
	// Дни и журнал без хозяина: аккаунт или дом удалила прежняя версия сервера (выкатка, откат) — она о них не знает.
	for _, q := range []string{
		"DELETE FROM staff_days d WHERE NOT EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = d.organization_id AND m.user_id = d.user_id)",
		"DELETE FROM staff_day_events e WHERE NOT EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = e.organization_id AND m.user_id = e.user_id)",
		"DELETE FROM staff_formers f WHERE NOT EXISTS (SELECT 1 FROM organizations o WHERE o.id = f.organization_id)",
		"DELETE FROM staff_former_days d WHERE NOT EXISTS (SELECT 1 FROM staff_formers f WHERE f.id = d.former_id)",
	} {
		if err := db.Exec(q).Error; err != nil {
			log.Printf("retention: day history: %v", err)
		}
	}
	dropShoppingOrphans(db)
	if err := recipelink.Sweep(db); err != nil {
		log.Printf("retention: recipe_link_calls: %v", err)
	}
}

// dropShoppingOrphans — то же для покупок: остатки удалённых домов и номера удалённых людей. Сам пункт и поход остаются дому.
func dropShoppingOrphans(db *gorm.DB) {
	var sql []string
	// Сначала дома: пункты раньше списков (внешний ключ).
	for _, t := range []string{"shopping_trips", "shopping_ops", "shopping_events", "shopping_needs", "shopping_menu_dishes", "shopping_memories",
		"shopping_list_items", "shopping_lists"} {
		sql = append(sql, "DELETE FROM "+t+" x WHERE NOT EXISTS (SELECT 1 FROM organizations o WHERE o.id = x.organization_id)")
	}
	const gone = " <> 0 AND NOT EXISTS (SELECT 1 FROM users u WHERE u.id = x."
	for _, t := range []string{"shopping_trips", "shopping_ops"} {
		sql = append(sql, "DELETE FROM "+t+" x WHERE x.user_id"+gone+"user_id)")
	}
	for _, f := range [][3]string{
		{"shopping_list_items", "added_by_user_id", "NULL"}, {"shopping_list_items", "purchased_by_user_id", "NULL"},
		{"shopping_list_items", "removed_by_user_id", "NULL"}, {"shopping_lists", "closed_by_user_id", "NULL"},
		{"shopping_lists", "created_by_user_id", "0"}, {"shopping_events", "user_id", "NULL"}, {"shopping_menu_dishes", "added_by_user_id", "NULL"},
	} {
		sql = append(sql, "UPDATE "+f[0]+" x SET "+f[1]+" = "+f[2]+" WHERE x."+f[1]+gone+f[1]+")")
	}
	for _, q := range sql {
		if err := db.Exec(q).Error; err != nil {
			log.Printf("retention: shopping: %v", err)
		}
	}
}
