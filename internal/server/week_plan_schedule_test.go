package server

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/scheduler"
)

// Задача 10 автоплана: сборка и утверждение по расписанию «Кухни» (PRD С0, 6.7). Кейсы WP-28, WP-28a, WP-28b, ANL-28.

// runPlans — обход планировщика недель n экземплярами разом (два сервера во время выкатки).
func (s *wp) runPlans(n int) {
	s.t.Helper()
	sched := scheduler.NewScheduler(s.db)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			sched.RunWeekPlans(context.Background())
		}()
	}
	close(start)
	wg.Wait()
}

// notes — сколько уведомлений вида kind у дома.
func (s *wp) notes(kind string) int64 {
	var n int64
	s.db.Model(&models.Notification{}).Where("organization_id = ? AND kind = ?", s.o.Org, kind).Count(&n)
	return n
}

// planEvents — события name дома с полем how.
func (s *wp) planEvents(name, how string) int64 {
	var n int64
	s.db.Model(&models.AppEvent{}).Where("organization_id = ? AND name = ? AND props::jsonb ->> 'how' = ?", s.o.Org, name, how).Count(&n)
	return n
}

// plansOf — планы недели в базе по состояниям.
func (s *wp) plansOf(week string) []models.WeekPlan {
	var rows []models.WeekPlan
	s.db.Where("organization_id = ? AND week = ?", s.o.Org, week).Order("id").Find(&rows)
	return rows
}

// WP-28: сборка в день сборки и автоутверждение в день утверждения по часам дома (Нью-Йорк), ровно один раз при
// нескольких экземплярах; правка со старой версией после автоутверждения — 409; ANL-28 — события сам/вручную.
func TestWeekPlanSchedule(t *testing.T) {
	s := newWP(t, "wp-sched", true)
	s.db.Model(&models.Organization{}).Where("id = ?", s.o.Org).Update("timezone", "America/New_York")

	// Пн 16.11, 02:00 в Нью-Йорке: эта неделя без плана, её день сборки прошёл — собирается сразу (догон); следующая — нет.
	s.runPlans(3)
	if rows := s.plansOf("2026-11-16"); len(rows) != 1 || rows[0].State != models.PlanDraft || rows[0].Version != 1 {
		t.Fatalf("догон этой недели: %+v", rows)
	}
	if rows := s.plansOf("2026-11-23"); len(rows) != 0 {
		t.Fatalf("следующая неделя собралась до четверга: %+v", rows)
	}
	// Собран позже дня утверждения — утверждается сам через 2 часа после сборки, не сразу.
	withNow(t, "2026-11-16T08:00:00Z")
	s.runPlans(2)
	if rows := s.plansOf("2026-11-16"); rows[0].State != models.PlanDraft {
		t.Fatalf("утвердился без двух часов на просмотр: %+v", rows)
	}
	withNow(t, "2026-11-16T09:05:00Z")
	s.runPlans(2)
	if rows := s.plansOf("2026-11-16"); rows[0].State != models.PlanApproved || !rows[0].AutoApproved {
		t.Fatalf("эта неделя не встала сама: %+v", rows)
	}

	// Чт 19.11, 17:55 в Нью-Йорке (22:55Z) — ещё рано; 18:05 (23:05Z) — черновик следующей недели, один.
	withNow(t, "2026-11-19T22:55:00Z")
	s.runPlans(2)
	if rows := s.plansOf("2026-11-23"); len(rows) != 0 {
		t.Fatalf("собрался до 18:00 по часам дома: %+v", rows)
	}
	withNow(t, "2026-11-19T23:05:00Z")
	s.runPlans(4)
	rows := s.plansOf("2026-11-23")
	if len(rows) != 1 || rows[0].State != models.PlanDraft || rows[0].Version != 1 || rows[0].ApprovedAt != nil {
		t.Fatalf("сборка по расписанию: %+v", rows)
	}
	draft := s.plan2("2026-11-23", rows[0].ID)
	s.runPlans(2) // повторный обход не пересобирает
	if again := s.plansOf("2026-11-23"); again[0].Version != 1 {
		t.Fatalf("пересобрал второй раз: версия %d", again[0].Version)
	}
	if n := s.notes("plan_ready"); n != 2 {
		t.Errorf("«План готов»: %d, ждали 2 (эта неделя и следующая)", n)
	}
	if n := s.planEvents("week_plan_built", "auto"); n != 2 {
		t.Errorf("week_plan_built auto: %d", n)
	}

	// Пт 20.11, 17:55 — ещё черновик; 18:05 — встал сам, один раз.
	withNow(t, "2026-11-20T22:55:00Z")
	s.runPlans(2)
	if got := s.plansOf("2026-11-23"); got[0].State != models.PlanDraft {
		t.Fatalf("утвердился до 18:00: %+v", got)
	}
	withNow(t, "2026-11-20T23:05:00Z")
	s.runPlans(4)
	got := s.plansOf("2026-11-23")
	if len(got) != 1 || got[0].State != models.PlanApproved || !got[0].AutoApproved || got[0].ApprovedByUserID != nil {
		t.Fatalf("автоутверждение: %+v", got)
	}
	if n := s.notes("plan_auto"); n != 2 {
		t.Errorf("«Встал сам»: %d, ждали 2", n)
	}
	if n := s.planEvents("week_plan_approved", "auto"); n != 2 {
		t.Errorf("week_plan_approved auto: %d", n)
	}
	// Владелица правит черновик со старой версией — 409, клиент перечитывает.
	sl := objs(draft["slots"])[0]
	r := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%d/edit", got[0].ID), map[string]any{"version": draft["version"],
		"action": "unpin", "slot": sl["key"]})
	if r["_code"] != 409 || r["code"] != "version_conflict" {
		t.Errorf("правка во время автоутверждения: %v", r)
	}
}

