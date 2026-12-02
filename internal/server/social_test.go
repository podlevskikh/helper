package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/scheduler"
	"podlevskikh/awesomeProject/internal/social"
	"podlevskikh/awesomeProject/internal/social/socialtest"
)

// socialEnv — роутер с поддельными Apple и Google, включёнными кодами и перехватом писем.
type socialEnv struct {
	*env
	f     *socialtest.Fake
	svc   *social.Service
	mu    sync.Mutex
	mails []mail.Message
}

func newSocialEnv(t *testing.T, scale int) *socialEnv {
	e := newEnv(t, scale)
	t.Setenv("AUTH_EMAIL_CODE", "1")
	t.Setenv("MAIL_DEV_LOG", "1")
	f := socialtest.New(t)
	s := &socialEnv{env: e, f: f, svc: f.Service()}
	e.r = NewRouter(Deps{DB: e.db, Sched: scheduler.NewScheduler(e.db), Social: s.svc})
	mail.TestHook = func(m mail.Message) { s.mu.Lock(); s.mails = append(s.mails, m); s.mu.Unlock() }
	t.Cleanup(func() { mail.TestHook = nil })
	return s
}

func (s *socialEnv) mailsTo(to string) []mail.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []mail.Message
	for _, m := range s.mails {
		if m.To == to {
			out = append(out, m)
		}
	}
	return out
}

func (s *socialEnv) nonce() string {
	s.t.Helper()
	w := s.do(req{method: "POST", path: "/auth/nonce"})
	s.expect("nonce", w, 200)
	n, _ := s.json(w)["nonce"].(string)
	return n
}

type M = map[string]any

// token — тело запроса с новым ID-токеном.
func (s *socialEnv) token(provider, sub, email string, over M, extra M) M {
	n := s.nonce()
	b := M{"id_token": s.f.Sign(socialtest.Claims(provider, sub, email, n, over)), "nonce": n, "locale": "ru"}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

func (s *socialEnv) post(path string, body any, token string) *httptest.ResponseRecorder {
	return s.do(req{method: "POST", path: path, body: body, token: token})
}

// social — вход; возвращает ответ и его поле status.
func (s *socialEnv) social(provider, sub, email string, over, extra M) (M, string) {
	s.t.Helper()
	w := s.post("/auth/social/"+provider, s.token(provider, sub, email, over, extra), "")
	s.expect("вход "+provider, w, 200)
	m := s.json(w)
	st, _ := m["status"].(string)
	return m, st
}

var digits = regexp.MustCompile(`(?m)^\d{6}$`)

// code — запросить код и взять его из письма.
func (s *socialEnv) code(email string) (requestID, code string) {
	s.t.Helper()
	w := s.post("/auth/code", M{"email": email, "locale": "ru"}, "")
	s.expect("код", w, 200)
	requestID, _ = s.json(w)["request_id"].(string)
	ms := s.mailsTo(email)
	return requestID, digits.FindString(ms[len(ms)-1].Text)
}

func (s *socialEnv) user(email string) models.User {
	var u models.User
	s.db.Where("email = ?", email).First(&u)
	return u
}

func (s *socialEnv) verified(email string) {
	s.db.Model(&models.User{}).Where("email = ?", email).Update("email_verified_at", time.Now())
}

func (s *socialEnv) providersOf(userID uint) string {
	var p []string
	s.db.Model(&models.UserIdentity{}).Where("user_id = ?", userID).Order("provider").Pluck("provider", &p)
	return strings.Join(p, ",")
}

func (s *socialEnv) reauthCode(a acct) string {
	s.t.Helper()
	w := s.post("/auth/reauth/code", nil, a.Token)
	s.expect("код подтверждения", w, 200)
	ms := s.mailsTo(a.Email)
	w2 := s.post("/auth/reauth/code/verify", M{"request_id": s.json(w)["request_id"], "code": digits.FindString(ms[len(ms)-1].Text)}, a.Token)
	s.expect("подтверждение", w2, 200)
	r, _ := s.json(w2)["reauth"].(string)
	return r
}

func gmail(tag string) string { return tag + "-" + uniq() + "@gmail.com" }

// newSocialOwner — наниматель, который пришёл через провайдера.
func (s *socialEnv) newSocialOwner(provider string) (acct, string) {
	s.t.Helper()
	email, sub := gmail("own"), "sub-"+uniq()
	m, st := s.social(provider, sub, email, nil, nil)
	if st != "signup" {
		s.t.Fatalf("ждали signup: %v", m)
	}
	w := s.post("/auth/ticket/signup", M{"ticket": m["ticket"], "name": "Анна", "org_name": "Дом", "locale": "ru", "timezone": "Asia/Dubai"}, "")
	s.expect("регистрация", w, 200)
	return authAcct(s.env, s.json(w), email, ""), sub
}

// SOC-04: без настроек кнопок нет, а точки отвечают чисто.
func TestSocialDisabled(t *testing.T) {
	e := newEnv(t, 1000)
	t.Setenv("AUTH_EMAIL_CODE", "")
	e.r = NewRouter(Deps{DB: e.db, Sched: scheduler.NewScheduler(e.db), Social: social.New(social.Options{})})
	w := e.do(req{method: "GET", path: "/auth/providers"})
	e.expect("providers", w, 200)
	if m := e.json(w); m["google"] != nil || m["apple"] != nil || m["email_code"] != false {
		t.Errorf("включено без настроек: %v", m)
	}
	for _, p := range []string{"/auth/apple/callback", "/auth/nonce", "/auth/social/google", "/auth/social/apple", "/auth/social/facebook", "/auth/code", "/auth/code/verify"} {
		w := e.do(req{method: "POST", path: p, body: M{"email": "a@b.co", "id_token": "x", "nonce": "x", "request_id": "x", "code": "1"}})
		if w.Code != 404 || e.json(w)["code"] != "method_disabled" {
			t.Errorf("%s: %d %s", p, w.Code, w.Body.String())
		}
	}
}

// SOC-06: новый человек — шаг «дом и имя», потом вход тем же способом; пароля нет, почта доказана.
func TestSocialSignup(t *testing.T) {
	s := newSocialEnv(t, 1000)
	for _, p := range []string{social.Google, social.Apple} {
		a, sub := s.newSocialOwner(p)
		u := s.user(a.Email)
		if a.Org == 0 || u.PasswordHash != "" || u.EmailVerifiedAt == nil || u.Name != "Анна" || s.providersOf(u.ID) != p {
			t.Errorf("%s: %+v дом %d способы %s", p, u, a.Org, s.providersOf(u.ID))
		}
		var tz string
		s.db.Raw("SELECT timezone FROM organizations WHERE id = ?", a.Org).Scan(&tz)
		if tz != "Asia/Dubai" {
			t.Errorf("часовой пояс дома %q", tz)
		}
		// Почта у провайдера сменилась — человека узнаём по subject.
		m, st := s.social(p, sub, gmail("changed"), nil, nil)
		if st != "ok" || authAcct(s.env, m, "", "").UserID != a.UserID {
			t.Errorf("%s: повторный вход: %v", p, m)
		}
		// Паролем не войти — никаким, в том числе пустым.
		for _, pw := range []string{"", "x", "password"} {
			if w := s.post("/auth/login", M{"email": a.Email, "password": pw}, ""); w.Code == 200 {
				t.Errorf("вошёл паролем %q", pw)
			}
		}
	}
	// Билет одноразовый и не подходит для другого шага.
	m, _ := s.social(social.Google, "s-"+uniq(), gmail("t"), nil, nil)
	s.expect("чужой шаг", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "new_password": "long-enough-pw"}, ""), 410)
	// Название дома, которое не название, — отказ; билет не потрачен.
	s.expect("плохое название", s.post("/auth/ticket/signup", M{"ticket": m["ticket"], "name": "А", "org_name": "\u200b"}, ""), 400)
	s.expect("первый раз", s.post("/auth/ticket/signup", M{"ticket": m["ticket"], "name": "А", "org_name": "Д"}, ""), 200)
	s.expect("второй раз", s.post("/auth/ticket/signup", M{"ticket": m["ticket"], "name": "А", "org_name": "Д"}, ""), 410)
	// Нет почты в токене — просим другой способ.
	s.expect("нет почты", s.post("/auth/social/apple", s.token(social.Apple, "s-"+uniq(), "", nil, nil), ""), 422)
}

