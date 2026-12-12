package server

import (
	"fmt"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/auth"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
)

// Вход на сайт по QR из приложения (internal/handlers/qr_login.go, docs/вход-по-qr/prd.md).

const qrMacChrome = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

type qrReq struct{ ID, Secret, Code string }

// qrEnv — способ включён; запросы сайта — со своего адреса (лимит ждущих QR — на адрес).
type qrEnv struct {
	*env
	remote string
}

func newQREnv(t *testing.T) *qrEnv {
	t.Setenv("QR_LOGIN_ENABLED", "1")
	return &qrEnv{env: newEnv(t, 1000), remote: fmt.Sprintf("198.51.100.%d:4000", time.Now().UnixNano()%250+1)}
}

// later — часы сервера ушли вперёд на d.
func later(t *testing.T, d time.Duration) {
	was := clock.Now
	clock.Now = func() time.Time { return time.Now().Add(d) }
	t.Cleanup(func() { clock.Now = was })
}

func (e *qrEnv) create() qrReq {
	e.t.Helper()
	w := e.do(req{method: "POST", path: "/auth/qr", remote: e.remote, headers: map[string]string{"User-Agent": qrMacChrome, "X-App-Platform": "web"}})
	e.expect("новый QR", w, 200)
	m := e.json(w)
	url, _ := m["qr_url"].(string)
	q := qrReq{ID: fmt.Sprint(m["id"]), Secret: fmt.Sprint(m["poll_secret"])}
	if i := strings.IndexByte(url, '#'); i >= 0 {
		q.Code = url[i+1:]
	}
	return q
}

func (e *qrEnv) poll(q qrReq) map[string]any {
	e.t.Helper()
	w := e.do(req{method: "GET", path: "/auth/qr/" + q.ID, remote: e.remote, headers: map[string]string{"X-QR-Secret": q.Secret}})
	e.expect("опрос", w, 200)
	return e.json(w)
}

func (e *qrEnv) app(a acct, action, code string) *httptest.ResponseRecorder {
	return e.do(req{method: "POST", path: "/auth/qr/" + action, token: a.Token, org: a.Org,
		body: map[string]string{"code": code}, headers: map[string]string{"X-App-Platform": "ios"}})
}

func (e *qrEnv) code(label string, w *httptest.ResponseRecorder, status int, code string) {
	e.t.Helper()
	if w.Code != status || e.json(w)["code"] != code {
		e.t.Errorf("%s: %d %s, ждали %d %s", label, w.Code, w.Body.String(), status, code)
	}
}

func (e *qrEnv) row(q qrReq) (r models.QRLogin) {
	e.db.Where("id = ?", q.ID).Take(&r)
	return
}

func sessionOf(e *env, pushToken string) string {
	var d models.PushDevice
	e.db.Where("token = ?", pushToken).Take(&d)
	return d.SessionID
}

