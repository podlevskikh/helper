package notify

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"podlevskikh/awesomeProject/internal/models"
)

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := decodeKey(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// WEBPUSH-04: шифрование побайтно совпадает с примером из RFC 8291 (приложение A).
func TestWebPushEncryptRFC8291(t *testing.T) {
	server, err := ecdh.P256().NewPrivateKey(mustB64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	client, auth, err := subscriptionKeys("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4", "BTBZMqHH6r4Tts7J_aSIgg")
	if err != nil {
		t.Fatal(err)
	}
	got, err := encryptWeb([]byte("When I grow up, I want to be a watermelon"), client, auth, server, mustB64(t, "DGv6ra1nlYgDCS1FRnbzlw"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if b64.EncodeToString(got) != want {
		t.Errorf("шифротекст не как в RFC:\n%s\n%s", b64.EncodeToString(got), want)
	}
}

// WEBPUSH-05: сервер шлёт только в службы браузеров (адрес присылает клиент — SSRF).
func TestWebPushAllowedHosts(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://fcm.googleapis.com/fcm/send/abc":                  true,
		"https://updates.push.services.mozilla.com/wpush/v2/x":     true,
		"https://web.push.apple.com/QAbc":                          true,
		"https://db5p.notify.windows.com/w/?token=x":               true,
		"https://fcm.googleapis.com:443/fcm/send/abc":              true,
		"http://fcm.googleapis.com/fcm/send/abc":                   false,
		"https://fcm.googleapis.com:8443/x":                        false,
		"https://user@fcm.googleapis.com/x":                        false,
		"https://fcm.googleapis.com.evil.test/x":                   false,
		"https://evil.test/fcm.googleapis.com":                     false,
		"https://evilpush.apple.com/x":                             false,
		"https://nosuch.push.services.mozilla.com/x":               false,
		"https://a.b.notify.windows.com/x":                         false,
		"https://localhost/x":                                      false,
		"https://127.0.0.1/x":                                      false,
		"https://169.254.169.254/latest/meta-data":                 false,
		"https://postgres.railway.internal/":                       false,
		"file:///etc/passwd":                                       false,
		"https://fcm.googleapis.com%2f@evil.test/x":                false,
		"https://push.services.mozilla.com/without-subdomain-host": false,
	} {
		u, err := url.Parse(raw)
		if got := err == nil && allowedPushService(u); got != want {
			t.Errorf("%s: %v, ждали %v", raw, got, want)
		}
	}
}

// browser — подписка и расшифровка на стороне браузера.
type browser struct {
	key  *ecdh.PrivateKey
	auth []byte
}

func newBrowser(t *testing.T) browser {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a := make([]byte, 16)
	_, _ = rand.Read(a)
	return browser{k, a}
}

func (b browser) device(endpoint string) models.PushDevice {
	return models.PushDevice{Platform: PlatformWeb, Endpoint: endpoint, P256dh: b64.EncodeToString(b.key.PublicKey().Bytes()), Auth: b64.EncodeToString(b.auth)}
}

func (b browser) decrypt(t *testing.T, body []byte) []byte {
	t.Helper()
	salt, idlen := body[:16], int(body[20])
	serverPub, data := body[21:21+idlen], body[21+idlen:]
	pub, err := ecdh.P256().NewPublicKey(serverPub)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := b.key.ECDH(pub)
	ikm, _ := hkdf.Key(sha256.New, shared, b.auth, "WebPush: info\x00"+string(b.key.PublicKey().Bytes())+string(serverPub), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, data, nil)
	if err != nil {
		t.Fatal(err)
	}
	return plain[:len(plain)-1]
}

func testWebPush(t *testing.T, srv *httptest.Server) *WebPush {
	t.Helper()
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	p, err := NewWebPush(b64.EncodeToString(k.Bytes()), "")
	if err != nil {
		t.Fatal(err)
	}
	if srv != nil {
		check := p.HTTP.CheckRedirect
		p.HTTP = srv.Client()
		p.HTTP.CheckRedirect = check
		p.Allowed = func(u *url.URL) bool { return u.Scheme == "https" }
	}
	return p
}

// WEBPUSH-04: сообщение доходит зашифрованным, с подписью VAPID на адрес службы; коды служб понятны.
func TestWebPushSend(t *testing.T) {
	b := newBrowser(t)
	status := http.StatusCreated
	var got []byte
	var head http.Header
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stolen" {
			t.Error("сервер пошёл по перенаправлению")
		}
		got, _ = io.ReadAll(r.Body)
		head = r.Header
		if status == http.StatusFound {
			w.Header().Set("Location", "/stolen")
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	p := testWebPush(t, srv)
	d := b.device(srv.URL + "/wpush/secret-part")
	m := Message{Title: "Мария: новая задача", Body: strings.Repeat("д", 900), Priority: "high", CollapseID: "g1", Tag: "g1",
		Data: map[string]any{"kind": "task_new", "url": "/task/5", "notification_id": 7}}

	if res, err := p.SendWeb(d, m); res != WebSent || err != nil {
		t.Fatalf("%v %v", res, err)
	}
	var payload struct {
		Title, Body, Tag string
		Data             map[string]any
	}
	if err := json.Unmarshal(b.decrypt(t, got), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Title != m.Title || payload.Tag != "g1" || payload.Data["url"] != "/task/5" || len([]rune(payload.Body)) != 400 {
		t.Errorf("payload = %+v", payload)
	}
	if head.Get("Content-Encoding") != "aes128gcm" || head.Get("Urgency") != "high" || head.Get("TTL") != "43200" || len(head.Get("Topic")) != 32 {
		t.Errorf("заголовки: %v", head)
	}
	authz, ok := strings.CutPrefix(head.Get("Authorization"), "vapid t=")
	tok, key, _ := strings.Cut(authz, ", k=")
	if !ok || key != p.PublicKey() {
		t.Fatalf("Authorization: %q", head.Get("Authorization"))
	}
	claims := jwt.MapClaims{}
	if _, err := jwt.ParseWithClaims(tok, claims, func(*jwt.Token) (any, error) { return &p.key.PublicKey, nil }, jwt.WithValidMethods([]string{"ES256"})); err != nil {
		t.Fatal(err)
	}
	if claims["aud"] != srv.URL || !strings.HasPrefix(claims["sub"].(string), "mailto:") {
		t.Errorf("claims = %v", claims)
	}

	for code, want := range map[int]WebResult{404: WebGone, 410: WebGone, 429: WebRetry, 503: WebRetry, 400: WebFailed, 403: WebFailed, 302: WebFailed} {
		status = code
		res, err := p.SendWeb(d, m)
		if res != want || err == nil || strings.Contains(err.Error(), "secret-part") {
			t.Errorf("HTTP %d: %v %v", code, res, err)
		}
	}
	srv.Close() // сети нет: повторим; адрес подписки в журнал не попадает
	if res, err := p.SendWeb(d, m); res != WebRetry || err == nil || strings.Contains(err.Error(), "secret-part") {
		t.Errorf("без сети: %v %v", res, err)
	}
	p.Allowed = allowedPushService
	if res, _ := p.SendWeb(d, m); res != WebGone {
		t.Errorf("чужой адрес из базы: %v", res)
	}
}

// WEBPUSH-01: ключа нет или он кривой — web push выключен, сервер работает.
func TestWebPushFromEnv(t *testing.T) {
	for _, v := range []string{"", "  ", "nope", b64.EncodeToString(make([]byte, 32)), b64.EncodeToString(make([]byte, 31))} {
		t.Setenv(WebPushKeyEnv, v)
		p := WebPushFromEnv()
		if p != nil || p.PublicKey() != "" {
			t.Errorf("%q: включён", v)
		}
	}
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	t.Setenv(WebPushKeyEnv, b64.EncodeToString(k.Bytes())+"=")
	if p := WebPushFromEnv(); p == nil || p.PublicKey() != b64.EncodeToString(k.PublicKey().Bytes()) {
		t.Error("правильный ключ не принят")
	}
}

func TestWebPushCheck(t *testing.T) {
	p := testWebPush(t, nil)
	b := newBrowser(t)
	var s WebSubscription
	s.Endpoint = "https://fcm.googleapis.com/fcm/send/x"
	s.Keys.P256dh, s.Keys.Auth = b64.EncodeToString(b.key.PublicKey().Bytes()), b64.EncodeToString(b.auth)
	if err := p.Check(&s); err != nil {
		t.Fatal(err)
	}
	// Набивка переводами строк декодируется, но в базу не попадает.
	padded := s
	padded.Keys.Auth = s.Keys.Auth[:4] + strings.Repeat("\n", 5000) + s.Keys.Auth[4:]
	if err := p.Check(&padded); err != nil || padded.Keys.Auth != s.Keys.Auth {
		t.Errorf("ключ не приведён: %v %d", err, len(padded.Keys.Auth))
	}
	for name, bad := range map[string]func(*WebSubscription){
		"адрес":  func(s *WebSubscription) { s.Endpoint = "https://evil.test/x" },
		"длина":  func(s *WebSubscription) { s.Endpoint += strings.Repeat("x", 1100) },
		"p256dh": func(s *WebSubscription) { s.Keys.P256dh = "AAAA" },
		"auth":   func(s *WebSubscription) { s.Keys.Auth = "AAAA" },
		"точка":  func(s *WebSubscription) { s.Keys.P256dh = b64.EncodeToString(make([]byte, 65)) },
	} {
		x := s
		bad(&x)
		if p.Check(&x) == nil {
			t.Errorf("%s: принято", name)
		}
	}
}

type stubWeb func(d models.PushDevice) (WebResult, error)

func (f stubWeb) SendWeb(d models.PushDevice, _ Message) (WebResult, error) { return f(d) }

// WEBPUSH-06: что считается доставленным, когда у человека и телефон, и браузеры.
func TestSendWebOutcome(t *testing.T) {
	n := []models.Notification{{ID: 1}}
	web := func(ids ...uint) (out []outgoing) {
		for _, id := range ids {
			out = append(out, outgoing{notifs: n, device: models.PushDevice{ID: id, Platform: PlatformWeb}})
		}
		return
	}
	type outcome struct{ ok, failed bool }
	cases := []struct {
		name       string
		web        []outgoing
		phoneOK    bool
		phoneErr   string
		unanswered bool
		results    map[uint]WebResult
		want       outcome
	}{
		{"браузер получил", web(1), false, "", false, map[uint]WebResult{1: WebSent}, outcome{true, false}},
		{"служба занята — ждём", web(1), false, "", false, map[uint]WebResult{1: WebRetry}, outcome{false, false}},
		{"телефон отвязан, служба занята — ждём", web(1), false, "DeviceNotRegistered", false, map[uint]WebResult{1: WebRetry}, outcome{false, false}},
		{"телефон ответил отказом, служба занята — не повторяем", web(1), false, "InvalidCredentials", false, map[uint]WebResult{1: WebRetry}, outcome{false, true}},
		{"телефон получил, служба занята — не повторяем", web(1), true, "", false, map[uint]WebResult{1: WebRetry}, outcome{true, false}},
		{"наш ключ не подошёл", web(1), false, "", false, map[uint]WebResult{1: WebFailed}, outcome{false, true}},
		{"один погас, другой получил", web(2, 3), false, "", false, map[uint]WebResult{2: WebGone, 3: WebSent}, outcome{true, true}},
		{"Expo не ответил — браузер ждёт телефон", web(1), false, "", true, map[uint]WebResult{1: WebSent}, outcome{false, false}},
	}
	for _, c := range cases {
		w := &Worker{Web: stubWeb(func(d models.PushDevice) (WebResult, error) {
			if r := c.results[d.ID]; r != WebSent {
				return r, errors.New("x")
			}
			return WebSent, nil
		})}
		ok, failed, un := map[uint]bool{}, map[uint]string{}, map[uint]bool{}
		if c.phoneOK {
			ok[1] = true
		}
		if c.phoneErr != "" {
			failed[1] = c.phoneErr
		}
		un[1] = c.unanswered
		w.sendWeb(c.web, ok, failed, un)
		if _, f := failed[1]; ok[1] != c.want.ok || f != c.want.failed {
			t.Errorf("%s: ok=%v failed=%v", c.name, ok[1], failed)
		}
	}
}

// WEBPUSH-06: служба не отвечает — попыток мало, устройство в одном проходе не долбим, паника сервер не роняет.
func TestWebRetryIsBounded(t *testing.T) {
	calls := 0
	w := &Worker{Web: stubWeb(func(models.PushDevice) (WebResult, error) {
		calls++
		return WebRetry, errors.New("busy")
	})}
	dev := models.PushDevice{ID: 9, Platform: PlatformWeb}
	var out []outgoing
	for id := uint(1); id <= 50; id++ {
		out = append(out, outgoing{notifs: []models.Notification{{ID: id}}, device: dev})
	}
	for try := 1; try <= webMaxTries; try++ {
		failed := map[uint]string{}
		w.sendWeb(out, map[uint]bool{}, failed, map[uint]bool{})
		if calls != try {
			t.Fatalf("проход %d: запросов %d", try, calls)
		}
		if want := try == webMaxTries; (len(failed) == 50) != want {
			t.Fatalf("проход %d: failed %d", try, len(failed))
		}
	}
	if len(w.webTries) != 0 {
		t.Errorf("счётчики остались: %v", w.webTries)
	}
	w.Web = stubWeb(func(models.PushDevice) (WebResult, error) { panic("x") })
	failed := map[uint]string{}
	w.sendWeb(out[:1], map[uint]bool{}, failed, map[uint]bool{})
	if failed[1] == "" {
		t.Error("паника не стала отказом")
	}
}
