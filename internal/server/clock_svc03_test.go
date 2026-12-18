package server

import (
	"fmt"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
)

// SVC-03, подмена часов на сервере: сборка и автоутверждение недели по расписанию «Кухни» ровно на границе вс → пн
// (сборка вс 23:59, утверждение пн 00:01 по часам дома), в неделю перехода на летнее и зимнее время, в Никосии и
// Нью-Йорке; смена «сегодня» в 23:59 и 00:01; «Достать» к еде пн — в вс.

// todayTitles — задачи «сегодня» помощницы.
func (s *wp) todayTitles() []string {
	s.t.Helper()
	return titles(s.env, s.json(s.do(req{method: "GET", path: "/helper/api/schedule/today", token: s.h.Token, org: s.o.Org})))
}

func TestClockWeekPlanSundayToMonday(t *testing.T) {
	for _, c := range []struct {
		name     string
		tz       string
		week     string // пн недели плана
		build    string // вс 23:59 по часам дома, UTC
		approve  string // пн 00:01 по часам дома, UTC
		approveL string // то же в поясе дома (auto_approve_at)
		flag     bool
	}{
		{"Nicosia winter", "Europe/Nicosia", "2026-11-23", "2026-11-22T21:59:00Z", "2026-11-22T22:01:00Z", "2026-11-23T00:01:00+02:00", false},
		{"Nicosia spring forward sun 28.03", "Europe/Nicosia", "2027-03-29", "2027-03-28T20:59:00Z", "2027-03-28T21:01:00Z", "2027-03-29T00:01:00+03:00", true},
		{"Nicosia fall back sun 31.10", "Europe/Nicosia", "2027-11-01", "2027-10-31T21:59:00Z", "2027-10-31T22:01:00Z", "2027-11-01T00:01:00+02:00", false},
		{"New York spring forward sun 14.03", "America/New_York", "2027-03-15", "2027-03-15T03:59:00Z", "2027-03-15T04:01:00Z", "2027-03-15T00:01:00-04:00", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newWP(t, fmt.Sprintf("clk-%s-%v", c.week, c.flag), true)
			if c.flag {
				defer features.SetPrepLinkHomes(s.o.Org)()
			}
			s.db.Model(&models.Organization{}).Where("id = ?", s.o.Org).Update("timezone", c.tz)
			s.must("PUT", "/kitchen-rules", map[string]any{"build_weekday": 0, "build_at": "23:59", "approve_weekday": 1, "approve_at": "00:01"})
			minus := func(ts string) string {
				v, _ := time.Parse(time.RFC3339, ts)
				return v.Add(-time.Minute).Format(time.RFC3339)
			}
			week, _ := time.Parse(time.DateOnly, c.week)
			sunday := week.AddDate(0, 0, -1).Format(time.DateOnly)

			// вс 23:58: следующая неделя ещё не собирается; «сегодня» — воскресенье (у помощницы выходной, ужина нет).
			withNow(t, minus(c.build))
			s.runPlans(2)
			if rows := s.plansOf(c.week); len(rows) != 0 {
				t.Fatalf("собрана до вс 23:59: %+v", rows)
			}
			// вс 23:59: черновик, один; утвердится в пн 00:01 по часам дома.
			withNow(t, c.build)
			s.runPlans(3)
			rows := s.plansOf(c.week)
			if len(rows) != 1 || rows[0].State != models.PlanDraft {
				t.Fatalf("сборка вс 23:59: %+v", rows)
			}
			m := s.weekPlans(s.o, c.week)
			if m["auto_approve_at"] != c.approveL {
				t.Errorf("auto_approve_at %v, ждали %s", m["auto_approve_at"], c.approveL)
			}
			// Ужин пн–сб: каждая дата недели ровно один раз, без вс и без чужой недели.
			seen := map[string]int{}
			for _, sl := range objs(m["draft"].(map[string]any)["slots"]) {
				seen[fmt.Sprint(sl["key"].(map[string]any)["date"])]++
			}
			for i := 0; i < 6; i++ {
				if d := week.AddDate(0, 0, i).Format(time.DateOnly); seen[d] != 1 {
					t.Errorf("ужин %s: %d раз в плане", d, seen[d])
				}
			}
			if len(seen) != 6 {
				t.Errorf("даты плана: %v", seen)
			}
			if h := s.todayTitles(); has(h, "Ужин") {
				t.Errorf("вс 23:59: «сегодня» уже понедельник: %v", h)
			}
			// пн 00:00 — ещё черновик; 00:01 — встал сам, один раз.
			withNow(t, minus(c.approve))
			s.runPlans(2)
			if rows := s.plansOf(c.week); rows[0].State != models.PlanDraft {
				t.Fatalf("утвердился до 00:01: %+v", rows)
			}
			withNow(t, c.approve)
			s.runPlans(3)
			rows = s.plansOf(c.week)
			if len(rows) != 1 || rows[0].State != models.PlanApproved || !rows[0].AutoApproved {
				t.Fatalf("автоутверждение пн 00:01: %+v", rows)
			}
			// «Сегодня» — понедельник: ужин с блюдом плана; воскресенье не задвоилось и не пропало.
			if h := s.todayTitles(); !has(h, "Ужин") {
				t.Errorf("пн 00:01: в «сегодня» нет ужина: %v", h)
			}
			a := s.plan2(c.week, rows[0].ID)
			want := slotOf(a, c.week)["recipe_name"]
			if _, got := s.dinnerOn(c.week); got != want || got == "" {
				t.Errorf("ужин пн: %q, в плане %v", got, want)
			}
			if tasks := s.dayTasks(s.o, sunday); findTask(tasks, "Ужин") != nil {
				t.Errorf("ужин в вс %s: %v", sunday, titlesOf(tasks))
			}
		})
	}
}

