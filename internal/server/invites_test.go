package server

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// Приглашения: присоединиться своим аккаунтом, без дублей, имена (INV-10 … INV-17).

func (e *env) invite(o acct, body map[string]string) (code int, inv map[string]any) {
	e.t.Helper()
	w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/invites", o.Org), token: o.Token, org: o.Org, body: body})
	return w.Code, e.json(w)
}

func (e *env) join(token any, a acct) (int, map[string]any) {
	e.t.Helper()
	w := e.do(req{method: "POST", path: fmt.Sprintf("/invites/%v/join", token), token: a.Token})
	return w.Code, e.json(w)
}

func (e *env) pending(o acct) []map[string]any {
	e.t.Helper()
	return e.jsonList(e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/invites", o.Org), token: o.Token, org: o.Org}))
}

func (e *env) membership(userID, org uint) models.Membership {
	var m models.Membership
	e.db.Where("user_id = ? AND organization_id = ?", userID, org).First(&m)
	return m
}

// INV-10: вошедший присоединяется одним нажатием — без пароля; старый дом остаётся, приглашение одноразовое.
func TestJoinWithCurrentAccount(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("join")
	other := e.owner("joinother") // у человека уже есть свой дом
	_, inv := e.invite(o, map[string]string{"role": "helper", "name": "Мария"})
	tok := inv["token"]

	if g := e.json(e.do(req{method: "GET", path: fmt.Sprintf("/invites/%v", tok)})); g["organization_id"] != float64(o.Org) {
		t.Errorf("GET /invites: organization_id = %v, ждали %d", g["organization_id"], o.Org)
	}
	e.expect("без входа", e.do(req{method: "POST", path: fmt.Sprintf("/invites/%v/join", tok)}), 401)
	e.expect("чужой токен", e.do(req{method: "POST", path: fmt.Sprintf("/invites/%v/join", tok), token: "not-a-token"}), 401)

	code, js := e.join(tok, other)
	if code != 200 || js["organization_id"] != float64(o.Org) || js["already_member"] != false {
		t.Fatalf("присоединиться: %d %v", code, js)
	}
	if ms, _ := js["memberships"].([]any); len(ms) != 2 {
		t.Errorf("домов у человека: %d, ждали 2", len(ms))
	}
	m := e.membership(other.UserID, o.Org)
	if m.Role != models.RoleHelper || m.Status != models.MembershipActive || m.DisplayName != "" {
		t.Errorf("членство: %s %s %q", m.Role, m.Status, m.DisplayName)
	}
	if own := e.membership(other.UserID, other.Org); own.Role != models.RoleOwner {
		t.Errorf("в своём доме роль стала %s", own.Role)
	}
	var n int64
	e.db.Model(&models.Notification{}).Where("organization_id = ? AND user_id = ? AND kind = 'member_joined'", o.Org, o.UserID).Count(&n)
	if n != 1 {
		t.Errorf("уведомлений основному админу: %d", n)
	}
	third := e.owner("jointhird")
	if code, _ := e.join(tok, third); code != 410 {
		t.Errorf("второй по той же ссылке: %d, ждали 410", code)
	}
	if code, _ := e.join("no-such-token", third); code != 404 {
		t.Errorf("нет такой ссылки: %d, ждали 404", code)
	}

	// Истёкшее и отозванное.
	_, inv = e.invite(o, map[string]string{"role": "helper", "name": "Поздно"})
	e.db.Model(&models.Invite{}).Where("id = ?", inv["id"]).Update("expires_at", time.Now().Add(-time.Minute))
	if code, _ := e.join(inv["token"], third); code != 410 {
		t.Errorf("истёкшее: %d, ждали 410", code)
	}
}

// INV-11: приглашение на почту — только аккаунту с этой почтой (без учёта регистра); чужому — понятный код.
func TestJoinBoundEmail(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("bound")
	mine, stranger := e.owner("boundmine"), e.owner("boundstranger")
	_, inv := e.invite(o, map[string]string{"role": "admin", "email": strings.ToUpper(mine.Email)})
	code, js := e.join(inv["token"], stranger)
	if code != 403 || js["code"] != "invite_other_email" {
		t.Fatalf("чужая почта: %d %v", code, js)
	}
	if m := e.membership(stranger.UserID, o.Org); m.ID != 0 {
		t.Error("чужой оказался в доме")
	}
	if code, _ := e.join(inv["token"], mine); code != 200 {
		t.Errorf("своя почта: %d, ждали 200", code)
	}
}

// INV-12: кто уже в доме, приглашение не тратит и роль не меняет (основной админ открыл ссылку «помощник»).
func TestJoinAlreadyMemberKeepsInvite(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("already")
	_, inv := e.invite(o, map[string]string{"role": "helper", "name": "Мария"})
	code, js := e.join(inv["token"], o)
	if code != 200 || js["already_member"] != true {
		t.Fatalf("уже в доме: %d %v", code, js)
	}
	if m := e.membership(o.UserID, o.Org); m.Role != models.RoleOwner || m.DisplayName != "" {
		t.Errorf("основной админ: %s %q", m.Role, m.DisplayName)
	}
	if code, _ := e.join(inv["token"], e.owner("alreadynew")); code != 200 {
		t.Errorf("ссылка сгорела: %d", code)
	}
	// Убранного возвращает только новая ссылка.
	h := e.member(o, "helper", "already")
	_, old := e.invite(o, map[string]string{"role": "admin"})
	e.expect("убрать", e.do(req{method: "DELETE", path: memberPath(o, h.UserID), token: o.Token, org: o.Org}), 204)
	if code, _ := e.join(old["token"], h); code != 410 {
		t.Errorf("старая ссылка вернула убранного: %d", code)
	}
	var st models.Invite
	e.db.First(&st, old["id"])
	if st.Status != models.InvitePending {
		t.Errorf("неудачная попытка потратила ссылку: %s", st.Status)
	}
}

// INV-13: одновременное принятие разными способами — один человек.
func TestJoinParallel(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("jrace")
	_, inv := e.invite(o, map[string]string{"role": "helper", "name": "Гонка"})
	var people []acct
	for i := 0; i < 4; i++ {
		people = append(people, e.owner(fmt.Sprintf("jrace%d", i)))
	}
	codes := make(chan int, 8)
	var wg sync.WaitGroup
	for _, p := range people {
		wg.Add(2)
		go func() {
			defer wg.Done()
			codes <- e.do(req{method: "POST", path: fmt.Sprintf("/invites/%v/join", inv["token"]), token: p.Token}).Code
		}()
		go func() {
			defer wg.Done()
			codes <- e.do(req{method: "POST", path: fmt.Sprintf("/invites/%v/accept", inv["token"]),
				body: map[string]string{"name": "x", "password": "pass-" + uniq(), "email": "jr-" + uniq() + "@test.local"}}).Code
		}()
	}
	wg.Wait()
	close(codes)
	ok := 0
	for c := range codes {
		if c == 200 {
			ok++
		} else if c != 410 {
			t.Errorf("код %d", c)
		}
	}
	var members int64
	e.db.Model(&models.Membership{}).Where("organization_id = ? AND role = 'helper'", o.Org).Count(&members)
	if ok != 1 || members != 1 {
		t.Fatalf("приняли %d раз, помощников %d", ok, members)
	}
}

// INV-03: старый способ (сборка 2): почта и пароль существующего аккаунта; неверный пароль — 409 и ссылка цела.
func TestAcceptWithExistingPassword(t *testing.T) {
	e := newEnv(t, 1000)
	o, p := e.owner("accex"), e.owner("accexp")
	_, inv := e.invite(o, map[string]string{"role": "helper", "name": "Мария"})
	path := fmt.Sprintf("/invites/%v/accept", inv["token"])
	w := e.do(req{method: "POST", path: path, body: map[string]string{"name": "x", "email": p.Email, "password": "wrong-pass-1"}})
	if w.Code != 409 || e.json(w)["code"] != "account_exists" {
		t.Fatalf("неверный пароль: %d %s", w.Code, w.Body.String())
	}
	w = e.do(req{method: "POST", path: path, body: map[string]string{"name": "x", "email": strings.ToUpper(p.Email), "password": p.Password}})
	if w.Code != 200 || e.json(w)["organization_id"] != float64(o.Org) || e.json(w)["access"] == nil {
		t.Fatalf("верный пароль: %d %s", w.Code, w.Body.String())
	}
	var u models.User
	e.db.First(&u, p.UserID)
	if u.Name == "x" {
		t.Error("имя аккаунта перезаписано")
	}
}

// INV-14: повторное приглашение того же человека — та же ссылка с продлённым сроком; двойное нажатие — одна ссылка.
func TestRepeatInviteReturnsSameLink(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("dup")
	code, first := e.invite(o, map[string]string{"role": "helper", "name": "Мария"})
	if code != 201 || first["existing"] != false {
		t.Fatalf("первое: %d %v", code, first)
	}
	e.db.Model(&models.Invite{}).Where("id = ?", first["id"]).Update("expires_at", time.Now().Add(time.Hour))
	code, again := e.invite(o, map[string]string{"role": "helper", "name": " мария "})
	if code != 200 || again["token"] != first["token"] || again["existing"] != true {
		t.Fatalf("повторное: %d %v", code, again)
	}
	exp, _ := time.Parse(time.RFC3339, again["expires_at"].(string))
	if time.Until(exp) < 6*24*time.Hour {
		t.Errorf("срок не продлён: %v", exp)
	}
	// Другая роль, другое имя, безымянные — отдельные ссылки.
	for _, b := range []map[string]string{{"role": "manager", "name": "Мария"}, {"role": "helper", "name": "Лан"}, {"role": "helper"}, {"role": "helper"}} {
		if code, _ := e.invite(o, b); code != 201 {
			t.Errorf("%v: %d, ждали 201", b, code)
		}
	}
	// Чужое приглашение не переиспользуем: оно отзовётся вместе с уходом автора.
	a := e.member(o, "admin", "dup")
	if code, _ := e.invite(a, map[string]string{"role": "helper", "name": "Мария"}); code != 201 {
		t.Errorf("приглашение другого админа: %d, ждали 201", code)
	}
	// После отзыва — новая ссылка.
	e.expect("отзыв", e.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/invites/%v", o.Org, first["id"]), token: o.Token, org: o.Org}), 204)
	if _, n := e.invite(o, map[string]string{"role": "helper", "name": "Мария"}); n["token"] == first["token"] {
		t.Error("вернулась отозванная ссылка")
	}

	// Двойное нажатие.
	tokens := make(chan any, 6)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, js := e.invite(o, map[string]string{"role": "helper", "name": "Двойное"})
			tokens <- js["token"]
		}()
	}
	wg.Wait()
	close(tokens)
	set := map[any]bool{}
	for x := range tokens {
		set[x] = true
	}
	if len(set) != 1 || set[nil] {
		t.Errorf("ссылок от одновременных нажатий: %d", len(set))
	}

	// Человека убрали после создания ссылки — она его не вернёт: выдаём новую, старую гасим.
	h := e.member(o, "helper", "dupgone")
	_, stale := e.invite(o, map[string]string{"role": "helper", "name": "Вернись"})
	e.expect("убрать", e.do(req{method: "DELETE", path: memberPath(o, h.UserID), token: o.Token, org: o.Org}), 204)
	code, fresh := e.invite(o, map[string]string{"role": "helper", "name": "Вернись"})
	if code != 201 || fresh["token"] == stale["token"] {
		t.Fatalf("после удаления человека: %d", code)
	}
	if code, _ := e.join(fresh["token"], h); code != 200 {
		t.Errorf("новая ссылка не вернула: %d", code)
	}
}

