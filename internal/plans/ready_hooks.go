package plans

import (
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/models"
)

// Крючки готового (PRD «еда без лишнего», П-2): batches не импортирует plans, поэтому спрашивает план через них.

func init() { batches.Pinned = pinnedTask }

// pinnedTask — слот еды taskID закреплён человеком в утверждённом плане её недели (WeekPlanSlot.Pinned): туда готовое
// сам не ставим.
func pinnedTask(db *gorm.DB, org, taskID uint) bool {
	var row struct {
		RoutineID *uint
		Time      string
		Date      time.Time
	}
	if db.Raw(`SELECT t.routine_id, t.time, ds.date FROM schedule_tasks t JOIN daily_schedules ds ON ds.id = t.schedule_id
		WHERE t.id = ? AND t.organization_id = ?`, taskID, org).Scan(&row).Error != nil || row.RoutineID == nil {
		return false
	}
	var n int64
	db.Model(&models.WeekPlanSlot{}).Joins("JOIN week_plans p ON p.id = week_plan_slots.week_plan_id").
		Where("p.organization_id = ? AND p.state = ? AND week_plan_slots.routine_id = ? AND week_plan_slots.date = ? AND week_plan_slots.time = ? AND week_plan_slots.pinned",
			org, models.PlanApproved, *row.RoutineID, row.Date, row.Time).Count(&n)
	return n > 0
}
