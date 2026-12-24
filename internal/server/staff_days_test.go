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

// Записанные дни помощника (models.StaffDay): по ним считается лента (calendar.Range). Экран «История дней» убрали
// 12.12.2026, затем и журнал изменений, и дни удаливших аккаунт (handlers/old_day_tables.go).

type staffDays struct {
	*env
	o, h acct
}

// newStaffDays — дом, где помощник с 2 ноября 2026 (пн), выходной — воскресенье, без праздников. «Сегодня» — now.
func newStaffDays(t *testing.T, now string) *staffDays {
	e := newEnv(t, 1000)
	withNow(t, "2026-11-02T08:00:00Z")
	o := e.owner("days")
	x := &staffDays{env: e, o: o, h: e.member(o, "helper", "days")}
	e.db.Model(&models.Membership{}).Where("user_id = ?", x.h.UserID).
		UpdateColumns(map[string]any{"created_at": time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC), "holiday_country": "-", "days_off": "7"})
	withNow(t, now)
	return x
}

func (x *staffDays) path(s string) string {
	return fmt.Sprintf("/orgs/%d/members/%d/%s", x.o.Org, x.h.UserID, s)
}

func (x *staffDays) send(method, path string, body any) *httptest.ResponseRecorder {
	return x.do(req{method: method, path: path, token: x.o.Token, org: x.o.Org, body: body})
}

func (x *staffDays) set(body map[string]any) {
	x.t.Helper()
	x.expect("настройки", x.send("PATCH", x.path("schedule-settings"), body), 200)
}

func (x *staffDays) override(body map[string]any) uint {
	x.t.Helper()
	w := x.send("POST", x.path("day-overrides"), body)
	x.expect("особый день", w, 201)
	id, _ := x.json(w)["id"].(float64)
	return uint(id)
}

// recorded — записанные дни помощника после ежечасной записи.
func (x *staffDays) recorded() map[string]models.StaffDay {
	x.t.Helper()
	calendar.CloseAll(x.db)
	var rows []models.StaffDay
	x.db.Where("user_id = ?", x.h.UserID).Find(&rows)
	out := map[string]models.StaffDay{}
	for _, r := range rows {
		out[r.Date.UTC().Format("2006-01-02")] = r
	}
	return out
}

// lane — лента дней помощника глазами владелицы.
func (x *staffDays) lane(from, to string) map[string]map[string]any {
	x.t.Helper()
	w := x.send("GET", fmt.Sprintf("/orgs/%d/calendar?user_id=%d&from=%s&to=%s", x.o.Org, x.h.UserID, from, to), nil)
	x.expect("лента", w, 200)
	out := map[string]map[string]any{}
	for _, d := range x.jsonList(w) {
		out[d["date"].(string)] = d
	}
	return out
}

// CAL-05: смена выходных, страны праздников и списка праздников прошлое не переписывает.
func TestRecordedDaysKeepPastSchedule(t *testing.T) {
	x := newStaffDays(t, "2026-11-16T10:00:00Z")
	x.set(map[string]any{"days_off": []int{3}}) // со среды
	if n := len(x.recorded()); n != 14 {
		t.Fatalf("дней %d, ждали 14 (2–15 ноября)", n)
	}
	cal := x.lane("2026-11-08", "2026-11-18")
	if cal["2026-11-08"]["working"] != false || cal["2026-11-11"]["working"] != true || cal["2026-11-15"]["working"] != false ||
		cal["2026-11-18"]["working"] != false {
		t.Errorf("прошлое переписано или новый график не действует: %v", cal)
	}
	// Новый график действует с того дня, как его поставили.
	withNow(t, "2026-11-20T10:00:00Z")
	x.recorded()
	cal = x.lane("2026-11-15", "2026-11-18")
	if cal["2026-11-18"]["working"] != false || cal["2026-11-15"]["working"] != false {
		t.Errorf("новый график: %v %v", cal["2026-11-18"], cal["2026-11-15"])
	}
}

// CAL-06: праздник записан в день; список праздников обновился — прошлое прежнее.
func TestRecordedDaysKeepHoliday(t *testing.T) {
	x := newStaffDays(t, "2026-11-10T10:00:00Z")
	code := "ZZ"
	x.db.Where("country_code = ?", code).Delete(&models.PublicHoliday{})
	x.db.Create(&models.PublicHoliday{CountryCode: code, Date: time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC), Name: "Праздник"})
	x.db.Model(&models.Membership{}).Where("user_id = ?", x.h.UserID).UpdateColumn("holiday_country", code)
	x.override(map[string]any{"kind": "work", "start_date": "2026-11-05"})
	if err := calendar.CloseCountry(x.db, code); err != nil {
		t.Fatal(err)
	}
	x.db.Where("country_code = ?", code).Delete(&models.PublicHoliday{})
	if d := x.lane("2026-11-05", "2026-11-05")["2026-11-05"]; d["holiday"] != "Праздник" || d["working"] != true {
		t.Errorf("праздник: %v", d)
	}
}

