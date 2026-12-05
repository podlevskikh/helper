package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// TEAM-SETUP-02…05: напоминание «настроить день нового помощника» через API.
// Шаги считает сервер: выходные (в приглашении или на карточке) и хотя бы одна повторяющаяся задача.

// joinAs приглашает человека (body — тело приглашения) и принимает ссылку новым аккаунтом.
func (e *env) joinWith(o acct, body map[string]any) acct {
	e.t.Helper()
	w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/invites", o.Org), token: o.Token, org: o.Org, body: body})
	if w.Code != 201 && w.Code != 200 {
		e.t.Fatalf("приглашение: %d %s", w.Code, w.Body.String())
	}
	token := e.json(w)["token"]
	email := "setup-" + uniq() + "@test.local"
	pw := "member-pass-" + uniq()
	w = e.do(req{method: "POST", path: fmt.Sprintf("/invites/%v/accept", token), body: map[string]string{"name": "Мария", "password": pw, "email": email}})
	if w.Code != 200 {
		e.t.Fatalf("принятие: %d %s", w.Code, w.Body.String())
	}
	a := authAcct(e, e.json(w), email, pw)
	a.Org = o.Org
	return a
}

// memberRow — участник из GET /members по user_id.
func (e *env) memberRow(by acct, userID uint) map[string]any {
	e.t.Helper()
	w := e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/members", by.Org), token: by.Token, org: by.Org})
	e.expect("команда", w, 200)
	for _, m := range e.jsonList(w) {
		if uint(m["user_id"].(float64)) == userID {
			return m
		}
	}
	e.t.Fatalf("нет участника %d", userID)
	return nil
}

func setupOf(m map[string]any) map[string]any {
	s, _ := m["setup"].(map[string]any)
	return s
}

func TestDaySetupSteps(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("setup")

	// TEAM-SETUP-02: выходные выбрали в приглашении (из «Настроек» или «Кого пригласить») — шаг 1 из 2 сделан.
	maria := e.joinWith(o, map[string]any{"role": "helper", "name": "Мария", "days_off": []int{6, 7}})
	s := setupOf(e.memberRow(o, maria.UserID))
	if s == nil || s["days_off"] != true || s["routines"] != false || s["done"] != 1.0 || s["total"] != 2.0 || s["hidden"] != false {
		t.Fatalf("Мария после входа: %v", s)
	}
	if r, _ := e.memberRow(o, maria.UserID)["routines"].(map[string]any); r == nil || r["count"] != 0.0 {
		t.Errorf("строка «Распорядок» без задач: %v", r)
	}

	// Ссылка без выходных (старая) — 0 из 2.
	nina := e.joinWith(o, map[string]any{"role": "helper", "name": "Нина"})
	if s := setupOf(e.memberRow(o, nina.UserID)); s == nil || s["done"] != 0.0 {
		t.Fatalf("Нина без выходных: %v", s)
	}

	// TEAM-SETUP-03: крестик на «Доме» прячет только карточку — шаги остаются (блок и метка).
	e.expect("крестик", e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/members/%d/day-setup/hide", o.Org, nina.UserID), token: o.Token, org: o.Org}), 204)
	e.expect("крестик ещё раз", e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/members/%d/day-setup/hide", o.Org, nina.UserID), token: o.Token, org: o.Org}), 204)
	if s := setupOf(e.memberRow(o, nina.UserID)); s == nil || s["hidden"] != true || s["done"] != 0.0 {
		t.Fatalf("Нина после крестика: %v", s)
	}
	// Выходные сохранили на карточке, даже те же самые, — шаг сделан.
	e.expect("выходные", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", o.Org, nina.UserID), token: o.Token, org: o.Org,
		body: map[string]any{"days_off": []int{7}}}), 200)
	if s := setupOf(e.memberRow(o, nina.UserID)); s == nil || s["days_off"] != true || s["done"] != 1.0 {
		t.Fatalf("Нина после выходных: %v", s)
	}
	// Правка выходных Нины не трогает шаги Марии.
	if s := setupOf(e.memberRow(o, maria.UserID)); s["done"] != 1.0 {
		t.Fatalf("Мария: %v", s)
	}

	// TEAM-SETUP-04: первая повторяющаяся задача — всё настроено, напоминания нет; строка «Распорядок» с названиями.
	for _, r := range []struct{ title, at string }{{"Ужин", "19:00"}, {"Завтрак", "08:00"}, {"Стирка", ""}, {"Прогулка", "11:00"}} {
		body := map[string]any{"kind": "other", "title": r.title, "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
			"time_mode": "any", "assigned_to_user_id": maria.UserID}
		if r.at != "" {
			body["time_mode"], body["times"] = "exact", []string{r.at}
		}
		e.expect("задача "+r.title, e.do(req{method: "POST", path: "/admin/api/routines", token: o.Token, org: o.Org, body: body}), 201)
	}
	row := e.memberRow(o, maria.UserID)
	if s := setupOf(row); s != nil {
		t.Errorf("Мария настроена, а напоминание есть: %v", s)
	}
	r, _ := row["routines"].(map[string]any)
	if r == nil || r["count"] != 4.0 || fmt.Sprint(r["titles"]) != "[Завтрак Прогулка Ужин]" {
		t.Errorf("строка «Распорядок»: %v", r)
	}

	// TEAM-SETUP-05: админу, основному админу и тем, кто пришёл до функции, напоминания нет.
	admin := e.joinWith(o, map[string]any{"role": "admin", "name": "Алексей"})
	if s := setupOf(e.memberRow(o, admin.UserID)); s != nil {
		t.Errorf("админ: %v", s)
	}
	if s := setupOf(e.memberRow(o, o.UserID)); s != nil {
		t.Errorf("основной админ: %v", s)
	}
	old := e.joinWith(o, map[string]any{"role": "helper", "name": "Ольга"})
	e.db.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ?", old.UserID, o.Org).Update("day_setup_from", nil)
	if s := setupOf(e.memberRow(o, old.UserID)); s != nil {
		t.Errorf("пришла до функции: %v", s)
	}

	// Участник (manager) видит команду без шагов и задач; закрыть карточку не может.
	mgr := e.joinWith(o, map[string]any{"role": "manager", "name": "Борис"})
	if m := e.memberRow(mgr, nina.UserID); m["setup"] != nil || m["routines"] != nil {
		t.Errorf("участник видит лишнее: %v", m)
	}
	e.expect("крестик участника", e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/members/%d/day-setup/hide", o.Org, nina.UserID), token: mgr.Token, org: o.Org}), 403)
	// Чужой дом — не найдён.
	other := e.owner("setup-other")
	e.expect("чужой дом", e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/members/%d/day-setup/hide", other.Org, nina.UserID), token: other.Token, org: other.Org}), 404)
}