// INV-15: человек пришёл — остальные ожидающие приглашения с тем же именем и ролью отозваны; чужие целы.
func TestJoinRevokesDuplicates(t *testing.T) {
	e := newEnv(t, 1000)
	o, p := e.owner("revdup"), e.owner("revdupp")
	mk := func(name, email string, role models.Role) models.Invite {
		inv := models.Invite{OrganizationID: o.Org, Name: name, Email: email, Role: role, Token: "t" + uniq(), Status: models.InvitePending,
			ExpiresAt: time.Now().Add(time.Hour), InvitedBy: o.UserID}
		e.db.Create(&inv)
		return inv
	}
	// Дубли, как на проде до исправления.
	a, b := mk("Мария", "", models.RoleHelper), mk("мария", "", models.RoleHelper)
	onMail := mk("", p.Email, models.RoleHelper)
	otherRole, otherName, otherMail := mk("Мария", "", models.RoleAdmin), mk("Лан", "", models.RoleHelper), mk("Мария", "lan@test.local", models.RoleHelper)
	if code, _ := e.join(a.Token, p); code != 200 {
		t.Fatalf("принять: %d", code)
	}
	want := map[uint]models.InviteStatus{a.ID: models.InviteAccepted, b.ID: models.InviteRevoked, onMail.ID: models.InviteRevoked,
		otherRole.ID: models.InvitePending, otherName.ID: models.InvitePending, otherMail.ID: models.InvitePending}
	for id, st := range want {
		var inv models.Invite
		e.db.First(&inv, id)
		if inv.Status != st {
			t.Errorf("приглашение %q/%q/%s: %s, ждали %s", inv.Name, inv.Email, inv.Role, inv.Status, st)
		}
	}
	if l := e.pending(o); len(l) != 3 {
		t.Errorf("ждут ответа: %d, ждали 3", len(l))
	}
	// DEL-09: человек в доме — его имени и почты в приглашении больше нет.
	var used models.Invite
	e.db.First(&used, a.ID)
	if used.Name != "" || used.Email != "" {
		t.Errorf("в принятом приглашении остались данные: %q %q", used.Name, used.Email)
	}
}