// CAL-07: отгул на ту же дату заменяет рабочий день, а отменённый день не остаётся нигде.
func TestDayOverrideReplaced(t *testing.T) {
	x := newStaffDays(t, "2026-11-16T10:00:00Z")
	x.override(map[string]any{"kind": "work", "start_date": "2026-11-22"})
	id := x.override(map[string]any{"kind": "day_off", "start_date": "2026-11-22"})
	var rows []models.StaffDayOverride
	x.db.Where("user_id = ?", x.h.UserID).Find(&rows)
	if len(rows) != 1 || rows[0].Kind != "day_off" || rows[0].CreatedBy != x.o.UserID {
		t.Errorf("после замены: %+v", rows)
	}
	x.expect("отменить", x.send("DELETE", x.path(fmt.Sprintf("day-overrides/%d", id)), nil), 200)
	x.db.Where("user_id = ?", x.h.UserID).Find(&rows)
	if len(rows) != 0 {
		t.Errorf("после отмены: %+v", rows)
	}
}

// CAL-08: отгул — оплачивается или нет; к отпуску отметки нет. Поменять оплату задним числом больше нельзя
// (это было только в истории дней).
func TestDayOffPaid(t *testing.T) {
	x := newStaffDays(t, "2026-11-16T10:00:00Z")
	a := x.override(map[string]any{"kind": "day_off", "start_date": "2026-11-09", "paid": true})
	x.override(map[string]any{"kind": "day_off", "start_date": "2026-11-10", "paid": false})
	x.override(map[string]any{"kind": "vacation", "start_date": "2026-11-12", "end_date": "2026-11-13", "paid": true})
	cal := x.lane("2026-11-09", "2026-11-12")
	if cal["2026-11-09"]["paid"] != true || cal["2026-11-10"]["paid"] != false || cal["2026-11-12"]["paid"] != nil {
		t.Errorf("оплата: %v", cal)
	}
	x.expect("смены оплаты нет", x.send("PATCH", x.path(fmt.Sprintf("day-overrides/%d", a)), map[string]any{"paid": false}), 404)
}

