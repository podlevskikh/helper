package server

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/models"
)

// История дней помощника: CAL-05…CAL-14 (docs/qa/test-cases.md во фронте).

type hist struct {
	*env
	o, h acct
}

// newHist — дом, где помощник с 2 ноября 2026 (пн), выходной — воскресенье, без праздников. «Сегодня» — now.
func newHist(t *testing.T, now string) *hist {
	e := newEnv(t, 1000)
	withNow(t, "2026-11-02T08:00:00Z")
	o := e.owner("hist")
	x := &hist{env: e, o: o, h: e.member(o, "helper", "hist")}
	e.db.Model(&models.Membership{}).Where("user_id = ?", x.h.UserID).
		UpdateColumns(map[string]any{"created_at": time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC), "holiday_country": "-", "days_off": "7"})
	withNow(t, now)
	return x
}

func (x *hist) path(s string) string {
	return fmt.Sprintf("/orgs/%d/members/%d/%s", x.o.Org, x.h.UserID, s)
}

func (x *hist) send(method, path string, body any) *httptest.ResponseRecorder {
	return x.do(req{method: method, path: path, token: x.o.Token, org: x.o.Org, body: body})
}

func (x *hist) set(body map[string]any) {
	x.t.Helper()
	x.expect("настройки", x.send("PATCH", x.path("schedule-settings"), body), 200)
}

func (x *hist) override(body map[string]any) uint {
	x.t.Helper()
	w := x.send("POST", x.path("day-overrides"), body)
	x.expect("особый день", w, 201)
	id, _ := x.json(w)["id"].(float64)
	return uint(id)
}

func (x *hist) history() (map[string]map[string]any, map[string]any, []any) {
	x.t.Helper()
	w := x.send("GET", x.path("day-history"), nil)
	x.expect("история", w, 200)
	v := x.json(w)
	days := map[string]map[string]any{}
	for _, d := range v["days"].([]any) {
		m := d.(map[string]any)
		days[m["date"].(string)] = m
	}
	ev, _ := v["events"].([]any)
	return days, v["totals"].(map[string]any), ev
}

// CAL-05: смена выходных, страны праздников и списка праздников прошлое не переписывает.
func TestHistoryKeepsPastSchedule(t *testing.T) {
	x := newHist(t, "2026-11-16T10:00:00Z")
	x.set(map[string]any{"days_off": []int{3}}) // со среды
	days, totals, _ := x.history()
	if len(days) != 14 {
		t.Fatalf("дней %d, ждали 14 (2–15 ноября)", len(days))
	}
	if days["2026-11-08"]["working"] != false || days["2026-11-15"]["working"] != false || days["2026-11-11"]["working"] != true {
		t.Errorf("прошлое переписано: %v", days)
	}
	if totals["working"].(float64) != 12 || totals["not_working"].(float64) != 2 || totals["weekly"].(float64) != 2 {
		t.Errorf("итоги: %v", totals)
	}
	// Лента дней показывает то же самое.
	w := x.send("GET", fmt.Sprintf("/orgs/%d/calendar?user_id=%d&from=2026-11-08&to=2026-11-18", x.o.Org, x.h.UserID), nil)
	cal := x.jsonList(w)
	if cal[0]["working"] != false || cal[3]["working"] != true || cal[10]["working"] != false {
		t.Errorf("лента: %v", cal)
	}
	// Новый график действует с сегодняшнего дня.
	withNow(t, "2026-11-20T10:00:00Z")
	days, _, _ = x.history()
	if days["2026-11-18"]["working"] != false || days["2026-11-15"]["working"] != false {
		t.Errorf("новый график: %v %v", days["2026-11-18"], days["2026-11-15"])
	}
}