// INV-16: имя и роль в ожидающем приглашении можно поправить — ссылка та же; принявший получает новую роль.
func TestUpdateInvite(t *testing.T) {
	e := newEnv(t, 1000)
	o, foreign := e.owner("upinv"), e.owner("upinvf")
	_, inv := e.invite(o, map[string]string{"role": "helper", "name": "Мария"})
	path := fmt.Sprintf("/orgs/%d/invites/%v", o.Org, inv["id"])
	w := e.do(req{method: "PATCH", path: path, token: o.Token, org: o.Org, body: map[string]string{"name": "Бабушка", "role": "manager"}})
	if w.Code != 200 || e.json(w)["invite_url"] != inv["invite_url"] {
		t.Fatalf("правка: %d %s", w.Code, w.Body.String())
	}
	for _, body := range []map[string]string{{"role": "owner"}, {"role": "boss"}, {}, {"name": strings.Repeat("я", 81)}} {
		e.expect(fmt.Sprint(body), e.do(req{method: "PATCH", path: path, token: o.Token, org: o.Org, body: body}), 400)
	}
	e.expect("чужой дом", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/invites/%v", foreign.Org, inv["id"]),
		token: foreign.Token, org: foreign.Org, body: map[string]string{"role": "admin"}}), 404)
	e.expect("помощник не правит", e.do(req{method: "PATCH", path: path, token: e.member(o, "helper", "upinv").Token, org: o.Org,
		body: map[string]string{"role": "admin"}}), 403)
	p := e.owner("upinvp")
	if code, _ := e.join(inv["token"], p); code != 200 {
		t.Fatalf("принять: %d", code)
	}
	if m := e.membership(p.UserID, o.Org); m.Role != models.RoleManager {
		t.Errorf("членство: %s %q", m.Role, m.DisplayName)
	}
	e.expect("принятое не правится", e.do(req{method: "PATCH", path: path, token: o.Token, org: o.Org, body: map[string]string{"role": "admin"}}), 404)
}