// SOC-07: nonce одноразовый, неверный токен — 401 без подробностей.
func TestSocialNonceReplay(t *testing.T) {
	s := newSocialEnv(t, 1000)
	b := s.token(social.Google, "s-"+uniq(), gmail("n"), nil, nil)
	s.expect("первый", s.post("/auth/social/google", b, ""), 200)
	w := s.post("/auth/social/google", b, "")
	if w.Code != 401 || s.json(w)["code"] != "invalid_token" {
		t.Errorf("повтор токена: %d %s", w.Code, w.Body.String())
	}
	// nonce, которого сервер не выдавал
	s.expect("свой nonce", s.post("/auth/social/google", M{"id_token": s.f.Sign(socialtest.Claims(social.Google, "s", "a@gmail.com", "mine", nil)), "nonce": "mine"}, ""), 401)
	// истёкший
	b = s.token(social.Google, "s-"+uniq(), gmail("n"), nil, nil)
	s.db.Exec("UPDATE auth_nonces SET expires_at = now() - interval '1 minute' WHERE used_at IS NULL")
	s.expect("истёкший nonce", s.post("/auth/social/google", b, ""), 401)
	// провайдер недоступен — 503, а не «неверный вход»
	f := socialtest.New(t)
	f.Down = true
	s.r = NewRouter(Deps{DB: s.db, Sched: scheduler.NewScheduler(s.db), Social: f.Service()})
	s.expect("провайдер лежит", s.post("/auth/social/google", s.token(social.Google, "s", "a@gmail.com", nil, nil), ""), 503)
}

// SOC-08: доказанная почта связывается сама и с письмом; другой Google к занятому месту не подменяет привязку.
func TestSocialLinkVerified(t *testing.T) {
	s := newSocialEnv(t, 1000)
	o := s.owner("link")
	s.verified(o.Email)
	email := gmail("link")
	s.db.Model(&models.User{}).Where("id = ?", o.UserID).Update("email", email)
	m, st := s.social(social.Google, "sub-A-"+uniq(), strings.ToUpper(email), nil, nil)
	if st != "ok" || authAcct(s.env, m, "", "").UserID != o.UserID || s.providersOf(o.UserID) != "google" {
		t.Fatalf("не связали: %v", m)
	}
	if ms := s.mailsTo(email); len(ms) != 1 || !strings.Contains(ms[0].Text, "Google") {
		t.Errorf("письмо о новом способе: %v", ms)
	}
	var before, after models.UserIdentity
	s.db.Where("user_id = ?", o.UserID).First(&before)
	if _, st := s.social(social.Google, "sub-B-"+uniq(), email, nil, nil); st != "ok" {
		t.Errorf("второй Google с той же почтой: %s", st)
	}
	s.db.Where("user_id = ?", o.UserID).First(&after)
	if before.Subject != after.Subject {
		t.Error("привязку подменили")
	}
	s.expect("старый пароль работает", s.post("/auth/login", M{"email": email, "password": o.Password}, ""), 200)
}

// SOC-09: почту при регистрации никто не проверял — сами не связываем: пароль или новый пароль.
func TestSocialLinkUnverifiedAsksConfirmation(t *testing.T) {
	s := newSocialEnv(t, 1000)
	attacker := s.owner("pre") // чужой заранее завёл аккаунт на почту жертвы
	email := gmail("victim")
	s.db.Model(&models.User{}).Where("id = ?", attacker.UserID).Update("email", email)
	s.db.Create(&models.UserIdentity{UserID: attacker.UserID, Provider: social.Apple, Subject: "evil-" + uniq(), ClientID: socialtest.Bundle, RefreshTokenEnc: "x"})
	s.db.Create(&models.PushDevice{UserID: attacker.UserID, Token: "ExponentPushToken[" + uniq() + "]"})
	rev := "revert-" + uniq()
	until := time.Now().Add(24 * time.Hour)
	s.db.Create(&models.EmailChange{UserID: attacker.UserID, NewEmail: email, OldEmail: "evil-" + uniq() + "@test.local", TokenHash: uniq(), CancelTokenHash: uniq(), RevertTokenHash: &rev, RevertExpiresAt: &until, ConfirmedAt: &until, ExpiresAt: until})

	evilInvite := s.json(s.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/invites", attacker.Org), token: attacker.Token, org: attacker.Org, body: M{"role": "admin"}}))["token"]
	m, st := s.social(social.Google, "victim-"+uniq(), email, nil, nil)
	if st != "confirm" || m["access"] != nil || m["has_password"] != true || m["can_reset"] != true {
		t.Fatalf("ждали confirm: %v", m)
	}
	if s.providersOf(attacker.UserID) != "apple" {
		t.Error("связали без подтверждения")
	}
	// Коротко, вместе оба поля, ни одного — 400
	for _, b := range []M{{"new_password": "short"}, {}, {"password": "a", "new_password": "long-enough"}, {"password": "a", "reset": true}} {
		b["ticket"] = m["ticket"]
		s.expect("плохой запрос", s.post("/auth/ticket/link", b, ""), 400)
	}
	w := s.post("/auth/ticket/link", M{"ticket": m["ticket"], "new_password": "brand-new-pass"}, "")
	s.expect("новый пароль", w, 200)
	a := authAcct(s.env, s.json(w), email, "")
	if a.UserID != attacker.UserID || s.providersOf(a.UserID) != "google" || s.user(email).EmailVerifiedAt == nil {
		t.Errorf("аккаунт не очищен: %s", s.providersOf(a.UserID))
	}
	s.expect("вход по новому билету работает", s.do(req{method: "GET", path: "/auth/me", token: a.Token}), 200)
	s.expect("чужой вход закрыт", s.do(req{method: "GET", path: "/auth/me", token: attacker.Token}), 401)
	s.expect("чужой refresh закрыт", s.post("/auth/refresh", M{"refresh": attacker.Refresh}, ""), 401)
	s.expect("прежний пароль закрыт", s.post("/auth/login", M{"email": email, "password": attacker.Password}, ""), 401)
	s.expect("новый пароль", s.post("/auth/login", M{"email": email, "password": "brand-new-pass"}, ""), 200)
	var n int64
	s.db.Model(&models.PushDevice{}).Where("user_id = ?", a.UserID).Count(&n)
	var live int64
	s.db.Model(&models.EmailChange{}).Where("user_id = ? AND revert_expires_at > now()", a.UserID).Count(&live)
	if n != 0 || live != 0 {
		t.Errorf("устройства %d, ссылки отката %d", n, live)
	}
	s.expect("его приглашение погашено", s.do(req{method: "GET", path: fmt.Sprintf("/invites/%v", evilInvite)}), 410)
	s.expect("билет одноразовый", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "new_password": "brand-new-pass"}, ""), 410)
}