// CAL-06: праздник записан в день; список праздников обновился — прошлое прежнее.
func TestHistoryKeepsHoliday(t *testing.T) {
	x := newHist(t, "2026-11-10T10:00:00Z")
	code := "ZZ"
	x.db.Where("country_code = ?", code).Delete(&models.PublicHoliday{})
	x.db.Create(&models.PublicHoliday{CountryCode: code, Date: time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC), Name: "Праздник"})
	x.db.Model(&models.Membership{}).Where("user_id = ?", x.h.UserID).UpdateColumn("holiday_country", code)
	x.override(map[string]any{"kind": "work", "start_date": "2026-11-05"})
	if err := calendar.CloseCountry(x.db, code); err != nil {
		t.Fatal(err)
	}
	x.db.Where("country_code = ?", code).Delete(&models.PublicHoliday{})
	days, totals, _ := x.history()
	if d := days["2026-11-05"]; d["holiday"] != "Праздник" || d["working"] != true || d["usual_working"] != false {
		t.Errorf("праздник: %v", d)
	}
	if totals["holiday_work"].(float64) != 1 {
		t.Errorf("итоги: %v", totals)
	}
}

// CAL-07: поставили, заменили, отменили — всё в журнале, с автором; правка прошедшего дня помечена.
func TestHistoryJournal(t *testing.T) {
	x := newHist(t, "2026-11-16T10:00:00Z")
	id := x.override(map[string]any{"kind": "work", "start_date": "2026-11-15", "note": "гости"}) // вчера, воскресенье
	days, totals, ev := x.history()
	if d := days["2026-11-15"]; d["working"] != true || d["corrected"] != true || d["note"] != "гости" {
		t.Errorf("выход в воскресенье: %v", d)
	}
	if totals["weekend_work"].(float64) != 1 {
		t.Errorf("итоги: %v", totals)
	}
	n := len(ev)
	x.expect("отменить", x.send("DELETE", x.path(fmt.Sprintf("day-overrides/%d", id)), nil), 200)
	days, _, ev = x.history()
	if days["2026-11-15"]["working"] != false || len(ev) != n+1 {
		t.Errorf("после отмены: %v, записей %d", days["2026-11-15"], len(ev))
	}
	first := ev[0].(map[string]any)
	if first["action"] != "override_removed" || first["kind"] != "work" || first["note"] != "гости" || first["by_name"] == "" || first["created_by"].(float64) != float64(x.o.UserID) {
		t.Errorf("запись об отмене: %v", first)
	}
	// Замена: отгул вместо рабочего дня — прежнее тоже в журнале.
	x.override(map[string]any{"kind": "work", "start_date": "2026-11-22"})
	x.override(map[string]any{"kind": "day_off", "start_date": "2026-11-22"})
	var removed int64
	x.db.Model(&models.StaffDayEvent{}).Where("user_id = ? AND action = ?", x.h.UserID, models.DayEventRemoved).Count(&removed)
	if removed != 2 {
		t.Errorf("убранных записей %d, ждали 2", removed)
	}
	// Настройка: было → стало; то же значение записи не даёт.
	x.set(map[string]any{"days_off": []int{6, 7}})
	x.set(map[string]any{"days_off": []int{6, 7}})
	var sched []models.StaffDayEvent
	x.db.Where("user_id = ? AND action = ?", x.h.UserID, models.DayEventSchedule).Find(&sched)
	if len(sched) != 1 || sched[0].Before != "7" || sched[0].After != "6,7" {
		t.Errorf("настройки в журнале: %+v", sched)
	}
}

// CAL-08: отгул — оплачивается или нет, в том числе позже; к отпуску отметки нет.
func TestDayOffPaid(t *testing.T) {
	x := newHist(t, "2026-11-16T10:00:00Z")
	a := x.override(map[string]any{"kind": "day_off", "start_date": "2026-11-09", "paid": true})
	x.override(map[string]any{"kind": "day_off", "start_date": "2026-11-10", "paid": false})
	x.override(map[string]any{"kind": "day_off", "start_date": "2026-11-11"})
	v := x.override(map[string]any{"kind": "vacation", "start_date": "2026-11-12", "end_date": "2026-11-13"})
	_, totals, _ := x.history()
	if totals["day_off"].(float64) != 3 || totals["day_off_paid"].(float64) != 1 || totals["day_off_unpaid"].(float64) != 1 || totals["vacation"].(float64) != 2 {
		t.Errorf("итоги: %v", totals)
	}
	x.expect("поменять", x.send("PATCH", x.path(fmt.Sprintf("day-overrides/%d", a)), map[string]any{"paid": false}), 200)
	x.expect("у отпуска нельзя", x.send("PATCH", x.path(fmt.Sprintf("day-overrides/%d", v)), map[string]any{"paid": true}), 400)
	x.expect("снять", x.send("PATCH", x.path(fmt.Sprintf("day-overrides/%d", a)), map[string]any{"paid": nil}), 200)
	days, _, _ := x.history()
	if _, has := days["2026-11-09"]["paid"]; has {
		t.Errorf("отметка не снялась: %v", days["2026-11-09"])
	}
}