// QRL-01: QR → скан → «Войти» → сайт один раз получает вход; второй опрос — «expired». Код и секрет — только отпечатком.
func TestQRLoginHappyPath(t *testing.T) {
	e := newQREnv(t)
	o := e.owner("qr")
	e.db.Model(&models.User{}).Where("id = ?", o.UserID).Update("name", "Анна Петрова")
	phone := e.login(o)
	phoneTok, laptopTok := pushToken(), pushToken()
	e.expect("телефон", e.phone(phone, phoneTok), 200)
	e.expect("другое устройство", e.phone(o, laptopTok), 200)

	w := e.do(req{method: "POST", path: "/auth/qr", remote: e.remote, headers: map[string]string{"User-Agent": qrMacChrome}})
	e.expect("новый QR", w, 200)
	m := e.json(w)
	if m["expires_in"] != float64(60) || !strings.HasPrefix(fmt.Sprint(m["qr_url"]), "https://www.helperday.app/app/qr#") ||
		!regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(fmt.Sprint(m["id"])) || len(fmt.Sprint(m["poll_secret"])) < 32 {
		t.Fatalf("ответ: %v", m)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("ответ с секретом кэшируется")
	}
	url := fmt.Sprint(m["qr_url"])
	q := qrReq{ID: fmt.Sprint(m["id"]), Secret: fmt.Sprint(m["poll_secret"]), Code: url[strings.IndexByte(url, '#')+1:]}
	if len(q.Code) != 22 || strings.Contains(q.Code, q.ID) {
		t.Errorf("код: %q", q.Code)
	}
	r := e.row(q)
	if r.CodeHash != auth.HashToken(q.Code) || r.PollHash != auth.HashToken(q.Secret) || r.Browser != "Chrome" || r.OS != "macOS" || r.IP == "" {
		t.Errorf("строка: %+v", r)
	}
	var leaked int64
	e.db.Raw("SELECT count(*) FROM qr_logins t WHERE t::text LIKE ? OR t::text LIKE ?", "%"+q.Code+"%", "%"+q.Secret+"%").Scan(&leaked)
	if leaked != 0 {
		t.Error("код или секрет опроса лежат в базе как есть")
	}

	if p := e.poll(q); p["status"] != "pending" || p["expires_in"].(float64) < 55 {
		t.Errorf("ждёт: %v", p)
	}
	w = e.app(phone, "scan", q.Code)
	e.expect("скан", w, 200)
	s := e.json(w)
	if s["browser"] != "Chrome" || s["os"] != "macOS" || s["expires_in"].(float64) < 115 {
		t.Errorf("скан: %v", s)
	}
	if at, err := time.Parse(time.RFC3339, fmt.Sprint(s["created_at"])); err != nil || time.Since(at) > time.Minute {
		t.Errorf("created_at: %v %v", s["created_at"], err)
	}
	e.expect("повтор скана тем же человеком", e.app(phone, "scan", q.Code), 200)
	if p := e.poll(q); p["status"] != "scanned" || p["name"] != "Анна" || p["access"] != nil {
		t.Errorf("отсканирован: %v", p)
	}

	e.db.Where("status = ?", models.NotificationQueued).Delete(&models.Notification{}) // хвосты других тестов
	e.expect("Войти", e.app(phone, "approve", q.Code), 200)
	e.expect("повтор «Войти»", e.app(phone, "approve", q.Code), 200)
	var ns []models.Notification
	e.db.Where("user_id = ? AND kind = ?", o.UserID, notify.KindQRLogin).Find(&ns)
	if len(ns) != 1 || ns[0].SkipSession == "" || ns[0].SkipSession != sessionOf(e.env, phoneTok) || ns[0].OrganizationID != 0 {
		t.Fatalf("пуш о входе: %+v", ns)
	}
	sent := &recordSender{}
	(&notify.Worker{DB: e.db, Sender: sent}).SendDue()
	if len(sent.msgs) != 1 || sent.msgs[0].To != laptopTok || sent.msgs[0].Title != "Новый вход на сайте" || sent.msgs[0].Body != "Chrome на macOS" {
		t.Errorf("пуш: %+v", sent.msgs)
	}

	p := e.poll(q)
	if p["status"] != "approved" || p["access"] == nil || p["refresh"] == nil {
		t.Fatalf("вход: %v", p)
	}
	site := authAcct(e.env, p, o.Email, "")
	if site.UserID != o.UserID || site.Org != o.Org {
		t.Errorf("вход не тот: %+v", site)
	}
	e.expect("сайт вошёл", e.do(req{method: "GET", path: "/auth/me", token: site.Token}), 200)
	e.expect("обновление входа сайта", e.do(req{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh": site.Refresh}}), 200)
	if p := e.poll(q); p["status"] != "expired" || p["access"] != nil {
		t.Errorf("второй опрос: %v", p)
	}
	e.code("скан после входа", e.app(phone, "scan", q.Code), 409, "qr_used")
	e.code("отмена после входа", e.app(phone, "decline", q.Code), 409, "qr_used")

	var events []string
	e.db.Model(&models.AppEvent{}).Where("user_id = ? AND name LIKE 'qr_login_%'", o.UserID).Order("name").Pluck("name", &events)
	// qr_login_failed — «скан после входа» (used, ANL-34); отмена отказов не пишет.
	if strings.Join(events, " ") != "qr_login_approved qr_login_completed qr_login_failed qr_login_scanned" {
		t.Errorf("события: %v", events)
	}
}

// QRL-02: неверный секрет, чужой номер и номер не по шаблону — одинаковый 404, без подсказки, есть ли запрос.
func TestQRLoginPollSecret(t *testing.T) {
	e := newQREnv(t)
	q := e.create()
	var bodies []string
	for _, c := range []struct{ id, secret string }{
		{q.ID, "wrong"}, {q.ID, ""}, {q.ID, auth.HashToken(q.Secret)}, {strings.Repeat("0", 32), q.Secret}, {"not-an-id", q.Secret}, {"123", q.Secret},
	} {
		w := e.do(req{method: "GET", path: "/auth/qr/" + c.id, headers: map[string]string{"X-QR-Secret": c.secret}})
		e.code(c.id+" "+c.secret, w, 404, "qr_not_found")
		bodies = append(bodies, w.Body.String())
	}
	for _, b := range bodies[1:] {
		if b != bodies[0] {
			t.Errorf("ответы различаются: %s / %s", bodies[0], b)
		}
	}
	// Кто знает только код из QR (снял из-за спины), входа не получит: опрос — по номеру и секрету вкладки.
	e.code("код вместо номера", e.do(req{method: "GET", path: "/auth/qr/" + q.Code, headers: map[string]string{"X-QR-Secret": q.Secret}}), 404, "qr_not_found")
}

// QRL-03: сроки — QR 60 с, подтверждение 2 мин, забрать вход 60 с; потом запрос мёртв на каждом шаге.
func TestQRLoginExpiry(t *testing.T) {
	e := newQREnv(t)
	o := e.owner("qrexp")

	t.Run("QR не отсканировали", func(t *testing.T) {
		q := e.create()
		later(t, 61*time.Second)
		if p := e.poll(q); p["status"] != "expired" {
			t.Errorf("опрос: %v", p)
		}
		e.code("скан", e.app(o, "scan", q.Code), 410, "qr_expired")
		e.code("Войти", e.app(o, "approve", q.Code), 410, "qr_expired")
		e.code("отмена", e.app(o, "decline", q.Code), 410, "qr_expired")
	})
	t.Run("не подтвердили за 2 минуты", func(t *testing.T) {
		q := e.create()
		later(t, 50*time.Second)
		e.expect("скан почти в конце минуты", e.app(o, "scan", q.Code), 200)
		later(t, 50*time.Second+119*time.Second)
		if p := e.poll(q); p["status"] != "scanned" {
			t.Errorf("ещё ждём подтверждения: %v", p)
		}
		later(t, 50*time.Second+121*time.Second)
		if p := e.poll(q); p["status"] != "expired" {
			t.Errorf("опрос: %v", p)
		}
		e.code("скан", e.app(o, "scan", q.Code), 410, "qr_expired")
		e.code("Войти", e.app(o, "approve", q.Code), 410, "qr_expired")
	})
	t.Run("сайт не забрал вход за минуту", func(t *testing.T) {
		q := e.create()
		e.expect("скан", e.app(o, "scan", q.Code), 200)
		e.expect("Войти", e.app(o, "approve", q.Code), 200)
		later(t, 61*time.Second)
		if p := e.poll(q); p["status"] != "expired" || p["access"] != nil {
			t.Errorf("опрос: %v", p)
		}
	})
}

// QRL-04: отказ, чужой человек, сайт вместо приложения.
func TestQRLoginDeclineAndForeign(t *testing.T) {
	e := newQREnv(t)
	a, b := e.owner("qra"), e.owner("qrb")

	// Код со второго аккаунта гаснет: его видели двое, и сайт мог бы войти не в тот аккаунт.
	for _, action := range []string{"scan", "approve", "decline"} {
		q := e.create()
		e.expect("скан", e.app(a, "scan", q.Code), 200)
		e.code(action+" другим человеком", e.app(b, action, q.Code), 409, "qr_used")
		if p := e.poll(q); p["status"] != "expired" {
			t.Errorf("%s другим человеком — код жив: %v", action, p)
		}
		e.code("«Войти» после чужого "+action, e.app(a, "approve", q.Code), 409, "qr_used")
	}
	q := e.create()
	e.expect("скан", e.app(a, "scan", q.Code), 200)
	e.expect("Войти", e.app(a, "approve", q.Code), 200)
	e.code("скан подтверждённого другим человеком", e.app(b, "scan", q.Code), 409, "qr_used")
	if p := e.poll(q); p["status"] != "expired" || p["access"] != nil {
		t.Errorf("подтверждённый код после чужого скана: %v", p)
	}

	q = e.create()
	e.expect("скан", e.app(a, "scan", q.Code), 200)
	e.expect("отмена", e.app(a, "decline", q.Code), 200)
	e.expect("повтор отмены", e.app(a, "decline", q.Code), 200)
	var stages []string
	e.db.Model(&models.AppEvent{}).Where("user_id = ? AND name = 'qr_login_declined'", a.UserID).Pluck("props::json->>'stage'", &stages)
	if strings.Join(stages, " ") != "scanned" {
		t.Errorf("событие отказа: %v", stages)
	}
	if p := e.poll(q); p["status"] != "declined" {
		t.Errorf("опрос: %v", p)
	}
	e.code("Войти после отмены", e.app(a, "approve", q.Code), 409, "qr_used")
	e.code("скан после отмены", e.app(a, "scan", q.Code), 409, "qr_used")

	q = e.create()
	e.expect("отмена до скана", e.app(a, "decline", q.Code), 200)
	if p := e.poll(q); p["status"] != "declined" {
		t.Errorf("опрос: %v", p)
	}

	q = e.create()
	e.code("«Войти» без скана", e.app(a, "approve", q.Code), 404, "qr_invalid")
	e.expect("скан", e.app(a, "scan", q.Code), 200)
	e.expect("Войти", e.app(a, "approve", q.Code), 200)
	e.expect("передумал до того, как сайт забрал вход", e.app(a, "decline", q.Code), 200)
	if p := e.poll(q); p["status"] != "declined" || p["access"] != nil {
		t.Errorf("опрос: %v", p)
	}

	for _, code := range []string{"AAAAAAAAAAAAAAAAAAAAAA", "short", strings.Repeat("A", 23), ""} {
		e.code("неизвестный код "+code, e.app(a, "scan", code), 404, "qr_invalid")
		e.code("неизвестный код "+code, e.app(a, "decline", code), 404, "qr_invalid")
	}

	q = e.create()
	for _, platform := range []string{"web", "", "IOS-fake"} {
		for _, action := range []string{"scan", "approve", "decline"} {
			w := e.do(req{method: "POST", path: "/auth/qr/" + action, token: a.Token, body: map[string]string{"code": q.Code},
				headers: map[string]string{"X-App-Platform": platform}})
			e.code(action+" с платформой "+platform, w, 403, "qr_native_only")
		}
	}
	e.expect("Android можно", e.do(req{method: "POST", path: "/auth/qr/scan", token: a.Token, body: map[string]string{"code": q.Code},
		headers: map[string]string{"X-App-Platform": "android"}}), 200)
	e.expect("без входа", e.do(req{method: "POST", path: "/auth/qr/scan", body: map[string]string{"code": q.Code},
		headers: map[string]string{"X-App-Platform": "ios"}}), 401)
}

// QRL-05: не больше 10 входов по QR в час на аккаунт.
func TestQRLoginApprovalLimit(t *testing.T) {
	e := newQREnv(t)
	o := e.owner("qrlim")
	for i := 1; i <= 11; i++ {
		q := e.create()
		e.expect(fmt.Sprintf("скан %d", i), e.app(o, "scan", q.Code), 200)
		w := e.app(o, "approve", q.Code)
		if i <= 10 {
			e.expect(fmt.Sprintf("Войти %d", i), w, 200)
			continue
		}
		e.code("11-й за час", w, 429, "qr_too_many")
		if p := e.poll(q); p["status"] != "scanned" {
			t.Errorf("отказ по лимиту не тронул запрос: %v", p)
		}
	}
	// Час прошёл — снова можно.
	later(t, time.Hour+time.Minute)
	q := e.create()
	e.expect("скан через час", e.app(o, "scan", q.Code), 200)
	e.expect("Войти через час", e.app(o, "approve", q.Code), 200)
}

// QRL-06: аккаунт закрыли или телефон вышел между «Войти» и опросом сайта — входа нет.
func TestQRLoginRevokedBeforeCollect(t *testing.T) {
	e := newQREnv(t)

	t.Run("сменили пароль", func(t *testing.T) {
		o := e.owner("qrpw")
		phone := e.login(o)
		q := e.create()
		e.expect("скан", e.app(phone, "scan", q.Code), 200)
		e.expect("Войти", e.app(phone, "approve", q.Code), 200)
		e.expect("смена пароля на другом устройстве", e.do(req{method: "POST", path: "/auth/password", token: o.Token,
			body: map[string]string{"current_password": o.Password, "new_password": "new-pass-" + uniq()}}), 200)
		if p := e.poll(q); p["status"] != "expired" || p["access"] != nil {
			t.Errorf("опрос: %v", p)
		}
		if e.row(q).Status != models.QRExpired {
			t.Error("запрос не сгорел")
		}
	})
	t.Run("телефон вышел", func(t *testing.T) {
		o := e.owner("qrout")
		phone := e.login(o)
		q := e.create()
		e.expect("скан", e.app(phone, "scan", q.Code), 200)
		e.expect("Войти", e.app(phone, "approve", q.Code), 200)
		e.expect("выход телефона", e.do(req{method: "POST", path: "/auth/logout", body: map[string]string{"refresh": phone.Refresh}}), 204)
		if p := e.poll(q); p["status"] != "expired" || p["access"] != nil {
			t.Errorf("опрос: %v", p)
		}
		q = e.create()
		e.expect("скан токеном доступа вышедшего телефона", e.app(phone, "scan", q.Code), 200)
		e.code("«Войти» вышедшим телефоном", e.app(phone, "approve", q.Code), 401, "session_ended")
	})
	t.Run("удалили аккаунт", func(t *testing.T) {
		o := e.owner("qrdel")
		phone := e.login(o)
		q := e.create()
		e.expect("скан", e.app(phone, "scan", q.Code), 200)
		e.expect("Войти", e.app(phone, "approve", q.Code), 200)
		var n int64
		e.db.Model(&models.QRLogin{}).Where("user_id = ?", o.UserID).Count(&n)
		if err := e.db.Transaction(func(tx *gorm.DB) error { return handlers.DeleteAccount(tx, o.UserID) }); err != nil {
			t.Fatal(err)
		}
		e.code("запроса больше нет", e.do(req{method: "GET", path: "/auth/qr/" + q.ID, headers: map[string]string{"X-QR-Secret": q.Secret}}), 404, "qr_not_found")
		if n == 0 {
			t.Error("проверять нечего")
		}
	})
}

// QRL-01: два опроса сразу после «Войти» — вход получает ровно один.
func TestQRLoginCollectOnce(t *testing.T) {
	e := newQREnv(t)
	o := e.owner("qronce")
	q := e.create()
	e.expect("скан", e.app(o, "scan", q.Code), 200)
	e.expect("Войти", e.app(o, "approve", q.Code), 200)
	var mu sync.Mutex
	got := 0
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hr := httptest.NewRequest("GET", "/auth/qr/"+q.ID, nil)
			hr.Header.Set("X-QR-Secret", q.Secret)
			w := httptest.NewRecorder()
			e.r.ServeHTTP(w, hr)
			if strings.Contains(w.Body.String(), `"access"`) {
				mu.Lock()
				got++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	var sessions int64
	e.db.Model(&models.RefreshToken{}).Where("user_id = ?", o.UserID).Distinct("session_id").Count(&sessions)
	if got != 1 || sessions != 2 { // регистрация + сайт
		t.Errorf("входов выдано %d, входов в базе %d", got, sessions)
	}
}

// QRL-09: способ выключен (так на проде по умолчанию) — кнопки нет, точки отвечают как другие выключенные способы.
func TestQRLoginDisabled(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("qroff")
	t.Setenv("QR_LOGIN_ENABLED", "")
	if m := e.json(e.do(req{method: "GET", path: "/auth/providers"})); m["qr"] != false {
		t.Errorf("providers: %v", m)
	}
	for _, r := range []req{
		{method: "POST", path: "/auth/qr"},
		{method: "GET", path: "/auth/qr/" + strings.Repeat("a", 32), headers: map[string]string{"X-QR-Secret": "x"}},
		{method: "POST", path: "/auth/qr/scan", token: o.Token, body: map[string]string{"code": "x"}, headers: map[string]string{"X-App-Platform": "ios"}},
		{method: "POST", path: "/auth/qr/approve", token: o.Token, body: map[string]string{"code": "x"}, headers: map[string]string{"X-App-Platform": "ios"}},
		{method: "POST", path: "/auth/qr/decline", token: o.Token, body: map[string]string{"code": "x"}, headers: map[string]string{"X-App-Platform": "ios"}},
	} {
		w := e.do(r)
		if w.Code != 404 || e.json(w)["code"] != "method_disabled" {
			t.Errorf("%s %s: %d %s", r.method, r.path, w.Code, w.Body.String())
		}
	}
	t.Setenv("QR_LOGIN_ENABLED", "1")
	if m := e.json(e.do(req{method: "GET", path: "/auth/providers"})); m["qr"] != true {
		t.Errorf("providers: %v", m)
	}
	// Сайт шлёт секрет опроса заголовком: CORS его пропускает.
	w := e.do(req{method: "OPTIONS", path: "/auth/qr/" + strings.Repeat("a", 32), headers: map[string]string{"Origin": "http://localhost:8081",
		"Access-Control-Request-Method": "GET", "Access-Control-Request-Headers": "x-qr-secret"}})
	if !strings.Contains(strings.ToLower(w.Header().Get("Access-Control-Allow-Headers")), "x-qr-secret") {
		t.Errorf("CORS: %d %v", w.Code, w.Header())
	}
}
