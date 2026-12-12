package handlers

import (
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// Дни помощника и журнал изменений графика записываются и хранятся (StaffDay, StaffDayEvent, StaffFormer).
// Экран «История дней», её выгрузку и смену оплаты отгула задним числом убрали 12.12.2026; что делать с самими
// записями, решает владелица (политика конфиденциальности их описывает).

// maxHistoryDays — насколько далеко в прошлое ставят особый день или дату начала работы и сколько дней берёт keepFormer (10 лет).
const maxHistoryDays = 3700

// ── Журнал ───────────────────────────────────────────────────────────────────

// logOverride — особый день поставили, изменили или убрали. Вызывать в транзакции с самим изменением.
func logOverride(tx *gorm.DB, action string, o models.StaffDayOverride, actor uint) error {
	start, end := o.StartDate, o.EndDate
	return tx.Create(&models.StaffDayEvent{OrganizationID: o.OrganizationID, UserID: o.UserID, CreatedBy: actor, Action: action,
		Kind: o.Kind, StartDate: &start, EndDate: &end, Paid: o.Paid, Note: o.Note, CreatedAt: clock.Now()}).Error
}

// logSetting — настройка графика или роль: было → стало.
func logSetting(tx *gorm.DB, action string, orgID, userID, actor uint, kind, before, after string) error {
	return tx.Create(&models.StaffDayEvent{OrganizationID: orgID, UserID: userID, CreatedBy: actor, Action: action,
		Kind: kind, Before: before, After: after, CreatedAt: clock.Now()}).Error
}

// beginHistory — человек пришёл, вернулся или стал помощником: записываем дни с сегодняшнего.
func beginHistory(tx *gorm.DB, orgID, userID uint) error {
	// UpdateColumn: по updated_at joinHome решает, пустит ли убранного человека его ссылка.
	today := clock.OrgToday(tx, orgID)
	if err := tx.Model(&models.Membership{}).Where("organization_id = ? AND user_id = ?", orgID, userID).
		UpdateColumn("history_from", today).Error; err != nil {
		return err
	}
	// Ушёл и вернулся в один день: сегодняшний день ещё не закончился.
	return tx.Where("organization_id = ? AND user_id = ? AND date >= ?", orgID, userID, today).Delete(&models.StaffDay{}).Error
}

// endHistory — человек уходит или перестаёт быть помощником: сегодняшний день ещё его. До смены статуса и роли.
func endHistory(tx *gorm.DB, m models.Membership) error {
	return calendar.CloseMember(tx, m, clock.OrgToday(tx, m.OrganizationID))
}

func ymd(t time.Time) string { return t.Format("2006-01-02") }

// ── Удаление аккаунта ────────────────────────────────────────────────────────

// keepFormer — человек удаляет аккаунт: дни, которые он был в этом доме, остаются у дома на месяц без имени, номера,
// заметок и журнала (политика конфиденциальности). Показать их негде: уведомление «можно скачать» убрано вместе с историей.
// Вызывать в транзакции, пока членство ещё есть.
func keepFormer(tx *gorm.DB, orgID, userID uint) error {
	var m models.Membership
	// Членство — до дней: тот же порядок блокировок, что у правок графика.
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("organization_id = ? AND user_id = ?", orgID, userID).First(&m).Error; err != nil {
		return err
	}
	if err := endHistory(tx, m); err != nil {
		return err
	}
	today := clock.OrgToday(tx, orgID)
	days, err := calendar.History(tx, m, today.AddDate(0, 0, -maxHistoryDays), today)
	if err != nil || len(days) == 0 {
		return err
	}
	date := func(s string) time.Time { d, _ := parseDay(s); return d }
	f := models.StaffFormer{OrganizationID: orgID, FirstDate: date(days[0].Date), LastDate: date(days[len(days)-1].Date),
		DeleteAfter: time.Now().AddDate(0, 0, models.FormerDays)}
	if err := tx.Create(&f).Error; err != nil {
		return err
	}
	rows := make([]models.StaffFormerDay, 0, len(days))
	for _, d := range days {
		rows = append(rows, models.StaffFormerDay{FormerID: f.ID, OrganizationID: orgID, Date: date(d.Date), UsualWorking: d.UsualWorking,
			Working: d.Working, Reason: d.Reason, Holiday: d.Holiday, Paid: d.Paid, Restored: d.Restored})
	}
	return tx.CreateInBatches(rows, 200).Error
}
