package database

import (
	"log"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// keepDeliberateOneOffs: с этой версии разовая отдыхающего помощника переходит тому, кто её поставил, — если её поставили
// раньше, чем выходной. У задач до обновления порядок восстанавливаем так:
//   - выходной по графику или праздник — день был выходным и тогда: человека выбрали намеренно (rest_kept);
//   - отгул или отпуск — сравниваем, что создали раньше.
//
// Меняет только пометку. Остальные будущие задачи отдыхающих перейдут при первой сверке дня (routines.SyncTasks).
func keepDeliberateOneOffs(tx *gorm.DB) error {
	kept, pass, err := CountOneOffs(tx, true)
	if err != nil {
		return err
	}
	log.Printf("oneoff: оставлено на помощнике %d, перейдёт тому, кто поставил, %d", kept, pass)
	return nil
}

// CountOneOffs — сколько будущих разовых отдыхающих помощников останется на них и сколько перейдёт; apply — поставить пометку.
func CountOneOffs(tx *gorm.DB, apply bool) (kept, pass int, err error) {
	type row struct {
		ID             uint
		OrganizationID uint
		UserID         uint
		Date           time.Time
		CreatedAt      time.Time
	}
	var rows []row
	if err := tx.Raw(`SELECT t.id, t.organization_id, t.assigned_to_user_id AS user_id, ds.date, t.created_at
		FROM schedule_tasks t JOIN daily_schedules ds ON ds.id = t.schedule_id
		JOIN memberships m ON m.organization_id = t.organization_id AND m.user_id = t.assigned_to_user_id AND m.role = ? AND m.status = ?
		WHERE t.task_type = 'custom' AND t.routine_id IS NULL AND NOT t.completed AND ds.date >= ? ORDER BY t.id`,
		models.RoleHelper, models.MembershipActive, clock.Now().AddDate(0, 0, -1)).Scan(&rows).Error; err != nil {
		return 0, 0, err
	}
	today := map[uint]time.Time{}
	for _, r := range rows {
		if _, ok := today[r.OrganizationID]; !ok {
			today[r.OrganizationID] = clock.OrgToday(tx, r.OrganizationID)
		}
		if clock.Day(r.Date).Before(today[r.OrganizationID]) {
			continue
		}
		st, err := calendar.StatusOn(tx, r.OrganizationID, r.UserID, clock.Day(r.Date))
		if err != nil {
			return 0, 0, err
		}
		if st.Working {
			continue
		}
		if st.OverrideID != nil {
			var o models.StaffDayOverride
			if err := tx.First(&o, *st.OverrideID).Error; err != nil {
				return 0, 0, err
			}
			if r.CreatedAt.Before(o.CreatedAt) {
				pass++
				continue
			}
		}
		kept++
		if apply {
			if err := tx.Exec("UPDATE schedule_tasks SET rest_kept = true WHERE id = ?", r.ID).Error; err != nil {
				return 0, 0, err
			}
		}
	}
	return kept, pass, nil
}
