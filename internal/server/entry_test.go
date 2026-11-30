package server

import (
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// secondHome — ещё один дом, где a тоже основной админ: его завёл другой человек и передал a.
// Прежний основной админ остаётся там админом, есть и помощник.
func (e *env) secondHome(a acct, tag string) (o, helper acct) {
	e.t.Helper()
	o = e.owner(tag)
	helper = e.member(o, "helper", tag)
	e.joinAs(o, a, "admin")
	e.expect("передать дом", e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/transfer-ownership", o.Org), token: o.Token, org: o.Org,
		body: map[string]any{"user_id": a.UserID, "password": o.Password}}), 204)
	return o, helper
}

// joinAs — a присоединяется своим аккаунтом к дому o.
func (e *env) joinAs(o, a acct, role string) {
	e.t.Helper()
	w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/invites", o.Org), token: o.Token, org: o.Org, body: map[string]string{"role": role, "name": "x" + uniq()}})
	tok, _ := e.json(w)["token"].(string)
	e.expect("присоединиться", e.do(req{method: "POST", path: "/invites/" + tok + "/join", token: a.Token}), 200)
}

func (e *env) homeExists(id uint) bool { return e.db.First(&models.Organization{}, id).Error == nil }

func (e *env) userExists(id uint) bool { return e.db.First(&models.User{}, id).Error == nil }

func (e *env) roleIn(org, user uint) models.Role {
	var m models.Membership
	e.db.Where("user_id = ? AND organization_id = ? AND status = ?", user, org, models.MembershipActive).First(&m)
	return m.Role
}

func (e *env) deleteMe(a acct, org uint, body map[string]any) *httptest.ResponseRecorder {
	b := map[string]any{"password": a.Password}
	for k, v := range body {
		b[k] = v
	}
	return e.do(req{method: "DELETE", path: "/auth/me", token: a.Token, org: org, body: b})
}

// DEL-10: старое приложение спрашивает про открытый дом — остальные дома это согласие не трогает.
func TestDeleteAccountOldClientOneConsent(t *testing.T) {
	e := newEnv(t, 1000)
	a := e.owner("old1")
	e.member(a, "helper", "old1")
	o2, _ := e.secondHome(a, "old2")

	for _, org := range []uint{a.Org, o2.Org, 0} {
		w := e.deleteMe(a, org, map[string]any{"delete_home": true})
		e.expect(fmt.Sprintf("согласие на один дом (открыт %d)", org), w, 409)
		if !e.homeExists(a.Org) || !e.homeExists(o2.Org) || !e.userExists(a.UserID) {
			t.Fatalf("по одному согласию (открыт дом %d) удалилось лишнее", org)
		}
	}
	// Передать дом — тоже только открытый: преемник, который админ в обоих, второй дом не получает.
	e.joinAs(a, o2, "admin")
	e.expect("преемник из открытого дома", e.deleteMe(a, a.Org, map[string]any{"successor_id": o2.UserID}), 409)
	if e.roleIn(a.Org, a.UserID) != models.RoleOwner || e.roleIn(o2.Org, a.UserID) != models.RoleOwner {
		t.Error("отказ должен ничего не менять")
	}

	// Открыт дом, где человек уже один, а согласие дано на него; другой дом с людьми оно не удаляет.
	b := e.owner("old3")
	o4, _ := e.secondHome(b, "old4")
	e.expect("согласие на дом, который и так удалится", e.deleteMe(b, b.Org, map[string]any{"delete_home": true}), 409)
	if !e.homeExists(o4.Org) || !e.homeExists(b.Org) {
		t.Error("удалён дом, про который не спрашивали")
	}
	// Один дом — старое приложение работает как раньше.
	c := e.owner("old5")
	e.member(c, "helper", "old5")
	e.expect("один дом", e.deleteMe(c, c.Org, map[string]any{"delete_home": true}), 204)
	if e.homeExists(c.Org) {
		t.Error("дом остался")
	}
}