// plan2 — план недели week по номеру.
func (s *wp) plan2(week string, id uint) map[string]any {
	s.t.Helper()
	m := s.weekPlans(s.o, week)
	for _, k := range []string{"approved", "draft"} {
		if p, ok := m[k].(map[string]any); ok && fmt.Sprint(p["id"]) == fmt.Sprint(id) {
			return p
		}
	}
	s.t.Fatalf("нет плана %d: %v", id, m)
	return nil
}

// WP-28: владелица утвердила сама — планировщик план не трогает; свой день сборки и утверждения в «Кухне»;
// автоплан выключен — ничего не собирается.
func TestWeekPlanScheduleManual(t *testing.T) {
	s := newWP(t, "wp-sched-own", true)
	// Сборка в вс 10:00, утверждение в вс 12:00 (Никосия, UTC+2).
	s.must("PUT", "/kitchen-rules", map[string]any{"build_weekday": 0, "build_at": "10:00", "approve_weekday": 0, "approve_at": "12:00"})
	withNow(t, "2026-11-19T16:05:00Z") // чт 18:05: по умолчанию собрали бы, по правилам дома — нет
	s.runPlans(1)
	if rows := s.plansOf("2026-11-23"); len(rows) != 0 {
		t.Fatalf("собрал в чт, а день сборки вс: %+v", rows)
	}
	withNow(t, "2026-11-22T08:05:00Z") // вс 10:05
	s.runPlans(2)
	rows := s.plansOf("2026-11-23")
	if len(rows) != 1 || rows[0].State != models.PlanDraft {
		t.Fatalf("сборка в вс: %+v", rows)
	}
	p := s.approve(s.plan2("2026-11-23", rows[0].ID))
	if n := s.planEvents("week_plan_approved", "manual"); n != 1 {
		t.Errorf("week_plan_approved manual: %d", n)
	}
	withNow(t, "2026-11-22T10:05:00Z") // вс 12:05
	s.runPlans(2)
	got := s.plansOf("2026-11-23")
	if len(got) != 1 || got[0].AutoApproved || got[0].Version != int(p["version"].(float64)) {
		t.Fatalf("тронул утверждённый владелицей план: %+v", got)
	}
	var auto int64
	s.db.Model(&models.Notification{}).Where("organization_id = ? AND kind = ? AND url = ?", s.o.Org, "plan_auto", "/week?week=2026-11-23").Count(&auto)
	if auto != 0 {
		t.Errorf("«Встал сам» после ручного утверждения: %d", auto)
	}
	// Ручная сборка — событие manual.
	s.build("2026-11-30", 0)
	if n := s.planEvents("week_plan_built", "manual"); n != 1 {
		t.Errorf("week_plan_built manual: %d", n)
	}
	// Автоплан выключен — следующая неделя не собирается.
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": false})
	withNow(t, "2026-11-29T08:05:00Z")
	s.runPlans(1)
	if rows := s.plansOf("2026-12-07"); len(rows) != 0 {
		t.Fatalf("собрал без автоплана: %+v", rows)
	}
}

// WP-28a: накануне дня заготовки утверждённого плана — «Завтра день заготовки, проверьте покупки», один раз, не раньше 17:00
// по часам дома.
func TestWeekPlanPrepEve(t *testing.T) {
	s := &wp{twice: newTwice(t, "wp-prep-eve")}
	withNow(t, "2026-11-19T07:00:00Z")
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	stew := s.recipe("Рагу", "Говядина — 200 г")
	s.prepRoutine(7)
	sun := s.prepID("2026-11-22")
	if r := s.addCook(s.o, sun, map[string]any{"recipe_id": stew, "packs": 2, "pack_servings": 1}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	s.approve(s.build("2026-11-16", 0))
	withNow(t, "2026-11-21T14:55:00Z") // сб 16:55
	s.runPlans(1)
	if n := s.notes("prep_eve"); n != 0 {
		t.Fatalf("напомнил раньше 17:00: %d", n)
	}
	withNow(t, "2026-11-21T15:05:00Z")
	s.runPlans(2)
	s.runPlans(1)
	if n := s.notes("prep_eve"); n != 1 {
		t.Fatalf("напоминание накануне дня заготовки: %d", n)
	}
	var note models.Notification
	s.db.Where("organization_id = ? AND kind = ?", s.o.Org, "prep_eve").First(&note)
	if note.URL != "/shopping-menu" || note.UserID != s.o.UserID {
		t.Errorf("напоминание: %+v", note)
	}
}

// WP-28b: порций стало больше после утверждения, а продукты дня уже в списке — владелице «Порций больше, добавьте
// продукты»; список сам не растёт (SHOP-48). Меньше порций или список не собирали — без уведомления.
func TestWeekPlanGuests(t *testing.T) {
	s := newWP(t, "wp-guests", false)
	s.approve(s.build("2026-11-16", 0))
	s.collect(s.o, 3) // пн–ср в списке
	before := s.list(s.o)
	wed, _ := s.dinnerOn("2026-11-18")
	s.servings(wed, 4)
	if n := s.notes("plan_guests"); n != 1 {
		t.Fatalf("гости в собранном дне: уведомлений %d", n)
	}
	if after := s.list(s.o); after != before {
		t.Errorf("список вырос сам (SHOP-48): было %q, стало %q", before, after)
	}
	s.servings(wed, 3) // меньше — без уведомления
	fri, _ := s.dinnerOn("2026-11-20")
	s.servings(fri, 5) // пятницу в список не брали — «Взять из меню» и так покажет
	if n := s.notes("plan_guests"); n != 1 {
		t.Errorf("лишние уведомления о гостях: %d", n)
	}
}