// CAL-09: дата начала работы раньше вступления — дни восстановлены по графику и помечены; позже — восстановленные стёрты.
func TestWorkStartedOn(t *testing.T) {
	x := newStaffDays(t, "2026-11-16T10:00:00Z")
	x.set(map[string]any{"work_started_on": "2026-10-26", "days_off": []int{3}}) // заполняем по новому графику
	days := x.recorded()
	if !days["2026-10-28"].Weekly || days["2026-11-04"].Weekly {
		t.Errorf("среды: %+v %+v", days["2026-10-28"], days["2026-11-04"])
	}
	if len(days) != 21 || !days["2026-10-26"].Restored || days["2026-11-02"].Restored {
		t.Errorf("дней %d: %+v %+v", len(days), days["2026-10-26"], days["2026-11-02"])
	}
	x.set(map[string]any{"work_started_on": "2026-11-09"})
	if n := len(x.recorded()); n != 14 {
		t.Errorf("дней %d, ждали 14: восстановленные до вступления стёрты", n)
	}
	// Опечатка в годе исправлена — лишнего не остаётся; не помощнику дату не поставить; из будущего — тоже.
	x.set(map[string]any{"work_started_on": "2025-10-26"})
	x.set(map[string]any{"work_started_on": "2026-10-26"})
	if n := len(x.recorded()); n != 21 {
		t.Errorf("строк %d, ждали 21", n)
	}
	x.expect("не помощник", x.send("PATCH", fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", x.o.Org, x.o.UserID), map[string]any{"work_started_on": "2026-10-26"}), 400)
	x.expect("из будущего", x.send("PATCH", x.path("schedule-settings"), map[string]any{"work_started_on": "2026-12-01"}), 400)
}

// CAL-10: заметки к особому дню помощнику не отдаём; «Истории дней» больше нет — её адресов тоже.
func TestDayNoteHiddenHistoryGone(t *testing.T) {
	x := newStaffDays(t, "2026-11-16T10:00:00Z")
	x.override(map[string]any{"kind": "day_off", "start_date": "2026-11-10", "note": "секрет"})
	get := func(a acct, p string) *httptest.ResponseRecorder {
		return x.do(req{method: "GET", path: p, token: a.Token, org: x.o.Org})
	}
	for _, p := range []string{fmt.Sprintf("/orgs/%d/calendar?from=2026-11-10&to=2026-11-10", x.o.Org), "/helper/api/schedule/date/2026-11-10"} {
		w := get(x.h, p)
		if w.Code == 404 {
			continue
		}
		if strings.Contains(w.Body.String(), "секрет") {
			t.Errorf("%s отдаёт заметку помощнику", p)
		}
	}
	for _, p := range []string{x.path("day-history"), "/me/day-history", fmt.Sprintf("/orgs/%d/former-members", x.o.Org),
		fmt.Sprintf("/orgs/%d/former-staff/1/day-history", x.o.Org)} {
		x.expect("убранный адрес "+p, get(x.o, p), 404)
	}
}

// CAL-11: убрали из команды — дни до ухода записаны; вернулся — дни перерыва не появляются.
func TestRecordedDaysOfLeftMember(t *testing.T) {
	x := newStaffDays(t, "2026-11-10T10:00:00Z")
	x.expect("убрать", x.send("DELETE", fmt.Sprintf("/orgs/%d/members/%d", x.o.Org, x.h.UserID), nil), 204)
	withNow(t, "2026-11-20T10:00:00Z")
	if n := len(x.recorded()); n != 9 {
		t.Errorf("дней %d, ждали 9", n)
	}
	// Вернулся.
	x.db.Model(&models.Membership{}).Where("user_id = ?", x.h.UserID).UpdateColumn("updated_at", time.Now().Add(-time.Hour))
	w := x.send("POST", fmt.Sprintf("/orgs/%d/invites", x.o.Org), map[string]string{"role": "helper"})
	token, _ := x.json(w)["token"].(string)
	x.expect("вернуться", x.do(req{method: "POST", path: "/invites/" + token + "/join", token: x.h.Token}), 200)
	withNow(t, "2026-11-25T10:00:00Z")
	days := x.recorded()
	_, gap := days["2026-11-15"]
	_, back := days["2026-11-20"]
	if len(days) != 14 || gap || !back {
		t.Errorf("после возвращения дней %d", len(days))
	}
}

// CAL-12: удалил аккаунт — его дни и особые дни стираются сразу, дому не остаётся ничего, уведомления нет.
func TestAccountDeletionDropsDays(t *testing.T) {
	x := newStaffDays(t, "2026-11-16T10:00:00Z")
	x.override(map[string]any{"kind": "day_off", "start_date": "2026-11-10", "note": "секрет", "paid": true})
	if len(x.recorded()) == 0 {
		t.Fatal("дни не записаны")
	}
	if err := x.db.Transaction(func(tx *gorm.DB) error { return handlers.DeleteAccount(tx, x.h.UserID) }); err != nil {
		t.Fatal(err)
	}
	for _, m := range []any{&models.StaffDay{}, &models.StaffDayOverride{}} {
		var n int64
		x.db.Model(m).Where("organization_id = ?", x.o.Org).Count(&n)
		if n != 0 {
			t.Errorf("%T: осталось %d", m, n)
		}
	}
	var n int64
	x.db.Model(&models.Notification{}).Where("organization_id = ? AND kind = ?", x.o.Org, "account_deleted").Count(&n)
	if n != 0 {
		t.Errorf("уведомлений «удалил аккаунт» %d", n)
	}
}

// CAL-13: роль сменили — дни помощника на месте, дальше не пишем; вернули — с этого дня.
func TestRecordedDaysRoleChange(t *testing.T) {
	x := newStaffDays(t, "2026-11-10T10:00:00Z")
	role := func(r string) {
		x.expect("роль", x.send("PATCH", fmt.Sprintf("/orgs/%d/members/%d", x.o.Org, x.h.UserID), map[string]string{"role": r}), 200)
	}
	role("manager")
	withNow(t, "2026-11-20T10:00:00Z")
	if n := len(x.recorded()); n != 9 {
		t.Errorf("дней %d, ждали 9", n)
	}
	role("helper")
	withNow(t, "2026-11-22T10:00:00Z")
	if n := len(x.recorded()); n != 11 {
		t.Errorf("дней %d, ждали 11", n)
	}
}

// CAL-14: день записывается по дате дома, повторная запись ничего не меняет.
func TestCloseDaysIdempotent(t *testing.T) {
	x := newStaffDays(t, "2026-11-10T22:30:00Z") // в Никосии уже 11-е
	x.recorded()
	days := x.recorded()
	if _, ok := days["2026-11-10"]; len(days) != 9 || !ok {
		t.Errorf("дней %d", len(days))
	}
}

// CAL-21: модератор не видит отметку об оплате и ушедших; админ видит.
func TestCalendarHidesPaid(t *testing.T) {
	x := newStaffDays(t, "2026-11-16T10:00:00Z")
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
func TestRecordedDaysNotResurrected(t *testing.T) {
	x := newStaffDays(t, "2026-11-16T10:00:00Z")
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
func TestRecordedDaysConcurrent(t *testing.T) {
	for i := 0; i < 5; i++ {
		t.Run(fmt.Sprint(i), recordedDaysRace)
	}
}

func recordedDaysRace(t *testing.T) {
	x := newStaffDays(t, "2026-11-16T10:00:00Z")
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
			return x.send("GET", fmt.Sprintf("/orgs/%d/calendar?user_id=%d&from=2026-11-02&to=2026-11-20", x.o.Org, x.h.UserID), nil)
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
func TestRecordedDaysWaitForHolidays(t *testing.T) {
	x := newStaffDays(t, "2026-11-10T10:00:00Z")
	x.db.Where("country_code = ?", "ZY").Delete(&models.PublicHoliday{})
	x.db.Model(&models.Membership{}).Where("user_id = ?", x.h.UserID).UpdateColumn("holiday_country", "ZY")
	if n := len(x.recorded()); n != 1 { // 2-е: ждём не дольше недели
		t.Errorf("дней %d, ждали 1", n)
	}
	x.db.Create(&models.PublicHoliday{CountryCode: "ZY", Date: time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC), Name: "Праздник"})
	if days := x.recorded(); len(days) != 8 || days["2026-11-05"].Holiday != "Праздник" {
		t.Errorf("дней %d: %+v", len(days), days["2026-11-05"])
	}
}

// CAL-25: в один день ушёл и вернулся — сегодняшний день не записан; дата начала внутри перерыва заполняет его до возвращения.
func TestRecordedDaysSameDayReturn(t *testing.T) {
	x := newStaffDays(t, "2026-11-10T10:00:00Z")
	role := func(r string) {
		x.expect("роль", x.send("PATCH", fmt.Sprintf("/orgs/%d/members/%d", x.o.Org, x.h.UserID), map[string]string{"role": r}), 200)
	}
	role("manager")
	role("helper")
	days := x.recorded()
	if _, today := days["2026-11-10"]; today || len(days) != 8 {
		t.Errorf("дней %d, сегодняшний записан: %v", len(days), today)
	}
	role("manager")
	withNow(t, "2026-11-20T10:00:00Z")
	role("helper")
	withNow(t, "2026-11-21T10:00:00Z")
	x.recorded()
	x.set(map[string]any{"work_started_on": "2026-11-16"})
	days = x.recorded()
	_, gap := days["2026-11-15"]
	if gap || !days["2026-11-16"].Restored || days["2026-11-20"].Restored || days["2026-11-20"].Date.IsZero() {
		t.Errorf("перерыв: %+v %+v", days["2026-11-16"], days["2026-11-20"])
	}
}

// CAL-27: удаление аккаунта с несколькими домами: свой дом удалён целиком, переданный жив, а в чужом, где человек был
// помощником, его дней не осталось.
func TestRecordedDaysDeleteAccountManyHomes(t *testing.T) {
	x := newStaffDays(t, time.Now().UTC().Format("2006-01-02")+"T10:00:00Z")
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
	for _, m := range []any{&models.StaffDay{}, &models.StaffDayOverride{}} {
		if n := count(m, gone.Org); n != 0 {
			t.Errorf("удалённый дом: осталось %T: %d", m, n)
		}
	}
	if n := count(&models.StaffDay{}, kept.Org); n != keptDays {
		t.Errorf("переданный дом: дней %d, было %d", n, keptDays)
	}
	if n := count(&models.StaffDay{}, x.o.Org); n != 0 {
		t.Errorf("дом, где был помощником: дней удалённого %d", n)
	}
	// Новый основной админ видит ленту дней помощника переданного дома.
	today := time.Now().UTC().Format("2006-01-02")
	x.expect("наследник", x.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/calendar?user_id=%d&from=%s&to=%s", kept.Org, keptHelper.UserID, today, today),
		token: heir.Token, org: kept.Org}), 200)
}