func titlesOf(ts []map[string]any) []string {
	var out []string
	for _, t := range ts {
		out = append(out, fmt.Sprint(t["title"]))
	}
	return out
}

// «Достать» к еде пн 08:00 — в вс 12:00 (накануне, через границу недели); в вс у помощницы выходной — достаёт ведущая
// дом. Через ночь перехода на летнее время (вс 28.03.2027) — то же: время «по стенке».
func TestClockThawOverSunday(t *testing.T) {
	for _, now := range []string{"2026-11-18T07:00:00Z", "2027-03-24T07:00:00Z"} {
		t.Run(now[:10], func(t *testing.T) {
			s := newTwice(t, "clkthaw-"+now[:10])
			withNow(t, now) // ср 09:00 по Никосии: пн следующей недели — в окне «Запаса» (7 дней)
			beef := s.recipe("Говядина", "Говядина — 200 г")
			fish := s.recipe("Рыба", "Рыба — 100 г")
			s.freezable(beef, fish)
			m := s.meal(5, "Завтрак", fish, 2) // пн следующей недели
			s.db.Model(&models.ScheduleTask{}).Where("id = ?", m.ID).Updates(map[string]any{"time": "08:00", "assigned_to_user_id": s.h.UserID})
			p := s.addPack(beef, "freezer", nil)
			s.must("PUT", fmt.Sprintf("/stock/%d/meal", p), map[string]any{"task_id": m.ID})
			var th models.ScheduleTask
			if err := s.db.Where("thaw_batch_id = ?", p).First(&th).Error; err != nil {
				t.Fatalf("нет «Достать»: %v", err)
			}
			var d string
			s.db.Raw("SELECT to_char(date, 'YYYY-MM-DD') FROM daily_schedules WHERE id = ?", th.ScheduleID).Scan(&d)
			start, _ := time.Parse(time.RFC3339, now)
			if want := start.AddDate(0, 0, 4).Format(time.DateOnly); d != want || th.Time != "12:00" {
				t.Errorf("достать %s %s, ждали %s 12:00", d, th.Time, want)
			}
			if th.AssignedToUserID == nil || *th.AssignedToUserID != s.o.UserID {
				t.Errorf("в вс у помощницы выходной: достаёт %v, ждали ведущую %d", th.AssignedToUserID, s.o.UserID)
			}
		})
	}
}
