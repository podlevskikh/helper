package handlers

import (
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// Дни помощника записываются (StaffDay): по ним лента показывает прошлое таким, каким оно было. Экран «История дней»
// убрали 12.12.2026, журнал изменений и дни удаливших аккаунт — следующим шагом (old_day_tables.go).

// maxHistoryDays — насколько далеко в прошлое ставят особый день или дату начала работы (10 лет).
const maxHistoryDays = 3700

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