// INV-17, INV-31: чьё имя главнее. Команда видит имя, которое человек указал сам (и его смену); имя из приглашения —
// только подсказка; админ чужое имя не меняет, может лишь вернуть собственное тому, кого назвали иначе раньше. Пуш «присоединился» и /auth/me говорят то же.
func TestTeamNameRules(t *testing.T) {
	e := newEnv(t, 1000)
	o, p := e.owner("names"), e.owner("namesp")
	me := func(a acct, name string) {
		e.t.Helper()
		e.expect("имя", e.do(req{method: "PATCH", path: "/auth/me", token: a.Token, body: map[string]string{"name": name}}), 200)
	}
	teamName := func(uid uint) any {
		for _, m := range e.jsonList(e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/members", o.Org), token: o.Token, org: o.Org})) {
			if m["user_id"] == float64(uid) {
				return m["name"]
			}
		}
		return nil
	}
	me(p, "Maria Santos")
	_, inv := e.invite(o, map[string]string{"role": "helper", "name": "Мария"})
	e.join(inv["token"], p)
	var n models.Notification
	e.db.Where("organization_id = ? AND kind = 'member_joined'", o.Org).First(&n)
	if !strings.Contains(n.Params, "Maria Santos") {
		t.Errorf("пуш назвал иначе: %s", n.Params)
	}
	me(p, "Maria S.")
	if got := teamName(p.UserID); got != "Maria S." {
		t.Errorf("своё новое имя не дошло до команды: %v", got)
	}
	// Как у владелицы 29.11: новый аккаунт принял приглашение с именем-подсказкой и сразу его сменил.
	_, inv2 := e.invite(o, map[string]string{"role": "helper", "name": "Anna"})
	w := e.do(req{method: "POST", path: fmt.Sprintf("/invites/%v/accept", inv2["token"]), body: map[string]string{
		"name": "Anna", "password": "member-pass-1", "email": "anna-" + uniq() + "@test.local"}})
	e.expect("принять", w, 200)
	anna := authAcct(e, e.json(w), "", "")
	me(anna, "Аня")
	if got := teamName(anna.UserID); got != "Аня" {
		t.Errorf("админ видит старое имя: %v", got)
	}
	// Нет своего имени — имя из приглашения.
	q := e.owner("namesq")
	e.db.Model(&models.User{}).Where("id = ?", q.UserID).Update("name", "")
	_, inv3 := e.invite(o, map[string]string{"role": "helper", "name": "Лан"})
	e.join(inv3["token"], q)
	if got := teamName(q.UserID); got != "Лан" {
		t.Errorf("без своего имени: %v", got)
	}
	// Имя, которое админ дал раньше (до запрета, прямо в базе): видно команде; вернуть собственное можно, дать другое — нет.
	named := func(uid uint, name string) {
		e.t.Helper()
		e.db.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ?", uid, o.Org).Update("display_name", name)
	}
	rename := func(uid uint, name string, want int) {
		e.t.Helper()
		e.expect("имя "+name, e.do(req{method: "PATCH", path: memberPath(o, uid), token: o.Token, org: o.Org, body: map[string]string{"name": name}}), want)
	}
	named(p.UserID, "Мари")
	rename(p.UserID, "Бабушка", 403)
	rename(p.UserID, "Мари", 200)
	if got := teamName(p.UserID); got != "Мари" {
		t.Errorf("прежнее имя: %v", got)
	}
	rename(p.UserID, "", 200)
	if got := teamName(p.UserID); got != "Maria S." {
		t.Errorf("собственное имя не вернулось: %v", got)
	}
	// Переименованного раньше своё новое имя не перебивает; в /auth/me видно, как зовут в доме.
	named(p.UserID, "Мари")
	me(p, "Maria Q.")
	if got := teamName(p.UserID); got != "Мари" {
		t.Errorf("имя от админа потерялось: %v", got)
	}
	if w := e.do(req{method: "GET", path: "/auth/me", token: p.Token}); !strings.Contains(w.Body.String(), `"display_name":"Мари"`) {
		t.Errorf("/auth/me: %s", w.Body.String())
	}
	me(p, "Maria S.")
	// Прислали собственное имя — то же, что вернуть его: своё новое имя видно команде.
	rename(p.UserID, "Maria S.", 200)
	me(p, "Mariya")
	if got := teamName(p.UserID); got != "Mariya" {
		t.Errorf("новое имя не дошло до команды: %v", got)
	}
	// Админ сам себе хозяин своего имени.
	a := e.member(o, "admin", "names")
	named(a.UserID, "Петя")
	me(a, "Пётр")
	if got := teamName(a.UserID); got != "Пётр" {
		t.Errorf("имя админа: %v", got)
	}
}