// DEL-10: решение — про каждый дом отдельно: один передать, другой удалить; дома помощника и дом без людей — сами собой.
func TestDeleteAccountPerHome(t *testing.T) {
	e := newEnv(t, 1000)
	a := e.owner("per1")
	h1 := e.member(a, "helper", "per1")
	o2, h2 := e.secondHome(a, "per2")
	o3 := e.owner("per3") // здесь a помощник
	e.joinAs(o3, a, "helper")
	solo := e.owner("per4") // передан a и опустел
	e.joinAs(solo, a, "admin")
	e.expect("передать пустеющий", e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/transfer-ownership", solo.Org), token: solo.Token, org: solo.Org,
		body: map[string]any{"user_id": a.UserID, "password": solo.Password}}), 204)
	e.expect("прежний ушёл", e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/leave", solo.Org), token: solo.Token, org: solo.Org}), 204)

	// Список: все свои дома, с людьми и преемниками; чужих нет.
	w := e.do(req{method: "GET", path: "/auth/me/homes", token: a.Token, org: o3.Org})
	e.expect("мои дома", w, 200)
	got := map[uint]map[string]any{}
	for _, x := range e.json(w)["homes"].([]any) {
		m := x.(map[string]any)
		got[uint(m["org_id"].(float64))] = m
	}
	if len(got) != 3 || got[o3.Org] != nil || got[solo.Org]["members"].(float64) != 0 || got[a.Org]["members"].(float64) != 1 ||
		len(got[a.Org]["admins"].([]any)) != 0 || len(got[o2.Org]["admins"].([]any)) != 1 || len(got[o2.Org]["people"].([]any)) != 2 {
		t.Fatalf("мои дома: %v", got)
	}

	intact := func(name string) {
		t.Helper()
		if !e.homeExists(a.Org) || !e.homeExists(o2.Org) || !e.homeExists(o3.Org) || !e.homeExists(solo.Org) || !e.userExists(a.UserID) ||
			e.roleIn(o2.Org, a.UserID) != models.RoleOwner || e.roleIn(a.Org, a.UserID) != models.RoleOwner {
			t.Fatalf("%s: что-то изменилось", name)
		}
	}
	del := func(org uint) map[string]any { return map[string]any{"org_id": org, "delete": true} }
	give := func(org, to uint) map[string]any { return map[string]any{"org_id": org, "successor_id": to} }
	homes := func(list ...map[string]any) map[string]any { return map[string]any{"homes": list} }

	for name, body := range map[string]map[string]any{
		"решения нет ни про один":               homes(),
		"решён один из двух":                    homes(del(a.Org)),
		"передан один из двух":                  homes(give(o2.Org, o2.UserID)),
		"преемник не админ":                     homes(del(a.Org), give(o2.Org, h2.UserID)),
		"преемник из другого дома":              homes(give(a.Org, o2.UserID), del(o2.Org)),
		"преемник — сам":                        homes(del(a.Org), give(o2.Org, a.UserID)),
		"преемника в пустом доме нет":           homes(del(a.Org), del(o2.Org), give(solo.Org, o2.UserID)),
		"чужой дом вместо своего":               homes(del(a.Org), del(o3.Org)),
		"старое поле новый список не дополняет": {"homes": []any{del(a.Org)}, "delete_home": true},
	} {
		w := e.deleteMe(a, a.Org, body)
		e.expect(name, w, 409)
		if e.json(w)["code"] != "home_decision_required" || len(e.json(w)["homes"].([]any)) == 0 {
			t.Errorf("%s: %v", name, e.json(w))
		}
		intact(name)
	}
	for name, body := range map[string]map[string]any{
		"два решения на один дом": homes(del(a.Org), give(a.Org, h1.UserID), del(o2.Org)),
		"и передать, и удалить":   homes(del(a.Org), map[string]any{"org_id": o2.Org, "delete": true, "successor_id": o2.UserID}),
		"ни то ни другое":         homes(del(a.Org), map[string]any{"org_id": o2.Org}),
		"без номера дома":         homes(del(a.Org), map[string]any{"delete": true}),
	} {
		e.expect(name, e.deleteMe(a, a.Org, body), 400)
		intact(name)
	}

	e.expect("решено про каждый", e.deleteMe(a, o3.Org, homes(del(a.Org), give(o2.Org, o2.UserID))), 204)
	if e.homeExists(a.Org) || e.homeExists(solo.Org) || !e.homeExists(o2.Org) || !e.homeExists(o3.Org) || e.userExists(a.UserID) {
		t.Errorf("дома: свой %v, пустой %v, переданный %v, чужой %v", e.homeExists(a.Org), e.homeExists(solo.Org), e.homeExists(o2.Org), e.homeExists(o3.Org))
	}
	if e.roleIn(o2.Org, o2.UserID) != models.RoleOwner || e.roleIn(o2.Org, h2.UserID) != models.RoleHelper || !e.userExists(h1.UserID) {
		t.Error("переданный дом или аккаунты людей пострадали")
	}
}

// DEL-11: дом, который передают человеку в ту же секунду, когда он удаляет аккаунт, без решения не удаляется.
func TestDeleteAccountVersusTransfer(t *testing.T) {
	e := newEnv(t, 1000)
	for i := range 16 {
		a := e.owner(fmt.Sprintf("race%d", i))
		o := e.owner(fmt.Sprintf("racer%d", i))
		e.member(o, "helper", "race")
		if i%2 == 0 {
			e.joinAs(o, a, "admin")
		} else {
			// Того, кто передаёт, позвал удаляющийся: удаление правит и его членство — здесь и была встречная блокировка.
			a2 := e.owner("racea")
			e.member(a2, "helper", "race")
			e.joinAs(a2, o, "admin")
			e.expect("передать", e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/transfer-ownership", a2.Org), token: a2.Token, org: a2.Org,
				body: map[string]any{"user_id": o.UserID, "password": a2.Password}}), 204)
			a, o.Org = a2, a2.Org
		}
		var wg sync.WaitGroup
		var del, give *httptest.ResponseRecorder
		wg.Add(2)
		go func() { defer wg.Done(); del = e.deleteMe(a, a.Org, map[string]any{"homes": []any{}}) }()
		go func() {
			defer wg.Done()
			give = e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/transfer-ownership", o.Org), token: o.Token, org: o.Org,
				body: map[string]any{"user_id": a.UserID, "password": o.Password}})
		}()
		wg.Wait()
		if del.Code == 500 || give.Code == 500 {
			t.Errorf("встречная блокировка: удаление %d, передача %d", del.Code, give.Code)
		}
		if !e.homeExists(o.Org) {
			t.Fatalf("дом удалён без решения: удаление %d, передача %d", del.Code, give.Code)
		}
		if del.Code == 204 && e.roleIn(o.Org, o.UserID) != models.RoleOwner {
			t.Errorf("дом остался без основного админа: удаление %d, передача %d", del.Code, give.Code)
		}
	}
}

