package database

import (
	"strconv"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// startDayHistory — первый запуск истории дней: прошедшие дни помощников (и ушедших) заполняются по нынешнему графику
// с пометкой «восстановлен», нынешний график попадает в журнал. Прежние графики не сохранились — точнее не узнать.
func startDayHistory(tx *gorm.DB) error {
	var ms []models.Membership
	if err := tx.Where("role = ?", models.RoleHelper).Find(&ms).Error; err != nil {
		return err
	}
	for _, m := range ms {
		loc := clock.OrgLocation(tx, m.OrganizationID)
		today := clock.OrgToday(tx, m.OrganizationID)
		from := clock.Day(m.CreatedAt.In(loc))
		to := today.AddDate(0, 0, -1)
		if m.Status != models.MembershipActive {
			// Точной даты ухода нет: берём последнее изменение членства.
			if left := clock.Day(m.UpdatedAt.In(loc)); left.Before(to) {
				to = left
			}
		}
		if err := calendar.Restore(tx, m, from, to); err != nil {
			return err
		}
		// UpdateColumn: по updated_at joinHome решает, пустит ли убранного человека его ссылка.
		if err := tx.Model(&models.Membership{}).Where("id = ?", m.ID).UpdateColumn("history_from", from).Error; err != nil {
			return err
		}
		if m.Status != models.MembershipActive {
			continue
		}
		for _, kv := range [][2]string{
			{"days_off", m.DaysOff},
			{"holiday_country", calendar.PersonFrom(m).Country},
			{"vacation_days_per_year", strconv.Itoa(m.VacationDaysPerYear)},
		} {
			if err := tx.Create(&models.StaffDayEvent{OrganizationID: m.OrganizationID, UserID: m.UserID,
				Action: models.DayEventBaseline, Kind: kv[0], After: kv[1]}).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
