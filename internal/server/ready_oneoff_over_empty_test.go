package server

import (
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// Разовая готовка впрок в день, где постоянная пустая и потому скрыта (CR-17): разовая встаёт вместо неё — постоянную
// убираем на этот день, как «Убрать из этого дня», и план видит разовую. Видимая постоянная (с готовкой) — 409.
func TestReadyOneOffPrepOverEmptyRoutine(t *testing.T) {
	s := &wp{twice: newTwice(t, "roneempty")}
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	stew := s.recipe("Рагу", "Говядина — 200 г")
	rid := s.prepRoutine(5, 6)
	fri := s.prepID("2026-11-20")
	if s.prepTask("2026-11-21") == nil {
		t.Fatal("без флага постоянная готовка впрок в сб видна")
	}
	if r := s.addCook(s.o, fri, map[string]any{"recipe_id": stew, "packs": 2, "pack_servings": 1}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	s.prepLink()

	// Пт: постоянная с рагу видна — разовую не заводим.
	body := map[string]any{"date": "2026-11-20", "time": "10:00", "task_type": "prep", "duration_min": 60}
	if r := s.api(s.o, "POST", "/custom-tasks", body); r["_code"] != 409 || r["code"] != "prep_exists" {
		t.Errorf("пт, видимая постоянная: %v", r)
	}

	// Сб: постоянная пустая, её не видно — разовая встаёт вместо неё.
	body["date"] = "2026-11-21"
	r := s.api(s.o, "POST", "/custom-tasks", body)
	if r["_code"] != 201 || r["task_type"] != "prep" {
		t.Fatalf("сб, скрытая постоянная: %v", r)
	}
	var routineTasks int64
	s.db.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.routine_id = ? AND ds.date = ?", uint(rid), "2026-11-21").Count(&routineTasks)
	var skips int64
	s.db.Model(&models.RoutineSkip{}).Where("routine_id = ? AND date = ?", uint(rid), "2026-11-21").Count(&skips)
	if routineTasks != 0 || skips != 1 {
		t.Errorf("постоянная в сб: задач %d, пропусков %d", routineTasks, skips)
	}
	// День собирается заново — постоянная не возвращается, видна одна разовая.
	n := 0
	for _, x := range s.dayTasks(s.o, "2026-11-21") {
		if x["task_type"] == "prep" {
			n++
			if x["routine_id"] != nil || x["time"] != "10:00" {
				t.Errorf("в сб не та готовка впрок: %v", x)
			}
		}
	}
	if n != 1 {
		t.Errorf("готовок впрок в сб: %d", n)
	}
	// Пт по-прежнему с постоянной.
	if tk := s.prepTask("2026-11-20"); tk == nil || tk["routine_id"] == nil {
		t.Errorf("пт: %v", tk)
	}
	// План недели собран с разовой в сб, а не с постоянной.
	s.build("2026-11-16", 0)
	rows := s.plansOf("2026-11-16")
	if len(rows) == 0 {
		t.Fatal("плана нет")
	}
	sig := rows[len(rows)-1].PrepDays
	if !strings.Contains(sig, "2026-11-21 10:00 60") || strings.Contains(sig, "2026-11-21 12:30") || !strings.Contains(sig, "2026-11-20 12:30") {
		t.Errorf("дни готовки впрок плана: %q", sig)
	}
	// Вторая разовая в сб — уже видимая готовка впрок: 409.
	if r := s.api(s.o, "POST", "/custom-tasks", body); r["_code"] != 409 || r["code"] != "prep_exists" {
		t.Errorf("вторая разовая в сб: %v", r)
	}
}