// SEC-20: убранный из команды админ не оставляет после себя работающих ссылок — ни своих, ни чужих, в которых
// он поменял роль; уже убранный (запрос был в пути) ничего не создаёт и не правит.
func TestRemovedAdminLeavesNoInvites(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("leftadm")
	a := e.member(o, "admin", "leftadm")
	_, inv := e.invite(o, map[string]string{"role": "helper", "name": "Мария"})
	path := fmt.Sprintf("/orgs/%d/invites/%v", o.Org, inv["id"])
	e.expect("админ поднял роль в чужом приглашении", e.do(req{method: "PATCH", path: path, token: a.Token, org: o.Org, body: map[string]string{"role": "admin"}}), 200)
	e.expect("убрали", e.do(req{method: "DELETE", path: memberPath(o, a.UserID), token: o.Token, org: o.Org}), 204)
	if code, _ := e.join(inv["token"], e.owner("leftfriend")); code != 410 {
		t.Errorf("ссылка с поднятой ролью работает: %d", code)
	}

	// Роль в ссылке админа понизил владелец — автор всё равно за неё отвечает.
	c := e.member(o, "admin", "leftadm3")
	_, own := e.invite(c, map[string]string{"role": "admin", "name": "Дверь"})
	e.expect("владелец понизил роль", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/invites/%v", o.Org, own["id"]), token: o.Token, org: o.Org,
		body: map[string]string{"role": "helper"}}), 200)
	e.expect("убрали автора", e.do(req{method: "DELETE", path: memberPath(o, c.UserID), token: o.Token, org: o.Org}), 204)
	if code, _ := e.join(own["token"], e.owner("leftfriend2")); code != 410 {
		t.Errorf("ссылка убранного автора работает: %d", code)
	}

	// Право проверяется ещё раз в транзакции: членство из начала запроса уже не действует.
	for _, change := range []map[string]any{{"status": models.MembershipDisabled}, {"role": models.RoleManager}} {
		b := e.member(o, "admin", "leftadm2")
		_, inv := e.invite(o, map[string]string{"role": "helper", "name": "Лан " + uniq()})
		tx := e.db.Begin()
		tx.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ?", b.UserID, o.Org).Updates(change)
		codes := make(chan int, 2)
		go func() {
			c, _ := e.invite(b, map[string]string{"role": "admin", "name": "Дверь " + uniq()})
			codes <- c
		}()
		go func() {
			codes <- e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/invites/%v", o.Org, inv["id"]), token: b.Token, org: o.Org,
				body: map[string]string{"role": "admin"}}).Code
		}()
		time.Sleep(400 * time.Millisecond) // оба запроса прошли проверку членства и ждут его строку
		tx.Commit()
		for i := 0; i < 2; i++ {
			if c := <-codes; c != 403 {
				t.Errorf("%v: запрос в пути — %d, ждали 403", change, c)
			}
		}
	}
}

