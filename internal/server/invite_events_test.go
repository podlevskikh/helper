package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/auth"
	"podlevskikh/awesomeProject/internal/models"
)

// Журнал приглашений (INV-33, INV-34): кто и почему отозвал ссылку, история для админов дома.

func (e *env) inviteEvents(id any) []models.InviteEvent {
	e.t.Helper()
	var evs []models.InviteEvent
	e.db.Where("invite_id = ?", id).Order("id").Find(&evs)
	return evs
}

// lastEvent — последнее событие приглашения: «событие/причина/кто».
func (e *env) lastEvent(id any) string {
	e.t.Helper()
	evs := e.inviteEvents(id)
	if len(evs) == 0 {
		return "нет событий"
	}
	ev := evs[len(evs)-1]
	actor := uint(0)
	if ev.ActorUserID != nil {
		actor = *ev.ActorUserID
	}
	return fmt.Sprintf("%s/%s/%d", ev.Event, ev.Reason, actor)
}

func (e *env) wantEvent(what string, id any, event, reason string, actor uint) {
	e.t.Helper()
	if got, want := e.lastEvent(id), fmt.Sprintf("%s/%s/%d", event, reason, actor); got != want {
		e.t.Errorf("%s: в журнале %s, ждали %s", what, got, want)
	}
}

func (e *env) deadReason(token any) string {
	e.t.Helper()
	w := e.do(req{method: "GET", path: fmt.Sprintf("/invites/%v", token)})
	if w.Code != 410 {
		return fmt.Sprintf("код %d", w.Code)
	}
	js := e.json(w)
	if js["code"] != "invite_used" {
		return fmt.Sprintf("code %v", js["code"])
	}
	return fmt.Sprint(js["reason"])
}