// CAL-09: дата начала работы: раньше вступления — дни восстановлены и помечены; позже — прежние не входят.
func TestWorkStartedOn(t *testing.T) {
	x := newHist(t, "2026-11-16T10:00:00Z")
	x.set(map[string]any{"work_started_on": "2026-10-26", "days_off": []int{3}}) // заполняем по новому графику
	days, _, _ := x.history()
	if days["2026-10-28"]["working"] != false || days["2026-11-04"]["working"] != true {
		t.Errorf("среды: %v %v", days["2026-10-28"], days["2026-11-04"])
	}
	if len(days) != 21 || days["2026-10-26"]["restored"] != true || days["2026-11-02"]["restored"] == true {
		t.Errorf("дней %d: %v %v", len(days), days["2026-10-26"], days["2026-11-02"])
	}
	x.set(map[string]any{"work_started_on": "2026-11-09"})
	if days, _, _ = x.history(); len(days) != 7 {
		t.Errorf("дней %d, ждали 7", len(days))
	}
	x.set(map[string]any{"work_started_on": ""})
	if days, _, _ = x.history(); len(days) != 14 {
		t.Errorf("дней %d, ждали 14: снова со дня вступления", len(days))
	}
	// Опечатка в годе исправлена — лишнего не остаётся; не помощнику дату не поставить; updated_at не меняется.
	x.set(map[string]any{"work_started_on": "2025-10-26"})
	x.set(map[string]any{"work_started_on": "2026-10-26"})
	var n int64
	x.db.Model(&models.StaffDay{}).Where("user_id = ?", x.h.UserID).Count(&n)
	if n != 21 {
		t.Errorf("строк %d, ждали 21", n)
	}
	x.expect("не помощник", x.send("PATCH", fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", x.o.Org, x.o.UserID), map[string]any{"work_started_on": "2026-10-26"}), 400)
	x.expect("из будущего", x.send("PATCH", x.path("schedule-settings"), map[string]any{"work_started_on": "2026-12-01"}), 400)
}

// CAL-10: своя история — помощнику без заметок и журнала; чужая — только админам; заметки нет и в его календаре.
func TestDayHistoryAccess(t *testing.T) {
	x := newHist(t, "2026-11-16T10:00:00Z")
	other := x.member(x.o, "helper", "hist2")
	mgr := x.member(x.o, "manager", "hist")
	x.override(map[string]any{"kind": "day_off", "start_date": "2026-11-10", "note": "секрет"})
	get := func(a acct, p string) *httptest.ResponseRecorder {
		return x.do(req{method: "GET", path: p, token: a.Token, org: x.o.Org})
	}
	w := get(x.h, x.path("day-history"))
	x.expect("своя", w, 200)
	if s := w.Body.String(); strings.Contains(s, "секрет") || strings.Contains(s, "events") {
		t.Errorf("помощнику отдали лишнее: %s", s)
	}
	x.expect("чужая", get(other, x.path("day-history")), 403)
	x.expect("модератор", get(mgr, x.path("day-history")), 403)
	x.expect("ушедшие — помощнику", get(x.h, fmt.Sprintf("/orgs/%d/former-members", x.o.Org)), 403)
	for _, p := range []string{fmt.Sprintf("/orgs/%d/calendar?from=2026-11-10&to=2026-11-10", x.o.Org), "/me/day-history", "/helper/api/schedule/date/2026-11-10"} {
		w := get(x.h, p)
		if w.Code == 404 {
			continue
		}
		if strings.Contains(w.Body.String(), "секрет") {
			t.Errorf("%s отдаёт заметку помощнику", p)
		}
	}
}

// CAL-11: убрали из команды — история у дома; вернулся — перерыв виден, дни перерыва не появляются.
func TestHistoryOfLeftMember(t *testing.T) {
	x := newHist(t, "2026-11-10T10:00:00Z")
	x.expect("убрать", x.send("DELETE", fmt.Sprintf("/orgs/%d/members/%d", x.o.Org, x.h.UserID), nil), 204)
	withNow(t, "2026-11-20T10:00:00Z")
	list := x.jsonList(x.send("GET", fmt.Sprintf("/orgs/%d/former-members", x.o.Org), nil))
	if len(list) != 1 || list[0]["first_date"] != "2026-11-02" || list[0]["last_date"] != "2026-11-10" || list[0]["name"] == "" {
		t.Fatalf("ушедшие: %v", list)
	}
	if days, _, _ := x.history(); len(days) != 9 {
		t.Errorf("дней %d, ждали 9", len(days))
	}
	// Вернулся.
	x.db.Model(&models.Membership{}).Where("user_id = ?", x.h.UserID).UpdateColumn("updated_at", time.Now().Add(-time.Hour))
	w := x.send("POST", fmt.Sprintf("/orgs/%d/invites", x.o.Org), map[string]string{"role": "helper"})
	token, _ := x.json(w)["token"].(string)
	x.expect("вернуться", x.do(req{method: "POST", path: "/invites/" + token + "/join", token: x.h.Token}), 200)
	withNow(t, "2026-11-25T10:00:00Z")
	days, _, _ := x.history()
	if len(days) != 14 || days["2026-11-15"] != nil || days["2026-11-20"] == nil {
		t.Errorf("после возвращения дней %d: %v", len(days), days["2026-11-15"])
	}
	var joined int64
	x.db.Model(&models.StaffDayEvent{}).Where("user_id = ? AND action = ?", x.h.UserID, models.DayEventJoined).Count(&joined)
	if joined != 2 {
		t.Errorf("записей о вступлении %d, ждали 2", joined)
	}
}

// CAL-12: удалил аккаунт — месяц дни у дома без имени и заметок, админу уведомление; потом их нет.
func TestHistoryAfterAccountDeletion(t *testing.T) {
	x := newHist(t, time.Now().UTC().Format("2006-01-02")+"T10:00:00Z")
	x.db.Model(&models.Membership{}).Where("user_id = ?", x.h.UserID).UpdateColumns(map[string]any{"created_at": time.Now().AddDate(0, 0, -10), "history_from": nil})
	x.override(map[string]any{"kind": "day_off", "start_date": time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02"), "note": "секрет", "paid": true})
	before, totals, _ := x.history()
	if err := x.db.Transaction(func(tx *gorm.DB) error { return handlers.DeleteAccount(tx, x.h.UserID) }); err != nil {
		t.Fatal(err)
	}
	list := x.jsonList(x.send("GET", fmt.Sprintf("/orgs/%d/former-members", x.o.Org), nil))
	if len(list) != 1 || list[0]["name"] != nil || list[0]["user_id"] != nil || list[0]["delete_after"] == nil {
		t.Fatalf("ушедшие: %v", list)
	}
	p := fmt.Sprintf("/orgs/%d/former-staff/%v/day-history", x.o.Org, list[0]["former_id"])
	w := x.send("GET", p, nil)
	x.expect("дни без имени", w, 200)
	v := x.json(w)
	if n := len(v["days"].([]any)); n != len(before)+1 { // и сегодняшний
		t.Errorf("дней %d, было %d", n, len(before))
	}
	if v["totals"].(map[string]any)["day_off_paid"] != totals["day_off_paid"] || strings.Contains(w.Body.String(), "секрет") {
		t.Errorf("ответ: %s", w.Body.String())
	}
	var n int64
	x.db.Model(&models.Notification{}).Where("organization_id = ? AND user_id = ? AND kind = ?", x.o.Org, x.o.UserID, "account_deleted").Count(&n)
	if n != 1 {
		t.Errorf("уведомлений админу %d", n)
	}
	// Месяц прошёл: не видно сразу, строки стирает очистка.
	x.db.Model(&models.StaffFormer{}).Where("organization_id = ?", x.o.Org).Update("delete_after", time.Now().Add(-time.Minute))
	x.expect("срок истёк", x.send("GET", p, nil), 404)
	handlers.RunRetention(x.db)
	x.db.Model(&models.StaffFormerDay{}).Where("organization_id = ?", x.o.Org).Count(&n)
	if n != 0 {
		t.Errorf("осталось дней %d", n)
	}
	x.db.Model(&models.StaffFormer{}).Where("organization_id = ?", x.o.Org).Count(&n)
	if n != 0 {
		t.Errorf("осталось людей %d", n)
	}
}

// CAL-13: роль сменили — дни помощника на месте, дальше не пишем; вернули — с этого дня.
func TestHistoryRoleChange(t *testing.T) {
	x := newHist(t, "2026-11-10T10:00:00Z")
	role := func(r string) {
		x.expect("роль", x.send("PATCH", fmt.Sprintf("/orgs/%d/members/%d", x.o.Org, x.h.UserID), map[string]string{"role": r}), 200)
	}
	role("manager")
	withNow(t, "2026-11-20T10:00:00Z")
	if days, _, _ := x.history(); len(days) != 9 {
		t.Errorf("дней %d, ждали 9", len(days))
	}
	role("helper")
	withNow(t, "2026-11-22T10:00:00Z")
	if days, _, _ := x.history(); len(days) != 11 {
		t.Errorf("дней %d, ждали 11", len(days))
	}
}

// CAL-14: день записывается по дате дома, повторная запись ничего не меняет.
func TestCloseDaysIdempotent(t *testing.T) {
	x := newHist(t, "2026-11-10T22:30:00Z") // в Никосии уже 11-е
	for i := 0; i < 2; i++ {
		calendar.CloseAll(x.db)
	}
	days, _, _ := x.history()
	if len(days) != 9 || days["2026-11-10"] == nil {
		t.Errorf("дней %d: %v", len(days), days["2026-11-10"])
	}
}

// CAL-21: модератор не видит отметку об оплате и ушедших; админ видит.
func TestCalendarHidesPaid(t *testing.T) {
	x := newHist(t, "2026-11-16T10:00:00Z")
	mgr := x.member(x.o, "manager", "paid")
	x.override(map[string]any{"kind": "day_off", "start_date": "2026-11-10", "paid": true})
	p := fmt.Sprintf("/orgs/%d/calendar?user_id=%d&from=2026-11-10&to=2026-11-10", x.o.Org, x.h.UserID)
	w := x.do(req{method: "GET", path: p, token: mgr.Token, org: x.o.Org})
	x.expect("модератор", w, 200)
	if strings.Contains(w.Body.String(), "paid") {
		t.Errorf("модератору отдали оплату: %s", w.Body.String())
	}
	if w := x.send("GET", p, nil); !strings.Contains(w.Body.String(), `"paid":true`) {
		t.Errorf("админ: %s", w.Body.String())
	}
	x.expect("убрать", x.send("DELETE", fmt.Sprintf("/orgs/%d/members/%d", x.o.Org, x.h.UserID), nil), 204)
	x.expect("ушедший — модератору", x.do(req{method: "GET", path: p, token: mgr.Token, org: x.o.Org}), 404)
}

// CAL-22: запись дней не возвращает данные удалённого человека; строки без хозяина стирает очистка.
func TestHistoryNotResurrected(t *testing.T) {
	x := newHist(t, "2026-11-16T10:00:00Z")
	var m models.Membership
	x.db.Where("user_id = ?", x.h.UserID).First(&m)
	if err := x.db.Transaction(func(tx *gorm.DB) error { return handlers.DeleteAccount(tx, x.h.UserID) }); err != nil {
		t.Fatal(err)
	}
	if err := calendar.CloseYesterday(x.db, m); err != nil { // членство прочитали до удаления
		t.Fatal(err)
	}
	count := func() (n int64) {
		x.db.Model(&models.StaffDay{}).Where("user_id = ?", x.h.UserID).Count(&n)
		return
	}
	if n := count(); n != 0 {
		t.Errorf("дни удалённого вернулись: %d", n)
	}
	x.db.Create(&models.StaffDay{OrganizationID: m.OrganizationID, UserID: m.UserID, Date: time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)})
	handlers.RunRetention(x.db)
	if n := count(); n != 0 {
		t.Errorf("строки без хозяина остались: %d", n)
	}
}

// CAL-23: правка графика, особые дни и уход из команды одновременно — без взаимных блокировок.
func TestHistoryConcurrent(t *testing.T) {
	for i := 0; i < 5; i++ {
		t.Run(fmt.Sprint(i), historyRace)
	}
}

func historyRace(t *testing.T) {
	x := newHist(t, "2026-11-16T10:00:00Z")
	var wg sync.WaitGroup
	for _, f := range []func() *httptest.ResponseRecorder{
		func() *httptest.ResponseRecorder {
			return x.send("DELETE", fmt.Sprintf("/orgs/%d/members/%d", x.o.Org, x.h.UserID), nil)
		},
		func() *httptest.ResponseRecorder {
			return x.send("PATCH", x.path("schedule-settings"), map[string]any{"days_off": []int{3}})
		},
		func() *httptest.ResponseRecorder {
			return x.send("POST", x.path("day-overrides"), map[string]any{"kind": "day_off", "start_date": "2026-11-12"})
		},
		func() *httptest.ResponseRecorder {
			calendar.CloseAll(x.db)
			return x.send("GET", x.path("day-history"), nil)
		},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := f(); w.Code >= 500 {
				t.Errorf("код %d: %s", w.Code, w.Body.String())
			}
		}()
	}
	wg.Wait()
}

// CAL-24: праздники страны ещё не загружены — день ждёт, а не записывается рабочим.
func TestHistoryWaitsForHolidays(t *testing.T) {
	x := newHist(t, "2026-11-10T10:00:00Z")
	x.db.Where("country_code = ?", "ZY").Delete(&models.PublicHoliday{})
	x.db.Model(&models.Membership{}).Where("user_id = ?", x.h.UserID).UpdateColumn("holiday_country", "ZY")
	if days, _, _ := x.history(); len(days) != 1 { // 2-е: ждём не дольше недели
		t.Errorf("дней %d, ждали 1", len(days))
	}
	x.db.Create(&models.PublicHoliday{CountryCode: "ZY", Date: time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC), Name: "Праздник"})
	if days, _, _ := x.history(); len(days) != 8 || days["2026-11-05"]["working"] != false {
		t.Errorf("дней %d: %v", len(days), days["2026-11-05"])
	}
}

// CAL-25: в один день ушёл и вернулся — сегодняшний день не записан; дата начала внутри перерыва заполняет его до возвращения.
func TestHistorySameDayReturn(t *testing.T) {
	x := newHist(t, "2026-11-10T10:00:00Z")
	role := func(r string) {
		x.expect("роль", x.send("PATCH", fmt.Sprintf("/orgs/%d/members/%d", x.o.Org, x.h.UserID), map[string]string{"role": r}), 200)
	}
	role("manager")
	role("helper")
	days, _, _ := x.history()
	if days["2026-11-10"] != nil || len(days) != 8 {
		t.Errorf("дней %d, сегодняшний: %v", len(days), days["2026-11-10"])
	}
	role("manager")
	withNow(t, "2026-11-20T10:00:00Z")
	role("helper")
	withNow(t, "2026-11-21T10:00:00Z")
	x.history()
	x.set(map[string]any{"work_started_on": "2026-11-16"})
	if days, _, _ = x.history(); len(days) != 5 || days["2026-11-16"]["restored"] != true || days["2026-11-20"]["restored"] == true {
		t.Errorf("дней %d: %v", len(days), days)
	}
}

// CAL-27: удаление аккаунта с несколькими домами: свой дом удалён целиком, переданный жив, а в чужом, где человек был
// помощником, остались его дни без имени — и только там.
func TestHistoryDeleteAccountManyHomes(t *testing.T) {
	x := newHist(t, time.Now().UTC().Format("2006-01-02")+"T10:00:00Z")
	x.db.Model(&models.Membership{}).Where("user_id = ?", x.h.UserID).UpdateColumns(map[string]any{"created_at": time.Now().AddDate(0, 0, -10), "history_from": nil})
	old := func(a acct, days int) {
		x.db.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ?", a.UserID, a.Org).
			UpdateColumns(map[string]any{"created_at": time.Now().AddDate(0, 0, -days), "history_from": nil, "holiday_country": "-"})
	}
	// Ещё два дома, где тот же человек — основной админ: один удалит, другой передаст.
	mk := func(tag string) (o acct) {
		o = x.owner(tag)
		x.db.Model(&models.Membership{}).Where("organization_id = ? AND user_id = ?", o.Org, o.UserID).UpdateColumn("user_id", x.h.UserID)
		x.db.Model(&models.Organization{}).Where("id = ?", o.Org).UpdateColumn("owner_user_id", x.h.UserID)
		o.UserID, o.Token = x.h.UserID, x.h.Token
		return
	}
	gone, kept := mk("gone"), mk("kept")
	goneHelper := x.member(gone, "helper", "gone")
	heir := x.member(kept, "admin", "kept")
	keptHelper := x.member(kept, "helper", "kept")
	old(goneHelper, 5)
	old(keptHelper, 5)
	calendar.CloseAll(x.db)
	count := func(m any, org uint) (n int64) {
		x.db.Model(m).Where("organization_id = ?", org).Count(&n)
		return
	}
	keptDays := count(&models.StaffDay{}, kept.Org)
	if count(&models.StaffDay{}, gone.Org) == 0 || keptDays == 0 || count(&models.StaffDay{}, x.o.Org) == 0 {
		t.Fatal("дни не записаны")
	}
	w := x.do(req{method: "DELETE", path: "/auth/me", token: x.h.Token, body: map[string]any{"password": x.h.Password,
		"homes": []map[string]any{{"org_id": gone.Org, "delete": true}, {"org_id": kept.Org, "successor_id": heir.UserID}}}})
	x.expect("удалить аккаунт", w, 204)
	for _, m := range []any{&models.StaffDay{}, &models.StaffDayEvent{}, &models.StaffFormer{}, &models.StaffFormerDay{}} {
		if n := count(m, gone.Org); n != 0 {
			t.Errorf("удалённый дом: осталось %T: %d", m, n)
		}
	}
	if n := count(&models.StaffDay{}, kept.Org); n != keptDays {
		t.Errorf("переданный дом: дней %d, было %d", n, keptDays)
	}
	if n := count(&models.StaffFormer{}, kept.Org); n != 0 {
		t.Errorf("админ попал в ушедших помощников переданного дома: %d", n)
	}
	if n := count(&models.StaffFormer{}, x.o.Org); n != 1 {
		t.Errorf("дом, где был помощником: ушедших %d", n)
	}
	var left int64
	x.db.Model(&models.StaffDay{}).Where("user_id = ?", x.h.UserID).Count(&left)
	if left != 0 || count(&models.StaffFormerDay{}, x.o.Org) < 10 {
		t.Errorf("дни: с номером %d, без имени %d", left, count(&models.StaffFormerDay{}, x.o.Org))
	}
	// Новый основной админ видит историю помощника переданного дома.
	x.expect("наследник", x.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/members/%d/day-history", kept.Org, keptHelper.UserID), token: heir.Token, org: kept.Org}), 200)
}
