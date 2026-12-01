package server

import (
	"fmt"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
)

// RT-60: выходные есть только у помощников. У админов и участников в базе стоит days_off = 7
// (значение по умолчанию) и страна праздников, но на экране этого нет и на задачи не влияет.
func TestOnlyHelpersRest(t *testing.T) {
	const sat, sun, holiday = "2026-12-05", "2026-12-06", "2026-12-09"
	e := newEnv(t, 1000)
	hm := rtSetup(e, "restrole")
	withNow(t, sat+"T06:00:00Z")
	admin, mod := e.member(hm.o, "admin", "restrole"), e.member(hm.o, "manager", "restrole")
	// Праздник вымышленной страны — соседним тестам не мешает.
	country := "Q" + uniq()[:1]
	d, _ := time.Parse("2006-01-02", holiday)
	e.db.Create(&models.PublicHoliday{CountryCode: country, Date: d, Name: "Праздник"})
	t.Cleanup(func() { e.db.Where("country_code = ?", country).Delete(&models.PublicHoliday{}) })
	e.db.Model(&models.Membership{}).Where("organization_id = ?", hm.o.Org).Updates(map[string]any{"holiday_country": country, "days_off": "7"})

	who := map[string]uint{"Дело админа": admin.UserID, "Дело участника": mod.UserID, "Дело помощника": hm.h.UserID}
	ids := map[string]float64{}
	for title, uid := range who {
		ids[title] = e.routine(hm.o, map[string]any{"kind": "other", "title": title, "repeat_kind": "every_n", "every_n": 1,
			"time_mode": "any", "assigned_to_user_id": uid})
	}
	on := func(label, date, title string, want uint) {
		t.Helper()
		x := findTask(e.dayTasks(hm.o, date), title)
		if x == nil || x["assigned_to_user_id"] != float64(want) {
			t.Errorf("%s: «%s» %s: %v, ждали %d", label, title, date, x, want)
		}
	}
	for _, date := range []string{sun, holiday} {
		on("собран день", date, "Дело админа", admin.UserID)
		on("собран день", date, "Дело участника", mod.UserID)
		on("собран день", date, "Дело помощника", hm.o.UserID) // как раньше: тому, кто поставил
		plan := e.dayPlan(hm.o, date)
		if planItem(plan, "Дело админа") != nil || planItem(plan, "Дело участника") != nil || planItem(plan, "Дело помощника") == nil {
			t.Errorf("план выходного %s: %v", date, plan["items"])
		}
	}
	e.decide(hm.o, ids["Дело админа"], sun, "skip", 0, 400) // работает — решать нечего

	// Сменили график помощника — пересчёт не уводит задачи админа и участника.
	e.expect("график", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", hm.o.Org, hm.h.UserID),
		token: hm.o.Token, org: hm.o.Org, body: map[string]any{"days_off": []int{6}}}), 200)
	on("после пересчёта", sun, "Дело админа", admin.UserID)
	on("после пересчёта", sun, "Дело помощника", hm.h.UserID)

	// Своя запись «отпуск», оставшаяся с тех пор, как админ был помощником, на задачи не влияет.
	if err := e.db.Create(&models.StaffDayOverride{OrganizationID: hm.o.Org, UserID: admin.UserID, Kind: models.DayOverrideVacation,
		StartDate: d, EndDate: d.AddDate(0, 0, 1)}).Error; err != nil {
		t.Fatal(err)
	}
	if !calendar.IsWorking(e.db, hm.o.Org, admin.UserID, d.AddDate(0, 0, 1)) {
		t.Error("админ «в отпуске»")
	}
	if calendar.IsWorking(e.db, hm.o.Org, hm.h.UserID, d) {
		t.Error("помощник работает в праздник")
	}
}

// RT-61: сменили роль — собранные дни сразу по новому правилу.
func TestRoleChangeMovesRestDays(t *testing.T) {
	const sun = "2026-12-06"
	e := newEnv(t, 1000)
	hm := rtSetup(e, "rolerest")
	withNow(t, "2026-12-03T06:00:00Z")
	e.db.Model(&models.Membership{}).Where("organization_id = ?", hm.o.Org).Update("days_off", "7")
	id := e.routine(hm.o, map[string]any{"kind": "other", "title": "Цветы", "repeat_kind": "every_n", "every_n": 1,
		"time_mode": "any", "assigned_to_user_id": hm.h.UserID})
	_ = id
	one := e.oneOff(hm.o, sun, "Мастер", 0)
	e.expect("исполнитель", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%.0f", one), token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"title": "Мастер", "time": "15:00", "assigned_to_user_id": hm.h.UserID, "assignee_set": true}}), 200)
	who := func(title string) any {
		x := findTask(e.dayTasks(hm.o, sun), title)
		if x == nil {
			return nil
		}
		return x["assigned_to_user_id"]
	}
	if who("Цветы") != float64(hm.o.UserID) {
		t.Fatalf("выходной помощника: %v", who("Цветы"))
	}
	role := func(r string) {
		e.expect("роль "+r, e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d", hm.o.Org, hm.h.UserID), token: hm.o.Token,
			org: hm.o.Org, body: map[string]any{"role": r}}), 200)
	}
	role("admin")
	if who("Цветы") != float64(hm.h.UserID) {
		t.Errorf("стал админом — воскресенье его: %v", who("Цветы"))
	}
	role("helper")
	if who("Цветы") != float64(hm.o.UserID) {
		t.Errorf("снова помощник — у него выходной: %v", who("Цветы"))
	}
	if who("Мастер") != float64(hm.h.UserID) {
		t.Errorf("поставили намеренно — остаётся: %v", who("Мастер"))
	}
}

// RT-62: накануне воскресенья «Борис: завтра выходной» об админе не приходит, о помощнике — приходит.
func TestNoDayOffPushAboutAdmin(t *testing.T) {
	const sat = "2026-12-05"
	e := newEnv(t, 1000)
	hm := rtSetup(e, "dayoffpush")
	withNow(t, sat+"T06:00:00Z")
	was := notify.Now
	notify.Now = func() time.Time { n, _ := time.Parse(time.RFC3339, sat+"T17:02:00Z"); return n } // 19:02 на Кипре
	t.Cleanup(func() { notify.Now = was })
	admin := e.member(hm.o, "admin", "dayoffpush")
	e.db.Model(&models.Membership{}).Where("organization_id = ?", hm.o.Org).Update("days_off", "7")
	e.db.Model(&models.Organization{}).Where("id = ?", hm.o.Org).Update("timezone", "Europe/Nicosia")
	for title, uid := range map[string]uint{"Дело админа": admin.UserID, "Дело помощника": hm.h.UserID} {
		e.routine(hm.o, map[string]any{"kind": "other", "title": title, "repeat_kind": "every_n", "every_n": 1, "time_mode": "any", "assigned_to_user_id": uid})
	}
	e.db.Create(&models.PushDevice{UserID: hm.o.UserID, Token: "ExponentPushToken[" + uniq() + "]", Platform: "ios", LastSeenAt: time.Now()})
	w := &notify.Worker{DB: e.db, EnsureDay: handlers.EnsureDay(e.db)}
	w.ScheduleTimed()
	var ns []models.Notification
	e.db.Where("organization_id = ? AND kind = ?", hm.o.Org, notify.KindDayOff).Find(&ns)
	if len(ns) != 1 || ns[0].UserID != hm.o.UserID || ns[0].DedupKey != fmt.Sprintf("dayoff:%d:%d:%d:2026-12-06", hm.o.Org, hm.o.UserID, hm.h.UserID) {
		t.Errorf("завтра выходной: %+v", ns)
	}
}