// INV-34: каждый путь отзыва пишет в журнал причину и того, кто это сделал; мёртвая ссылка говорит, почему.
func TestInviteRevokeReasonsLogged(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("evlog")

	// Создание, повторная выдача той же ссылки, правка, ручной отзыв.
	_, inv := e.invite(o, map[string]string{"role": "helper", "name": "Мария"})
	e.wantEvent("создание", inv["id"], models.InviteEventCreated, "", o.UserID)
	_, again := e.invite(o, map[string]string{"role": "helper", "name": "Мария"})
	if again["token"] != inv["token"] {
		t.Fatal("повторное приглашение — другая ссылка")
	}
	e.wantEvent("повтор", inv["id"], models.InviteEventExtended, "", o.UserID)
	e.expect("правка", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/invites/%v", o.Org, inv["id"]), token: o.Token, org: o.Org,
		body: map[string]string{"role": "manager"}}), 200)
	e.wantEvent("правка", inv["id"], models.InviteEventUpdated, "role", o.UserID)
	e.expect("отзыв", e.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/invites/%v", o.Org, inv["id"]), token: o.Token, org: o.Org}), 204)
	e.wantEvent("отзыв", inv["id"], models.InviteEventRevoked, models.InviteRevokeManual, o.UserID)
	e.expect("отзыв ещё раз", e.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/invites/%v", o.Org, inv["id"]), token: o.Token, org: o.Org}), 404)
	if n := len(e.inviteEvents(inv["id"])); n != 4 {
		t.Errorf("событий: %d, ждали 4", n)
	}
	if r := e.deadReason(inv["token"]); r != "revoked" {
		t.Errorf("отозванная ссылка: %s", r)
	}

	// Замена: после ссылки кого-то убрали из команды — повторное приглашение гасит старую.
	h := e.member(o, "helper", "evrep")
	_, stale := e.invite(o, map[string]string{"role": "helper", "name": "Вернись"})
	e.expect("убрать", e.do(req{method: "DELETE", path: memberPath(o, h.UserID), token: o.Token, org: o.Org}), 204)
	_, fresh := e.invite(o, map[string]string{"role": "helper", "name": "Вернись"})
	e.wantEvent("замена", stale["id"], models.InviteEventRevoked, models.InviteRevokeReplaced, o.UserID)
	e.wantEvent("новая", fresh["id"], models.InviteEventCreated, "", o.UserID)

	// Вошёл по одной ссылке — дубль с тем же именем и ролью отозван; вошедший записан.
	_, a := e.invite(o, map[string]string{"role": "helper", "name": "Лан"})
	dup := models.Invite{OrganizationID: o.Org, Name: "лан", Role: models.RoleHelper, Token: "dup" + uniq(), Status: models.InvitePending,
		ExpiresAt: time.Now().Add(time.Hour), InvitedBy: o.UserID}
	e.db.Create(&dup)
	p := e.owner("evdup")
	if code, _ := e.join(a["token"], p); code != 200 {
		t.Fatalf("вступить: %d", code)
	}
	e.wantEvent("вступил", a["id"], models.InviteEventAccepted, "", p.UserID)
	e.wantEvent("дубль", dup.ID, models.InviteEventRevoked, models.InviteRevokeJoinedDup, p.UserID)
	if r := e.deadReason(a["token"]); r != "used" {
		t.Errorf("принятая ссылка: %s", r)
	}

	// Автора убрали из команды (кто убрал — в журнале) или он ушёл сам (он же).
	adm := e.member(o, "admin", "evleft")
	_, byAdm := e.invite(adm, map[string]string{"role": "helper", "name": "От админа"})
	e.expect("убрать админа", e.do(req{method: "DELETE", path: memberPath(o, adm.UserID), token: o.Token, org: o.Org}), 204)
	e.wantEvent("автора убрали", byAdm["id"], models.InviteEventRevoked, models.InviteRevokeInviterLeft, o.UserID)
	adm2 := e.member(o, "admin", "evleft2")
	_, byAdm2 := e.invite(adm2, map[string]string{"role": "helper", "name": "Ещё"})
	e.expect("ушёл сам", e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/leave", o.Org), token: adm2.Token, org: o.Org}), 204)
	e.wantEvent("автор ушёл", byAdm2["id"], models.InviteEventRevoked, models.InviteRevokeInviterLeft, adm2.UserID)

	// Истёкшая ссылка — своя причина.
	_, old := e.invite(o, map[string]string{"role": "helper", "name": "Поздно"})
	e.db.Model(&models.Invite{}).Where("id = ?", old["id"]).Update("expires_at", time.Now().Add(-time.Minute))
	if r := e.deadReason(old["token"]); r != "expired" {
		t.Errorf("истёкшая ссылка: %s", r)
	}
}

// INV-34: автор впервые подтвердил почту (сброс пароля, Apple, Google, код) — его ссылки отозваны защитой аккаунта,
// и журнал говорит именно это, а не «админ отозвал».
func TestInviteRevokedByAccountSecurity(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("evsec")
	e.db.Model(&models.User{}).Where("id = ?", o.UserID).Update("email_verified_at", nil)
	_, inv := e.invite(o, map[string]string{"role": "admin", "name": "Муж"})
	raw := "reset-" + uniq()
	e.db.Create(&models.PasswordReset{UserID: o.UserID, TokenHash: auth.HashToken(raw), ExpiresAt: time.Now().Add(time.Hour)})
	e.expect("сброс пароля", e.do(req{method: "POST", path: "/auth/password/reset", body: map[string]string{"token": raw, "password": "reset-pass-" + uniq()}}), 200)
	e.wantEvent("сброс пароля", inv["id"], models.InviteEventRevoked, models.InviteRevokeAccountSecured, 0) // защита, а не человек
	if r := e.deadReason(inv["token"]); r != "revoked" {
		t.Errorf("ссылка после сброса: %s", r)
	}
}

// INV-33: история приглашений — только админам своего дома; без токенов и почты; статус, причина и имена.
func TestInviteHistory(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("evhist")
	other := e.owner("evhistother")
	helper := e.member(o, "helper", "evhist")
	adm := e.member(o, "admin", "evhist")
	_, kept := e.invite(o, map[string]string{"role": "helper", "name": "Ждём", "email": "wait-" + uniq() + "@test.local"})
	_, gone := e.invite(adm, map[string]string{"role": "manager", "name": "Отменим"})
	e.expect("отзыв", e.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/invites/%v", o.Org, gone["id"]), token: o.Token, org: o.Org}), 204)
	_, late := e.invite(o, map[string]string{"role": "helper", "name": "Поздно"})
	e.db.Model(&models.Invite{}).Where("id = ?", late["id"]).Update("expires_at", time.Now().Add(-time.Minute))

	path := fmt.Sprintf("/orgs/%d/invites/history", o.Org)
	e.expect("помощник", e.do(req{method: "GET", path: path, token: helper.Token, org: o.Org}), 403)
	e.expect("чужой дом", e.do(req{method: "GET", path: path, token: other.Token, org: o.Org}), 403)
	e.expect("чужой дом под своим заголовком", e.do(req{method: "GET", path: path, token: other.Token, org: other.Org}), 403)
	e.expect("плохой limit", e.do(req{method: "GET", path: path + "?limit=x", token: o.Token, org: o.Org}), 400)
	e.expect("админ", e.do(req{method: "GET", path: path, token: adm.Token, org: o.Org}), 200)

	w := e.do(req{method: "GET", path: path, token: o.Token, org: o.Org})
	e.expect("основной админ", w, 200)
	body := w.Body.String()
	for _, secret := range []string{fmt.Sprint(kept["token"]), fmt.Sprint(gone["token"]), "@test.local", "token", "email"} {
		if strings.Contains(body, secret) {
			t.Errorf("в истории лишнее: %q", secret)
		}
	}
	list := e.jsonList(w)
	if len(list) != 5 { // два приглашения из e.member, три своих
		t.Fatalf("приглашений в истории: %d, ждали 5", len(list))
	}
	by := map[float64]map[string]any{}
	for _, x := range list {
		by[x["id"].(float64)] = x
	}
	if g := by[gone["id"].(float64)]; g["status"] != "revoked" || g["revoke_reason"] != "manual" || g["revoked_by_name"] == "" ||
		g["inviter_name"] == "" || g["inviter_name"] == g["revoked_by_name"] || g["role"] != "manager" || g["name"] != "Отменим" {
		t.Errorf("отозванное: %v", g)
	}
	if k := by[kept["id"].(float64)]; k["status"] != "pending" || k["inviter_name"] == "" || len(k["events"].([]any)) != 1 {
		t.Errorf("ждущее: %v", k)
	}
	if l := by[late["id"].(float64)]; l["status"] != "expired" {
		t.Errorf("истёкшее: %v", l)
	}
	accepted := 0
	for _, x := range list {
		if x["status"] == "accepted" && x["accepted_by_name"] != "" {
			accepted++
		}
	}
	if accepted != 2 {
		t.Errorf("принятых с именем вошедшего: %d, ждали 2", accepted)
	}
	if l := e.jsonList(e.do(req{method: "GET", path: path + "?limit=2", token: o.Token, org: o.Org})); len(l) != 2 {
		t.Errorf("limit=2: %d", len(l))
	}
	// В чужом доме своей истории нет.
	if l := e.jsonList(e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/invites/history", other.Org), token: other.Token, org: other.Org})); len(l) != 0 {
		t.Errorf("история чужого дома: %d", len(l))
	}
}