// SOC-10: «Это ваш аккаунт?» с паролем: связывает, почта доказана; не больше 5 попыток; смена пароля гасит билет.
func TestSocialLinkByPassword(t *testing.T) {
	s := newSocialEnv(t, 1000)
	mk := func() (acct, M) {
		o := s.owner("pw")
		email := gmail("pw")
		s.db.Model(&models.User{}).Where("id = ?", o.UserID).Update("email", email)
		o.Email = email
		m, _ := s.social(social.Google, "s-"+uniq(), email, nil, nil)
		return o, m
	}
	o, m := mk()
	s.expect("неверный", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "password": "wrong-pass"}, ""), 403)
	s.expect("верный", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "password": o.Password}, ""), 200)
	if s.providersOf(o.UserID) != "google" || s.user(o.Email).EmailVerifiedAt == nil {
		t.Error("не связан")
	}
	s.expect("прежние входы живы", s.do(req{method: "GET", path: "/auth/me", token: o.Token}), 200)

	o, m = mk()
	for range 5 {
		s.expect("неверный", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "password": "wrong-pass"}, ""), 403)
	}
	s.expect("шестая попытка, даже верная", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "password": o.Password}, ""), 410)

	o, m = mk()
	s.expect("смена пароля", s.post("/auth/password", M{"current_password": o.Password, "new_password": "another-pass-1"}, o.Token), 200)
	s.expect("билет до смены пароля", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "new_password": "brand-new-pass"}, ""), 410)
}

// SOC-11: Google, который не отвечает за почту, — только пароль; аккаунт без чужой почты создаётся, но почта не доказана.
func TestSocialUntrustedGoogleEmail(t *testing.T) {
	s := newSocialEnv(t, 1000)
	o := s.owner("untrusted")
	s.verified(o.Email)
	m, st := s.social(social.Google, "s-"+uniq(), o.Email, nil, nil) // @test.local без hd
	if st != "confirm" || m["can_reset"] != false {
		t.Fatalf("%v", m)
	}
	s.expect("новый пароль запрещён", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "new_password": "brand-new-pass"}, ""), 403)
	s.expect("пароль подходит", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "password": o.Password}, ""), 200)

	s.verified(o.Email)
	m, _ = s.social(social.Google, "s-"+uniq(), s.owner("u2").Email, nil, nil)
	s.expect("сброс без пароля запрещён", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "reset": true}, ""), 403)
	email := "fresh-" + uniq() + "@test.local"
	m, _ = s.social(social.Google, "s-"+uniq(), email, nil, nil)
	s.expect("регистрация", s.post("/auth/ticket/signup", M{"ticket": m["ticket"], "name": "Б", "org_name": "Д"}, ""), 200)
	u := s.user(email)
	if u.ID == 0 || u.EmailVerifiedAt != nil {
		t.Errorf("почта не должна считаться доказанной: %+v", u)
	}
	// Настоящий хозяин ящика доказал почту кодом: пароля нет — сразу вход, чужой Google отключён.
	rid, code := s.code(email)
	w := s.post("/auth/code/verify", M{"request_id": rid, "code": code}, "")
	if s.json(w)["status"] != "ok" || s.providersOf(u.ID) != "" || s.user(email).EmailVerifiedAt == nil {
		t.Errorf("хозяин ящика: %s способы %q", w.Body.String(), s.providersOf(u.ID))
	}
}