// MCP-20: «Войти другим аккаунтом» на экране согласия — запрос отпускает только тот, кто его открыл; срок прежний.
func TestConsentRelease(t *testing.T) {
	e := newEnv(t, 1000)
	a, b, thief := e.owner("rel1"), e.owner("rel2"), e.owner("rel3")
	id := e.authorize(e.registerClient())
	get := func(who acct) int {
		return e.do(req{method: "GET", path: "/oauth/requests/" + id, token: who.Token}).Code
	}
	release := func(who acct) *httptest.ResponseRecorder {
		return e.do(req{method: "POST", path: "/oauth/requests/" + id + "/release", token: who.Token})
	}
	if get(a) != 200 || get(b) != 404 {
		t.Fatal("запрос привязан к открывшему")
	}
	e.expect("чужой не отпустит", release(thief), 404)
	if get(b) != 404 {
		t.Fatal("чужой отпустил запрос")
	}
	if w := e.do(req{method: "GET", path: "/oauth/requests/" + id, token: a.Token}); e.json(w)["account"] != a.Email {
		t.Errorf("чей вход: %v", e.json(w)["account"])
	}
	var before, after models.OAuthRequest
	e.db.First(&before, "id = ?", id)
	e.expect("отпустить", release(a), 204)
	e.db.First(&after, "id = ?", id)
	if !after.ExpiresAt.Equal(before.ExpiresAt) || after.UserID != nil {
		t.Errorf("срок или владелец: %v → %v, %v", before.ExpiresAt, after.ExpiresAt, after.UserID)
	}
	if get(b) != 200 || get(a) != 404 {
		t.Error("после отпускания запрос — у следующего")
	}
	e.expect("прежний больше не решает", e.do(req{method: "POST", path: "/oauth/requests/" + id + "/decision", token: a.Token,
		body: map[string]any{"approve": true, "org_id": a.Org}}), 404)
	e.db.Model(&models.OAuthRequest{}).Where("id = ?", id).Update("expires_at", time.Now().Add(-time.Second))
	e.expect("истёкший", release(b), 404)
}

// INV-30: мёртвая ссылка говорит, что с ней, — и ничего о доме и людях.
func TestDeadInviteReason(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("dead")
	newInvite := func() (string, uint) {
		w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/invites", o.Org), token: o.Token, org: o.Org, body: map[string]string{"role": "helper", "name": "Мария"}})
		m := e.json(w)
		return m["token"].(string), uint(m["id"].(float64))
	}
	stranger := e.owner("dead2")

	used, _ := newInvite()
	e.expect("принять", e.do(req{method: "POST", path: "/invites/" + used + "/join", token: e.owner("dead3").Token}), 200)
	revoked, rid := newInvite()
	e.expect("отозвать", e.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/invites/%d", o.Org, rid), token: o.Token, org: o.Org}), 204)
	expired, xid := newInvite()
	e.db.Model(&models.Invite{}).Where("id = ?", xid).Update("expires_at", time.Now().Add(-time.Hour))

	for tok, want := range map[string]string{used: "used", revoked: "revoked", expired: "expired"} {
		for name, r := range map[string]req{
			"открыть":        {method: "GET", path: "/invites/" + tok},
			"принять":        {method: "POST", path: "/invites/" + tok + "/accept", body: map[string]string{"name": "x", "password": "password-1", "email": "x-" + uniq() + "@test.local"}},
			"присоединиться": {method: "POST", path: "/invites/" + tok + "/join", token: stranger.Token},
		} {
			w := e.do(r)
			e.expect(want+": "+name, w, 410)
			m := e.json(w)
			// code прежний: по нему судят старые приложения.
			if m["reason"] != want || m["code"] != "invite_used" || len(m) != 3 {
				t.Errorf("%s: %s: %v", want, name, m)
			}
		}
	}
	w := e.do(req{method: "GET", path: "/invites/nope"})
	e.expect("нет такой ссылки", w, 404)
	if e.json(w)["code"] != "invite_not_found" {
		t.Errorf("%v", e.json(w))
	}
}
