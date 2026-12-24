package server

import (
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// TWICE-08: напоминания «Достать из морозилки» нет (решение владелицы 24.12.2026): еда из морозилки стоит в меню, но
// задачи накануне не появляется. Оставшиеся от прежней версии: несделанные с сегодняшнего дня сверка убирает и пуш по
// ним не идёт, сделанные и прошлые дни остаются как были.
func TestNoThawTasks(t *testing.T) {
	s := newTwice(t, "nothaw")
	beef, soup := s.recipe("Говядина", "Говядина — 200 г"), s.recipe("Суп", "Овощи — 50 г")
	s.freezable(beef, soup)
	mon, wed, fri := s.meal(0, "Ужин", beef, 2), s.meal(2, "Ужин", soup, 2), s.meal(4, "Ужин", soup, 2)
	count := func() (n int64) {
		s.db.Model(&models.ScheduleTask{}).Where("organization_id = ? AND thaw_batch_id IS NOT NULL", s.o.Org).Count(&n)
		return n
	}
	s.set(mon.ID, beef, fri.ID) // вторая часть — из морозилки
	p := s.addPack(beef, "freezer", nil)
	if r := s.put(s.o, p, wed.ID, soup); r["_code"] != 200 { // пакет запаса — тоже
		t.Fatalf("из запаса: %v", r)
	}
	s.dayTasks(s.o, "2026-11-19")
	if n := count(); n != 0 || s.batch(fri.ID)["place"] != "freezer" {
		t.Fatalf("задач «Достать» %d, вторая часть %v", n, s.batch(fri.ID))
	}

	var b models.Batch
	s.db.Where("organization_id = ? AND eat_task_id = ?", s.o.Org, fri.ID).First(&b)
	old := func(day string, done bool) uint {
		d, err := models.EnsureDailySchedule(s.db, s.o.Org, mustDay(day), false)
		if err != nil {
			t.Fatal(err)
		}
		m := models.ScheduleTask{OrganizationID: s.o.Org, ScheduleID: d.ID, TaskType: "custom", Title: "Достать из морозилки", Time: "20:00",
			Completed: done, ThawBatchID: &b.ID, AssignedToUserID: &s.h.UserID}
		if err := s.db.Create(&m).Error; err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	past, done, next := old("2026-11-10", false), old("2026-11-16", true), old("2026-11-19", false)
	s.db.Model(&models.Batch{}).Where("id = ?", b.ID).Update("thaw_task_id", next)
	s.dayTasks(s.o, "2026-11-19")
	left := []uint{}
	s.db.Model(&models.ScheduleTask{}).Where("organization_id = ? AND thaw_batch_id IS NOT NULL", s.o.Org).Order("id").Pluck("id", &left)
	if len(left) != 2 || left[0] != past || left[1] != done {
		t.Errorf("остались %v, ждали прошлую %d и сделанную %d", left, past, done)
	}
	if s.dishes(fri.ID) != "Говядина" || s.batch(fri.ID)["place"] != "freezer" {
		t.Errorf("еда из морозилки: %s, %v", s.dishes(fri.ID), s.batch(fri.ID))
	}
	s.cancel(s.batch(mon.ID)["id"]) // отмена со старой ссылкой на задачу не падает
	if s.dishes(fri.ID) != "Суп" {
		t.Errorf("отмена: %s", s.dishes(fri.ID))
	}
}
