package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// prepTasksOn — задачи готовки впрок дня в базе (пустую постоянную день не показывает, CR-17): «r» у постоянной,
// «o» у разовой, по порядку id.
func (s *twice) prepTasksOn(date string) string {
	s.t.Helper()
	d, _ := time.Parse(time.DateOnly, date)
	var ts []models.ScheduleTask
	s.db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND ds.date = ? AND schedule_tasks.task_type = ?", s.o.Org, d, models.TaskPrep).
		Order("schedule_tasks.id").Find(&ts)
	out := ""
	for _, t := range ts {
		if t.RoutineID != nil {
			out += "r"
		} else {
			out += "o"
		}
	}
	return out
}

// NEW-07 (дом пачки): разовая и постоянная готовка впрок в один день не стоят. Разовая в сб уже есть, постоянную
// переносят на субботы — в этот день остаётся разовая (и план собран с ней), в следующую субботу встаёт постоянная.
func TestPrepOneOffDayGetsNoRoutinePrep(t *testing.T) {
	s := &wp{twice: newTwice(t, "prepone7")}
	s.prepLink()
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	oneOff := map[string]any{"date": "2026-11-21", "time": "10:00", "task_type": "prep", "duration_min": 60}
	if r := s.api(s.o, "POST", "/custom-tasks", oneOff); r["_code"] != 201 {
		t.Fatalf("разовая: %v", r)
	}
	body := map[string]any{"kind": "prep", "title": "Заготовка", "repeat_kind": "weekdays", "weekdays": []int{3},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"12:30"}, "duration_min": 90,
		"assigned_to_user_id": s.h.UserID}
	rid := s.twice.routine(s.o, body)
	body["weekdays"] = []int{6}
	s.must("PUT", fmt.Sprintf("/routines/%.0f", rid), body)
	if got := s.prepTasksOn("2026-11-21"); got != "o" {
		t.Errorf("сб 21.11 с разовой: %q, ждали только разовую", got)
	}
	s.dayTasks(s.o, "2026-11-28") // день заводится, когда его открывают
	if got := s.prepTasksOn("2026-11-28"); got != "r" {
		t.Errorf("сб 28.11 без разовой: %q, ждали постоянную", got)
	}
	s.build("2026-11-16", 0)
	rows := s.plansOf("2026-11-16")
	if len(rows) == 0 {
		t.Fatal("плана нет")
	}
	if sig := rows[len(rows)-1].PrepDays; !strings.Contains(sig, "2026-11-21 10:00 60") || strings.Contains(sig, "2026-11-21 12:30") {
		t.Errorf("дни готовки впрок плана: %q, ждали разовую в сб", sig)
	}
}