// SOC-12: приглашение через Apple/Google: сразу в доме; имя — из приглашения или провайдера, иначе шаг «имя».
func TestSocialInvite(t *testing.T) {
	s := newSocialEnv(t, 1000)
	o := s.owner("inv")
	invite := func(name, email string) string {
		w := s.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/invites", o.Org), token: o.Token, org: o.Org, body: M{"role": "helper", "name": name, "email": email}})
		s.expect("приглашение", w, 201)
		tok, _ := s.json(w)["token"].(string)
		return tok
	}
	// Скрытая почта Apple не совпадает с почтой приглашения — пускаем: право даёт ссылка.
	tok := invite("Мария", "maria@test.local")
	m, st := s.social(social.Apple, "s-"+uniq(), uniq()+"@privaterelay.appleid.com", nil, M{"invite_token": tok})
	a := authAcct(s.env, m, "", "")
	if st != "ok" || a.Org != o.Org {
		t.Fatalf("%v", m)
	}
	s.expect("второй раз той же ссылкой", s.post("/auth/social/google", s.token(social.Google, "s-"+uniq(), gmail("x"), nil, M{"invite_token": tok}), ""), 410)
	s.expect("нет такой ссылки", s.post("/auth/social/google", s.token(social.Google, "s-"+uniq(), gmail("x"), nil, M{"invite_token": "nope"}), ""), 404)
	// Apple: почты и имени из приглашения в нём не остаётся; имя от Apple приглашение не заменяет.
	var left models.Invite
	s.db.Where("token = ?", tok).First(&left)
	if left.Email != "" || left.Name != "" {
		t.Errorf("в приглашении остались данные: %q %q", left.Email, left.Name)
	}
	tok = invite("Бабушка", "")
	m, _ = s.social(social.Apple, "s-"+uniq(), gmail("named"), nil, M{"invite_token": tok, "name": "Anna Apple"})
	var ms models.Membership
	s.db.Where("user_id = ? AND organization_id = ?", authAcct(s.env, m, "", "").UserID, o.Org).First(&ms)
	if ms.DisplayName == "Бабушка" {
		t.Error("имя от Apple заменено именем из приглашения")
	}
	// Apple без имени — не выпрашиваем.
	if m, st = s.social(social.Apple, "s-"+uniq(), gmail("noname"), nil, M{"invite_token": invite("", "")}); st != "ok" {
		t.Errorf("Apple без имени: %v", m)
	}
	// Google без имени и приглашение без имени — спрашиваем.
	tok = invite("", "")
	m, st = s.social(social.Google, "s-"+uniq(), gmail("noname"), nil, M{"invite_token": tok})
	if st != "signup" || m["invite"] != true {
		t.Fatalf("%v", m)
	}
	s.expect("без имени", s.post("/auth/ticket/signup", M{"ticket": m["ticket"]}, ""), 400)
	w := s.post("/auth/ticket/signup", M{"ticket": m["ticket"], "name": "Лан"}, "")
	s.expect("с именем", w, 200)
	if a := authAcct(s.env, s.json(w), "", ""); a.Org != o.Org {
		t.Errorf("не в том доме: %+v", a)
	}
	var homes int64
	s.db.Model(&models.Membership{}).Where("user_id = ? AND role = 'owner'", authAcct(s.env, s.json(w), "", "").UserID).Count(&homes)
	if homes != 0 {
		t.Error("приглашённому создали свой дом")
	}
	// Уже есть аккаунт с этим способом — добавляем дом; основного админа ссылка «помощник» не понижает.
	b, sub := s.newSocialOwner(social.Google)
	// HOME-16: дом из приглашения — номером: названия у домов бывают одинаковые. Без приглашения номера нет.
	m, st = s.social(social.Google, sub, b.Email, nil, M{"invite_token": invite("", "")})
	if st != "ok" || m["organization_id"] != float64(o.Org) {
		t.Errorf("существующий аккаунт не принял приглашение: %v", m)
	}
	if m, _ = s.social(social.Google, sub, b.Email, nil, nil); m["organization_id"] != nil {
		t.Errorf("вход без приглашения назвал дом: %v", m["organization_id"])
	}
	var roles []string
	s.db.Model(&models.Membership{}).Where("user_id = ?", b.UserID).Order("id").Pluck("role", &roles)
	if strings.Join(roles, ",") != "owner,helper" {
		t.Errorf("роли %v", roles)
	}
	// Есть аккаунт с паролем и недоказанной почтой — сначала пароль, потом вступает.
	c := s.owner("inv2")
	email := gmail("inv2")
	s.db.Model(&models.User{}).Where("id = ?", c.UserID).Update("email", email)
	m, st = s.social(social.Google, "s-"+uniq(), email, nil, M{"invite_token": invite("", "")})
	if st != "confirm" {
		t.Fatalf("%v", m)
	}
	s.expect("пароль и приглашение", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "password": c.Password}, ""), 200)
	var n int64
	s.db.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ?", c.UserID, o.Org).Count(&n)
	if n != 1 {
		t.Error("не вступил в дом")
	}
	// Код из письма по приглашению.
	tok = invite("Нина", "")
	em := "code-inv-" + uniq() + "@test.local"
	rid, code := s.code(em)
	w = s.post("/auth/code/verify", M{"request_id": rid, "code": code, "invite_token": tok}, "")
	s.expect("код и приглашение", w, 200)
	if a := authAcct(s.env, s.json(w), "", ""); a.Org != o.Org || s.user(em).Name != "Нина" {
		t.Errorf("приглашение по коду: %+v", a)
	}
}