// SEC-21: помощник не обходит имя, данное админом раньше (до INV-31), подгонкой своего имени под него.
func TestTeamNameCannotBeBypassed(t *testing.T) {
	e := newEnv(t, 1000)
	o, p := e.owner("bypass"), e.owner("bypassp")
	_, inv := e.invite(o, map[string]string{"role": "helper", "name": "Бабушка"})
	e.join(inv["token"], p)
	e.db.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ?", p.UserID, o.Org).Update("display_name", "Бабушка")
	for _, n := range []string{"Бабушка", "Анна"} {
		e.expect("имя", e.do(req{method: "PATCH", path: "/auth/me", token: p.Token, body: map[string]string{"name": n}}), 200)
	}
	if m := e.membership(p.UserID, o.Org); m.DisplayName != "Бабушка" {
		t.Errorf("имя в команде: %q", m.DisplayName)
	}
}

// SEC-22: две ссылки сразу — вернувшегося и ставшего основным админом вторая не понижает, дублей нет.
func TestRejoinTwoLinks(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("rejoin")
	h := e.member(o, "helper", "rejoin")
	e.expect("убрать", e.do(req{method: "DELETE", path: memberPath(o, h.UserID), token: o.Token, org: o.Org}), 204)
	_, adm := e.invite(o, map[string]string{"role": "admin", "name": "А"})
	_, hlp := e.invite(o, map[string]string{"role": "helper", "name": "Б"})
	var wg sync.WaitGroup
	for _, tok := range []any{adm["token"], hlp["token"]} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := e.do(req{method: "POST", path: fmt.Sprintf("/invites/%v/join", tok), token: h.Token})
			if w.Code != 200 {
				t.Errorf("код %d", w.Code)
			}
		}()
	}
	wg.Wait()
	m := e.membership(h.UserID, o.Org)
	if m.Status != models.MembershipActive || (m.Role != models.RoleAdmin && m.Role != models.RoleHelper) {
		t.Errorf("после двух ссылок: %s %s %q", m.Status, m.Role, m.DisplayName)
	}

	// Два человека по двум одноимённым ссылкам одновременно — без ошибок сервера.
	x, y := models.Invite{Name: "Пара", Token: "t" + uniq()}, models.Invite{Name: "Пара", Token: "t" + uniq()}
	for _, inv := range []*models.Invite{&x, &y} {
		inv.OrganizationID, inv.Role, inv.Status, inv.InvitedBy, inv.ExpiresAt = o.Org, models.RoleHelper, models.InvitePending, o.UserID, time.Now().Add(time.Hour)
		e.db.Create(inv)
	}
	p, q := e.owner("pair1"), e.owner("pair2")
	codes := make(chan int, 2)
	go func() {
		c := e.do(req{method: "POST", path: "/invites/" + x.Token + "/join", token: p.Token}).Code
		codes <- c
	}()
	go func() {
		c := e.do(req{method: "POST", path: "/invites/" + y.Token + "/join", token: q.Token}).Code
		codes <- c
	}()
	for i := 0; i < 2; i++ {
		if c := <-codes; c != 200 && c != 410 {
			t.Errorf("одновременные дубли: %d", c)
		}
	}
}