// CODE-01: код: вход и регистрация; одноразовый, 10 минут, 5 попыток.
func TestEmailCodeSignIn(t *testing.T) {
	s := newSocialEnv(t, 1000)
	email := "code-" + uniq() + "@test.local"
	rid, code := s.code(email)
	w := s.post("/auth/code/verify", M{"request_id": rid, "code": code}, "")
	s.expect("новый адрес", w, 200)
	m := s.json(w)
	if m["status"] != "signup" {
		t.Fatalf("%v", m)
	}
	s.expect("код второй раз", s.post("/auth/code/verify", M{"request_id": rid, "code": code}, ""), 410)
	w = s.post("/auth/ticket/signup", M{"ticket": m["ticket"], "org_name": "Дом"}, "")
	s.expect("регистрация", w, 200)
	if u := s.user(email); u.EmailVerifiedAt == nil || u.PasswordHash != "" || u.Name != strings.Split(email, "@")[0] {
		t.Errorf("%+v", u)
	}
	s.db.Exec("UPDATE email_codes SET created_at = created_at - interval '2 minutes' WHERE email = ?", email)
	rid, code = s.code(strings.ToLower(email))
	w = s.post("/auth/code/verify", M{"request_id": rid, "code": code}, "")
	if s.json(w)["status"] != "ok" {
		t.Errorf("вход по коду: %s", w.Body.String())
	}
	// Пять неверных — код больше не действует, даже верный.
	s.db.Exec("UPDATE email_codes SET created_at = created_at - interval '2 minutes' WHERE email = ?", email)
	rid, code = s.code(email)
	wrong := "000000"
	if code == wrong {
		wrong = "000001"
	}
	for i := range 5 {
		w := s.post("/auth/code/verify", M{"request_id": rid, "code": wrong}, "")
		if w.Code != 400 || s.json(w)["code"] != "code_invalid" || int(s.json(w)["attempts_left"].(float64)) != 4-i {
			t.Errorf("попытка %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	s.expect("шестая", s.post("/auth/code/verify", M{"request_id": rid, "code": code}, ""), 410)
	// Истёк.
	s.db.Exec("UPDATE email_codes SET created_at = created_at - interval '2 minutes' WHERE email = ?", email)
	rid, code = s.code(email)
	s.db.Exec("UPDATE email_codes SET expires_at = now() - interval '1 second' WHERE email = ?", email)
	s.expect("истёк", s.post("/auth/code/verify", M{"request_id": rid, "code": code}, ""), 410)
	// Номер запроса другого человека с верным кодом — не подходит.
	other := "code-" + uniq() + "@test.local"
	rid2, _ := s.code(other)
	s.db.Exec("UPDATE email_codes SET created_at = created_at - interval '2 minutes' WHERE email = ?", email)
	_, code = s.code(email)
	if w := s.post("/auth/code/verify", M{"request_id": rid2, "code": code}, ""); w.Code == 200 {
		t.Error("код чужого запроса подошёл")
	}
	// В базе кода нет.
	var rows []models.EmailCode
	s.db.Where("email = ?", email).Find(&rows)
	for _, r := range rows {
		if strings.Contains(r.CodeHash, code) || len(r.CodeHash) != 64 {
			t.Errorf("код в базе: %+v", r)
		}
	}
}

// CODE-02: параллельные проверки не дают больше пяти попыток.
func TestEmailCodeConcurrentAttempts(t *testing.T) {
	s := newSocialEnv(t, 1000)
	rid, code := s.code("par-" + uniq() + "@test.local")
	wrong := "111111"
	if code == wrong {
		wrong = "222222"
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	tried := 0
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := s.post("/auth/code/verify", M{"request_id": rid, "code": wrong}, ""); w.Code == 400 {
				mu.Lock()
				tried++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if tried != 5 {
		t.Errorf("попыток засчитано %d, ждали 5", tried)
	}
}

// CODE-03: лимиты на адрес и одинаковый ответ, есть аккаунт или нет.
func TestEmailCodeLimitsUniform(t *testing.T) {
	s := newSocialEnv(t, 1000)
	o := s.owner("uni")
	shape := func(email string) string {
		var out []string
		step := func() {
			start := time.Now()
			w := s.post("/auth/code", M{"email": email, "locale": "ru"}, "")
			if time.Since(start) < 290*time.Millisecond {
				t.Errorf("%s: ответ слишком быстрый", email)
			}
			var keys []string
			for _, k := range []string{"request_id", "expires_in", "resend_after", "code", "error"} {
				if _, ok := s.json(w)[k]; ok {
					keys = append(keys, k)
				}
			}
			out = append(out, fmt.Sprint(w.Code, keys, s.json(w)["code"]))
		}
		step()
		step() // через секунду — рано
		for range 5 {
			s.db.Exec("UPDATE email_codes SET created_at = created_at - interval '2 minutes' WHERE email = ?", email)
			step()
		}
		return strings.Join(out, "|")
	}
	known, unknown := shape(o.Email), shape("nobody-"+uniq()+"@test.local")
	if known != unknown {
		t.Errorf("ответы различаются:\n%s\n%s", known, unknown)
	}
	if !strings.Contains(known, "too_soon") || !strings.Contains(known, "too_many") {
		t.Errorf("лимиты не сработали: %s", known)
	}
	if a, b := s.mailsTo(o.Email), len(s.mailsTo("x")); len(a) == 0 || b != 0 {
		t.Error("письма")
	}
	s.expect("не почта", s.post("/auth/code", M{"email": "nope"}, ""), 400)
	// Десять в сутки.
	day := "day-" + uniq() + "@test.local"
	for i := range 11 {
		s.db.Exec("UPDATE email_codes SET created_at = created_at - interval '2 hours' WHERE email = ?", day)
		want := 200
		if i == 10 {
			want = 429
		}
		s.expect(fmt.Sprint("письмо ", i+1), s.post("/auth/code", M{"email": day}, ""), want)
	}
}

// CODE-04: код на почту аккаунта с паролем и недоказанной почтой — тоже «Это ваш аккаунт?».
func TestEmailCodeUnverifiedAccount(t *testing.T) {
	s := newSocialEnv(t, 1000)
	o := s.owner("cu")
	rid, code := s.code(o.Email)
	w := s.post("/auth/code/verify", M{"request_id": rid, "code": code}, "")
	m := s.json(w)
	if m["status"] != "confirm" || m["can_reset"] != true || m["access"] != nil {
		t.Fatalf("%v", m)
	}
	s.expect("новый пароль", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "new_password": "brand-new-pass"}, ""), 200)
	s.expect("прежний вход закрыт", s.do(req{method: "GET", path: "/auth/me", token: o.Token}), 401)
	s.db.Exec("UPDATE email_codes SET created_at = created_at - interval '2 minutes' WHERE email = ?", o.Email)
	rid, code = s.code(o.Email)
	if w := s.post("/auth/code/verify", M{"request_id": rid, "code": code}, ""); s.json(w)["status"] != "ok" {
		t.Errorf("дальше — сразу вход: %s", w.Body.String())
	}
}

// SOC-27: «не помню пароль» в «Это ваш аккаунт?» — без нового пароля: вход, прежний пароль и входы закрыты.
func TestSocialLinkResetWithoutPassword(t *testing.T) {
	s := newSocialEnv(t, 1000)
	o := s.owner("rs")
	email := gmail("rs")
	s.db.Model(&models.User{}).Where("id = ?", o.UserID).Update("email", email)
	sub := "rs-" + uniq()
	m, _ := s.social(social.Apple, sub, email, nil, nil)
	w := s.post("/auth/ticket/link", M{"ticket": m["ticket"], "reset": true}, "")
	s.expect("вход", w, 200)
	if s.user(email).PasswordHash != "" || s.providersOf(o.UserID) != "apple" {
		t.Error("пароль или способы входа не те")
	}
	s.expect("прежний пароль", s.post("/auth/login", M{"email": email, "password": o.Password}, ""), 401)
	s.expect("прежний вход", s.do(req{method: "GET", path: "/auth/me", token: o.Token}), 401)
	// Тот же человек на Android: Apple нет, но код на ту же почту приводит в тот же дом (SOC-28).
	rid, code := s.code(email)
	w = s.post("/auth/code/verify", M{"request_id": rid, "code": code}, "")
	if a := authAcct(s.env, s.json(w), email, ""); a.UserID != o.UserID || a.Org != o.Org {
		t.Errorf("код после Apple: %+v", a)
	}
	// И «Забыли пароль?».
	s.expect("forgot", s.post("/auth/password/forgot", M{"email": email}, ""), 200)
	ms := s.mailsTo(email)
	tok := regexp.MustCompile(`reset-password\?token=([0-9a-f]+)`).FindStringSubmatch(ms[len(ms)-1].Text)[1]
	s.expect("пароль по ссылке", s.post("/auth/password/reset", M{"token": tok, "password": "android-pass-1"}, ""), 200)
	s.expect("вход паролем", s.post("/auth/login", M{"email": email, "password": "android-pass-1"}, ""), 200)
	if got := s.providersOf(o.UserID); got != "apple" {
		t.Errorf("Apple со своей почтой должен остаться: %q", got)
	}
}

// SOC-13: «Забыли пароль?» для недоказанной почты закрывает чужие способы входа; для доказанной — не трогает.
func TestResetProvesEmail(t *testing.T) {
	s := newSocialEnv(t, 1000)
	link := regexp.MustCompile(`reset-password\?token=([0-9a-f]+)`)
	for _, verified := range []bool{false, true} {
		o := s.owner("rst")
		if verified {
			s.verified(o.Email)
		}
		s.db.Create(&models.UserIdentity{UserID: o.UserID, Provider: social.Google, Subject: "g-" + uniq(), Email: o.Email})
		// Чужой Apple (другая почта), подключённый по украденному паролю, сброс отключает всегда.
		s.db.Create(&models.UserIdentity{UserID: o.UserID, Provider: social.Apple, Subject: "a-" + uniq(), Email: "evil@test.local"})
		s.expect("forgot", s.post("/auth/password/forgot", M{"email": o.Email}, ""), 200)
		ms := s.mailsTo(o.Email)
		tok := link.FindStringSubmatch(ms[len(ms)-1].Text)[1]
		s.expect("reset", s.post("/auth/password/reset", M{"token": tok, "password": "brand-new-pass"}, ""), 200)
		want := ""
		if verified {
			want = "google"
		}
		if got := s.providersOf(o.UserID); got != want || s.user(o.Email).EmailVerifiedAt == nil {
			t.Errorf("доказана=%v: способы %q, ждали %q", verified, got, want)
		}
	}
}

// SOC-14: аккаунт без пароля: подтверждение вместо пароля — удалить, передать дом, сменить почту, задать пароль.
func TestPasswordlessActions(t *testing.T) {
	s := newSocialEnv(t, 1000)
	a, sub := s.newSocialOwner(social.Google)
	// Пароль не спрашиваем: его нет
	for path, body := range map[string]M{
		"/auth/password": {"current_password": "any-pass-1", "new_password": "brand-new-pass"},
		"/auth/email":    {"current_password": "any-pass-1", "new_email": "n-" + uniq() + "@test.local"},
	} {
		w := s.post(path, body, a.Token)
		if w.Code != 403 || s.json(w)["code"] != "reauth_required" {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
		for _, k := range []string{"current_password", "reauth"} {
			delete(body, k)
		}
		s.expect(path+" без подтверждения", s.post(path, body, a.Token), 400)
	}
	s.expect("удаление без пароля и подтверждения", s.do(req{method: "DELETE", path: "/auth/me", token: a.Token, body: M{}}), 400)
	s.expect("чужое подтверждение", s.do(req{method: "DELETE", path: "/auth/me", token: a.Token, body: M{"reauth": "nope"}}), 403)

	// Подтверждение чужим Google — нет, своим — да; на другом аккаунте не действует.
	w := s.post("/auth/reauth/social/google", s.token(social.Google, "other-"+uniq(), a.Email, nil, nil), a.Token)
	if w.Code != 403 || s.json(w)["code"] != "identity_mismatch" {
		t.Errorf("чужой Google: %d %s", w.Code, w.Body.String())
	}
	w = s.post("/auth/reauth/social/google", s.token(social.Google, sub, a.Email, nil, nil), a.Token)
	s.expect("свой Google", w, 200)
	re, _ := s.json(w)["reauth"].(string)
	b, _ := s.newSocialOwner(social.Google)
	s.expect("чужой аккаунт", s.do(req{method: "DELETE", path: "/auth/me", token: b.Token, body: M{"reauth": re}}), 403)

	// Смена почты: подтверждение гаснет только вместе с действием.
	s.expect("плохая почта", s.post("/auth/email", M{"reauth": re, "new_email": a.Email}, a.Token), 400)
	s.expect("смена почты", s.post("/auth/email", M{"reauth": re, "new_email": "n-" + uniq() + "@test.local"}, a.Token), 202)
	s.expect("подтверждение одноразовое", s.post("/auth/email", M{"reauth": re, "new_email": "m-" + uniq() + "@test.local"}, a.Token), 403)

	// Передача дома
	adm := s.member(a, "admin", "pl")
	tr := fmt.Sprintf("/orgs/%d/transfer-ownership", a.Org)
	s.expect("без подтверждения", s.do(req{method: "POST", path: tr, token: a.Token, org: a.Org, body: M{"user_id": adm.UserID, "password": "x"}}), 403)
	s.expect("с подтверждением", s.do(req{method: "POST", path: tr, token: a.Token, org: a.Org, body: M{"user_id": adm.UserID, "reauth": s.reauthCode(a)}}), 204)

	// Задать пароль
	s.db.Exec("UPDATE email_codes SET created_at = created_at - interval '2 minutes'")
	w = s.post("/auth/password", M{"reauth": s.reauthCode(a), "new_password": "first-password"}, a.Token)
	s.expect("задать пароль", w, 200)
	a.Token, _ = s.json(w)["access"].(string)
	s.expect("вход паролем", s.post("/auth/login", M{"email": a.Email, "password": "first-password"}, ""), 200)

	// Код входа не годится для подтверждения и наоборот
	rid, code := s.code(a.Email)
	s.expect("код входа для действия", s.post("/auth/reauth/code/verify", M{"request_id": rid, "code": code}, a.Token), 410)

	// Подтверждение гаснет при смене пароля
	s.db.Exec("UPDATE email_codes SET created_at = created_at - interval '2 minutes'")
	re = s.reauthCode(a)
	w = s.post("/auth/password", M{"current_password": "first-password", "new_password": "second-password"}, a.Token)
	a.Token, _ = s.json(w)["access"].(string)
	s.expect("старое подтверждение", s.do(req{method: "DELETE", path: "/auth/me", token: a.Token, body: M{"reauth": re}}), 403)

	// Удаление по коду
	s.db.Exec("UPDATE email_codes SET created_at = created_at - interval '2 minutes'")
	s.expect("удаление", s.do(req{method: "DELETE", path: "/auth/me", token: a.Token, body: M{"reauth": s.reauthCode(a)}}), 204)
	for _, q := range []string{"SELECT count(*) FROM user_identities WHERE user_id = ?", "SELECT count(*) FROM auth_tickets WHERE user_id = ?", "SELECT count(*) FROM users WHERE id = ?"} {
		var n int64
		if s.db.Raw(q, a.UserID).Scan(&n); n != 0 {
			t.Errorf("%s: %d", q, n)
		}
	}
	var n int64
	if s.db.Model(&models.EmailCode{}).Where("email = ?", a.Email).Count(&n); n != 0 {
		t.Errorf("адрес остался в кодах: %d", n)
	}
	// Лимит писем на адрес удалением аккаунта не обнулить.
	s.db.Exec("UPDATE email_codes SET created_at = now() WHERE purpose = 'reauth' AND email LIKE 'mac:%'")
	s.db.Exec("UPDATE email_codes SET purpose = 'signin' WHERE email LIKE 'mac:%'")
	if w := s.post("/auth/code", M{"email": a.Email}, ""); s.json(w)["code"] != "too_soon" {
		t.Errorf("лимит после удаления: %d %s", w.Code, w.Body.String())
	}
	// Тем же Google — снова новый человек.
	if _, st := s.social(social.Google, sub, a.Email, nil, nil); st != "signup" {
		t.Errorf("после удаления: %s", st)
	}
}

// SOC-15: удаление аккаунта и отключение способа отзывают доступ Apple; сбой Apple удалению не мешает и повторяется.
func TestAppleRevokedOnDeletion(t *testing.T) {
	s := newSocialEnv(t, 1000)
	s.db.Exec("DELETE FROM apple_revocations")
	waitRevoked := func(n int) []string {
		for range 100 {
			if r := s.f.RevokedList(); len(r) >= n {
				return r
			}
			time.Sleep(20 * time.Millisecond)
		}
		return s.f.RevokedList()
	}
	signup := func() (acct, string) {
		sub, email := "ap-"+uniq(), gmail("ap")
		s.f.Lock(func() { s.f.Codes["code-"+sub] = sub })
		m, _ := s.social(social.Apple, sub, email, nil, M{"code": "code-" + sub})
		w := s.post("/auth/ticket/signup", M{"ticket": m["ticket"], "name": "А", "org_name": "Д"}, "")
		s.expect("регистрация", w, 200)
		return authAcct(s.env, s.json(w), email, ""), sub
	}
	a, sub := signup()
	var ident models.UserIdentity
	s.db.Where("user_id = ?", a.UserID).First(&ident)
	if ident.RefreshTokenEnc == "" || strings.Contains(ident.RefreshTokenEnc, sub) {
		t.Fatalf("токен отзыва: %q", ident.RefreshTokenEnc)
	}
	s.expect("удаление", s.do(req{method: "DELETE", path: "/auth/me", token: a.Token, body: M{"reauth": s.reauthCode(a)}}), 204)
	if r := waitRevoked(1); len(r) != 1 || r[0] != socialtest.Bundle+":refresh-"+sub {
		t.Fatalf("отозвано %v", r)
	}
	// Apple лежит: аккаунт удаляется, отзыв — в очереди и проходит позже.
	b, sub2 := signup()
	re := s.reauthCode(b)
	s.f.Lock(func() { s.f.Down = true })
	s.expect("удаление при сбое Apple", s.do(req{method: "DELETE", path: "/auth/me", token: b.Token, body: M{"reauth": re}}), 204)
	for range 100 {
		var att int
		if s.db.Raw("SELECT coalesce(max(attempts), 0) FROM apple_revocations").Scan(&att); att > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.f.Lock(func() { s.f.Down = false })
	handlers.RunAuthJobs(s.db, s.svc) // час ещё не прошёл
	if r := s.f.RevokedList(); len(r) != 1 {
		t.Errorf("повтор раньше времени: %v", r)
	}
	s.db.Exec("UPDATE apple_revocations SET next_at = now()")
	handlers.RunAuthJobs(s.db, s.svc)
	var left int64
	s.db.Model(&models.AppleRevocation{}).Count(&left)
	if r := s.f.RevokedList(); len(r) != 2 || r[1] != socialtest.Bundle+":refresh-"+sub2 || left != 0 {
		t.Errorf("после восстановления: %v, в очереди %d", r, left)
	}
	// Неверный код авторизации входу не мешает.
	if _, st := s.social(social.Apple, "ap-"+uniq(), gmail("ap"), nil, M{"code": "bad"}); st != "signup" {
		t.Errorf("вход с неверным кодом Apple: %s", st)
	}
	// Вошёл и не закончил регистрацию — через сутки доступ отзываем.
	sub3 := "ap-" + uniq()
	s.f.Lock(func() { s.f.Codes["c3"] = sub3 })
	s.social(social.Apple, sub3, gmail("ap"), nil, M{"code": "c3"})
	s.db.Exec("UPDATE auth_tickets SET expires_at = now() - interval '2 days' WHERE subject = ?", sub3)
	handlers.RunAuthJobs(s.db, s.svc)
	if r := s.f.RevokedList(); len(r) != 3 || !strings.HasSuffix(r[2], sub3) {
		t.Errorf("брошенная регистрация: %v", r)
	}
}

// SOC-25: подтверждение смены почты по чужой ссылке не делает почту доказанной для автоматического связывания.
func TestEmailChangeDoesNotProveForLinking(t *testing.T) {
	s := newSocialEnv(t, 1000)
	o := s.owner("chg")
	s.verified(o.Email)
	email := gmail("chg")
	s.expect("запрос", s.post("/auth/email", M{"current_password": o.Password, "new_email": email}, o.Token), 202)
	ms := s.mailsTo(email)
	tok := regexp.MustCompile(`confirm-email\?token=([0-9a-f]+)`).FindStringSubmatch(ms[len(ms)-1].Text)[1]
	s.expect("подтверждение", s.post("/auth/email/confirm", M{"token": tok}, ""), 200)
	if _, st := s.social(social.Google, "s-"+uniq(), email, nil, nil); st != "confirm" {
		t.Errorf("после смены почты: %s, ждали confirm", st)
	}
}

// SOC-26: осиротевшая привязка (аккаунт удалила прежняя версия сервера) не ломает вход; уборка её убирает.
func TestOrphanIdentity(t *testing.T) {
	s := newSocialEnv(t, 1000)
	for _, sweep := range []bool{false, true} {
		sub := "orph-" + uniq()
		s.db.Create(&models.UserIdentity{UserID: 2_000_000_000, Provider: social.Google, Subject: sub})
		if sweep {
			handlers.RunAuthJobs(s.db, s.svc)
			var n int64
			if s.db.Model(&models.UserIdentity{}).Where("subject = ?", sub).Count(&n); n != 0 {
				t.Error("уборка оставила привязку")
			}
		}
		if _, st := s.social(social.Google, sub, gmail("orph"), nil, nil); st != "signup" {
			t.Errorf("вход с осиротевшей привязкой: %s", st)
		}
	}
}

// SOC-16: способы входа в профиле: подключить и отключить — с подтверждением; чужой способ не забрать.
func TestSignInMethods(t *testing.T) {
	s := newSocialEnv(t, 1000)
	o := s.owner("mth")
	add := func(sub string, extra M) *httptest.ResponseRecorder {
		return s.post("/auth/methods/google", s.token(social.Google, sub, gmail("mth"), nil, extra), o.Token)
	}
	sub := "mth-" + uniq()
	s.expect("без подтверждения", add(sub, nil), 403)
	s.expect("неверный пароль", add(sub, M{"password": "wrong-pass"}), 403)
	w := add(sub, M{"password": o.Password})
	s.expect("подключить", w, 200)
	if ms := s.mailsTo(o.Email); len(ms) < 2 || !strings.Contains(ms[len(ms)-1].Text, "Google") {
		t.Error("нет письма о подключении")
	}
	s.expect("подтверждение неверным паролем", s.post("/auth/reauth/password", M{"password": "wrong-pass"}, o.Token), 403)
	s.expect("подтверждение паролем", s.post("/auth/reauth/password", M{"password": o.Password}, o.Token), 200)
	s.expect("второй Google", add("mth-"+uniq(), M{"password": o.Password}), 409)
	if _, st := s.social(social.Google, sub, "whatever-"+uniq()+"@gmail.com", nil, nil); st != "ok" {
		t.Error("вход подключённым способом")
	}
	p := s.owner("mth2")
	s.expect("чужой способ", s.post("/auth/methods/google", s.token(social.Google, sub, gmail("x"), nil, M{"password": p.Password}), p.Token), 409)

	m := s.json(s.do(req{method: "GET", path: "/auth/methods", token: o.Token}))
	if m["has_password"] != true || len(m["identities"].([]any)) != 1 || strings.Contains(fmt.Sprint(m), sub) {
		t.Errorf("%v", m)
	}
	del := func(token string, body M) int {
		return s.do(req{method: "DELETE", path: "/auth/methods/google", token: token, body: body}).Code
	}
	if c := del(o.Token, M{}); c != 403 {
		t.Errorf("отключить без подтверждения: %d", c)
	}
	if c := del(o.Token, M{"password": o.Password}); c != 200 {
		t.Errorf("отключить: %d", c)
	}
	if c := del(o.Token, M{"password": o.Password}); c != 404 {
		t.Errorf("отключить второй раз: %d", c)
	}
	// Последний способ входа не отключить, если коды выключены.
	a, asub := s.newSocialOwner(social.Google)
	re := s.json(s.post("/auth/reauth/social/google", s.token(social.Google, asub, a.Email, nil, nil), a.Token))["reauth"]
	t.Setenv("AUTH_EMAIL_CODE", "")
	if c := del(a.Token, M{"reauth": re}); c != 409 {
		t.Errorf("последний способ: %d", c)
	}
	t.Setenv("AUTH_EMAIL_CODE", "1")
	s.db.Model(&models.User{}).Where("id = ?", a.UserID).Update("email", uniq()+"@privaterelay.appleid.com")
	if c := del(a.Token, M{"reauth": re}); c != 409 {
		t.Errorf("скрытая почта: коды могут не дойти: %d", c)
	}
	s.db.Model(&models.User{}).Where("id = ?", a.UserID).Update("email", a.Email)
	if c := del(a.Token, M{"reauth": re}); c != 200 {
		t.Errorf("с кодами можно: %d", c)
	}
}

// SOC-17: «это не я» в письме о смене почты отключает Apple/Google и пароль.
func TestEmailRevertDropsIdentities(t *testing.T) {
	s := newSocialEnv(t, 1000)
	o := s.owner("rvt")
	s.verified(o.Email)
	s.db.Create(&models.UserIdentity{UserID: o.UserID, Provider: social.Google, Subject: "g-" + uniq()})
	s.db.Create(&models.PushDevice{UserID: o.UserID, Token: "ExponentPushToken[" + uniq() + "]"})
	s.db.Create(&models.OAuthGrant{UserID: o.UserID, OrgID: o.Org, ClientID: "c", ClientName: "Claude"})
	s.expect("запрос", s.post("/auth/email", M{"current_password": o.Password, "new_email": "n-" + uniq() + "@test.local"}, o.Token), 202)
	ms := s.mailsTo(o.Email)
	tok := regexp.MustCompile(`cancel-email\?token=([0-9a-f]+)`).FindStringSubmatch(ms[len(ms)-1].Text)[1]
	s.expect("это не я", s.post("/auth/email/cancel", M{"token": tok}, ""), 200)
	if got := s.providersOf(o.UserID); got != "" {
		t.Errorf("способы остались: %s", got)
	}
	var devices, grants int64
	s.db.Model(&models.PushDevice{}).Where("user_id = ?", o.UserID).Count(&devices)
	s.db.Model(&models.OAuthGrant{}).Where("user_id = ? AND revoked_at IS NULL", o.UserID).Count(&grants)
	if devices != 0 || grants != 0 {
		t.Errorf("остались устройства %d и подключения Claude %d", devices, grants)
	}
	s.expect("пароль сброшен", s.post("/auth/login", M{"email": o.Email, "password": o.Password}, ""), 401)
}

// SOC-18: возврат Apple на вебе: форма с чужого Origin проходит мимо CORS и уходит в часть адреса после #.
func TestAppleWebCallback(t *testing.T) {
	s := newSocialEnv(t, 1000)
	form := url.Values{"state": {"st"}, "id_token": {"a.b.c"}, "code": {"cd"}, "user": {`{"name":{"firstName":" Анна ","lastName":"К"},"email":"x@y.z"}`}, "extra": {"no"}}
	hr := httptest.NewRequest("POST", "/auth/apple/callback", strings.NewReader(form.Encode()))
	hr.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hr.Header.Set("Origin", "https://appleid.apple.com")
	hr.Host = "evil.example"
	w := httptest.NewRecorder()
	s.r.ServeHTTP(w, hr)
	loc, frag, _ := strings.Cut(w.Header().Get("Location"), "#")
	q, _ := url.ParseQuery(frag)
	if w.Code != http.StatusSeeOther || loc != handlers.DefaultPublicAppURL+"/social-callback" || q.Get("state") != "st" ||
		q.Get("id_token") != "a.b.c" || q.Get("code") != "cd" || q.Get("name") != "Анна К" || q.Has("extra") || q.Get("provider") != "apple" {
		t.Errorf("%d %s %v", w.Code, loc, q)
	}
	var p struct {
		Apple struct {
			Redirect string `json:"web_redirect_uri"`
		}
	}
	_ = json.Unmarshal(s.do(req{method: "GET", path: "/auth/providers"}).Body.Bytes(), &p)
	if p.Apple.Redirect != "https://www.helperday.app/auth/apple/callback" {
		t.Errorf("адрес возврата %q", p.Apple.Redirect)
	}
}

// SOC-19: одновременный вход нового человека с двух устройств — один аккаунт.
func TestSocialConcurrentSignup(t *testing.T) {
	s := newSocialEnv(t, 1000)
	email, sub := gmail("race"), "race-"+uniq()
	var tickets []any
	for range 4 {
		m, _ := s.social(social.Google, sub, email, nil, nil)
		tickets = append(tickets, m["ticket"])
	}
	var wg sync.WaitGroup
	codes := make([]int, len(tickets))
	for i, tk := range tickets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = s.post("/auth/ticket/signup", M{"ticket": tk, "name": "А", "org_name": "Д"}, "").Code
		}()
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		if c == 200 {
			ok++
		} else if c != 409 {
			t.Errorf("код %d", c)
		}
	}
	var users, orgs int64
	s.db.Model(&models.User{}).Where("email = ?", email).Count(&users)
	s.db.Raw("SELECT count(*) FROM organizations WHERE owner_user_id = ?", s.user(email).ID).Scan(&orgs)
	if ok != 1 || users != 1 || orgs != 1 {
		t.Errorf("входов %d, людей %d, домов %d", ok, users, orgs)
	}
}

// CODE-05: подбор ограничен и на IP: лимит входа общий.
func TestSocialRateLimits(t *testing.T) {
	s := newSocialEnv(t, 1)
	last := 0
	for range 11 {
		last = s.do(req{method: "POST", path: "/auth/code/verify", body: M{"request_id": "x", "code": "123456"}, remote: "203.0.113.77:1"}).Code
	}
	if last != 429 {
		t.Errorf("11-я неудача: %d", last)
	}
	for i := range 11 {
		last = s.do(req{method: "POST", path: "/auth/code", body: M{"email": fmt.Sprintf("rl%d-%s@test.local", i, uniq())}, remote: "203.0.113.78:1"}).Code
	}
	if last != 429 {
		t.Errorf("11-й запрос кода: %d", last)
	}
}
