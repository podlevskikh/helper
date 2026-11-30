package server

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/scheduler"
)

func p256(t *testing.T) *ecdh.PrivateKey {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// webEnv — тот же роутер с включённым web push.
func webEnv(t *testing.T) *env {
	e := newEnv(t, 100)
	wp, err := notify.NewWebPush(base64.RawURLEncoding.EncodeToString(p256(t).Bytes()), "")
	if err != nil {
		t.Fatal(err)
	}
	e.r = NewRouter(Deps{DB: e.db, Sched: scheduler.NewScheduler(e.db), WebPush: wp})
	return e
}

func subscription(t *testing.T, endpoint string) map[string]any {
	return map[string]any{"platform": "web", "locale": "ru", "subscription": map[string]any{
		"endpoint": endpoint, "expirationTime": nil,
		"keys": map[string]any{
			"p256dh": base64.RawURLEncoding.EncodeToString(p256(t).PublicKey().Bytes()),
			"auth":   base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
		}}}
}

func fcm() string { return "https://fcm.googleapis.com/fcm/send/" + uniq() }

func (e *env) webDevices(userID uint) (list []models.PushDevice) {
	e.db.Where("user_id = ? AND platform = ?", userID, notify.PlatformWeb).Order("id").Find(&list)
	return
}

// WEBPUSH-01: без ключа VAPID всё как раньше.
func TestWebPushOff(t *testing.T) {
	e := newEnv(t, 100)
	o := e.owner("wpoff")
	w := e.do(req{method: "GET", path: "/me/web-push", token: o.Token})
	e.expect("ключ", w, 200)
	if e.json(w)["public_key"] != "" {
		t.Errorf("ключ есть: %s", w.Body)
	}
	w = e.do(req{method: "POST", path: "/me/devices", token: o.Token, body: subscription(t, fcm())})
	e.expect("подписка без ключа", w, 400)
	if e.json(w)["code"] != "web_push_off" || len(e.webDevices(o.UserID)) != 0 {
		t.Errorf("%s", w.Body)
	}
	// Ключ убрали, а строка браузера осталась: устройством она не считается, отправщик её не трогает.
	e.db.Create(&models.PushDevice{UserID: o.UserID, Token: "web:" + uniq(), Platform: "web", Endpoint: fcm(), LastSeenAt: time.Now(), DisabledAt: ptrNow()})
	w = e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/notification-prefs", o.Org), token: o.Token, org: o.Org})
	if e.json(w)["devices"] != float64(0) {
		t.Errorf("devices: %s", w.Body)
	}
	sent := &recordSender{}
	e.drain(&notify.Worker{DB: e.db, Sender: sent}, o)
	if n := e.lastNotification(o); n.Status != models.NotificationSkipped || n.Error != "no devices" || len(sent.msgs) != 0 {
		t.Errorf("%+v", n)
	}
	// Телефон регистрируется прежним способом.
	w = e.do(req{method: "POST", path: "/me/devices", token: o.Token, body: map[string]any{"token": "ExponentPushToken[" + uniq() + "]", "platform": "ios"}})
	e.expect("телефон", w, 200)
	w = e.do(req{method: "POST", path: "/me/devices", token: o.Token, body: map[string]any{"token": "ExponentPushToken[" + uniq() + "]", "platform": "web"}})
	e.expect("web без подписки", w, 400)
}

// WEBPUSH-02: подписка — одна строка, чужой её не перехватит, выход её стирает.
func TestWebPushDevice(t *testing.T) {
	e := webEnv(t)
	a, b := e.owner("wpa"), e.owner("wpb")
	if k, _ := e.json(e.do(req{method: "GET", path: "/me/web-push", token: a.Token}))["public_key"].(string); len(k) != 87 {
		t.Fatalf("ключ %q", k)
	}
	e.expect("ключ без входа", e.do(req{method: "GET", path: "/me/web-push"}), 401)

	ep := fcm()
	w := e.do(req{method: "POST", path: "/me/devices", token: a.Token, body: subscription(t, ep)})
	e.expect("подписка", w, 200)
	token, _ := e.json(w)["token"].(string)
	if token != notify.WebToken(ep) || strings.ContainsAny(token, "/?") {
		t.Fatalf("token %q", token)
	}
	e.expect("повтор", e.do(req{method: "POST", path: "/me/devices", token: a.Token, body: subscription(t, ep)}), 200)
	if ds := e.webDevices(a.UserID); len(ds) != 1 || ds[0].Endpoint != ep || ds[0].P256dh == "" {
		t.Fatalf("%+v", ds)
	}
	w = e.do(req{method: "POST", path: "/me/devices", token: b.Token, body: subscription(t, ep)})
	e.expect("чужая подписка", w, 409)
	e.expect("чужой не отвяжет", e.do(req{method: "DELETE", path: "/me/devices/" + token, token: b.Token}), 200)
	if len(e.webDevices(a.UserID)) != 1 {
		t.Error("чужой отвязал браузер")
	}
	e.expect("выход", e.do(req{method: "DELETE", path: "/me/devices/" + token, token: a.Token}), 200)
	if len(e.webDevices(a.UserID)) != 0 {
		t.Error("после выхода браузер остался")
	}

	// WEBPUSH-05: сервер не пишет на произвольные адреса.
	for _, bad := range []string{"", "http://fcm.googleapis.com/x", "https://127.0.0.1/x", "https://postgres.railway.internal/", "https://evil.test/x"} {
		e.expect("адрес "+bad, e.do(req{method: "POST", path: "/me/devices", token: a.Token, body: subscription(t, bad)}), 400)
	}
	// Забытые браузеры вытесняются.
	for range notify.MaxWebDevices + 3 {
		e.expect("браузер", e.do(req{method: "POST", path: "/me/devices", token: a.Token, body: subscription(t, fcm())}), 200)
	}
	if n := len(e.webDevices(a.UserID)); n != notify.MaxWebDevices {
		t.Errorf("строк %d", n)
	}
	// Удаление аккаунта стирает подписки.
	e.expect("удаление", e.do(req{method: "DELETE", path: "/auth/me", token: a.Token, body: map[string]any{"password": a.Password}}), 204)
	if len(e.webDevices(a.UserID)) != 0 {
		t.Error("после удаления аккаунта остались подписки")
	}
}

type recordSender struct{ msgs []notify.Message }

func (r *recordSender) Send(m []notify.Message) ([]notify.Ticket, error) {
	r.msgs = append(r.msgs, m...)
	out := make([]notify.Ticket, len(m))
	for i := range out {
		out[i].Status = "ok"
	}
	return out, nil
}
func (r *recordSender) Receipts([]string) (map[string]notify.Receipt, error) { return nil, nil }

type recordWeb struct {
	mu   sync.Mutex // отправщик зовёт SendWeb из нескольких потоков
	res  map[string]notify.WebResult
	seen []string
	msg  notify.Message
}

func (r *recordWeb) SendWeb(d models.PushDevice, m notify.Message) (notify.WebResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, d.Endpoint)
	r.msg = m
	if res := r.res[d.Endpoint]; res != notify.WebSent {
		return res, errors.New("test")
	}
	return notify.WebSent, nil
}

// drain ставит пробное уведомление (тихие часы его не задерживают) и прогоняет отправку.
func (e *env) drain(w *notify.Worker, a acct) {
	e.db.Where("status = ?", models.NotificationQueued).Delete(&models.Notification{}) // хвосты других тестов
	notify.Enqueue(e.db, notify.Item{OrgID: a.Org, UserID: a.UserID, Kind: notify.KindTest, URL: "/today"})
	w.SendDue()
}

func (e *env) lastNotification(a acct) (n models.Notification) {
	e.db.Where("user_id = ?", a.UserID).Order("id DESC").First(&n)
	return
}

// WEBPUSH-06: очередь отправляет и на телефон, и в браузер; погасшая подписка выключается, при занятой службе
// уведомление ждёт.
func TestWebPushDelivery(t *testing.T) {
	e := webEnv(t)
	o := e.owner("wpsend")
	live, gone := fcm(), fcm()
	for _, ep := range []string{live, gone} {
		e.expect("подписка", e.do(req{method: "POST", path: "/me/devices", token: o.Token, body: subscription(t, ep)}), 200)
	}
	phone := "ExponentPushToken[" + uniq() + "]"
	e.expect("телефон", e.do(req{method: "POST", path: "/me/devices", token: o.Token, body: map[string]any{"token": phone, "platform": "ios"}}), 200)

	expo, web := &recordSender{}, &recordWeb{res: map[string]notify.WebResult{gone: notify.WebGone}}
	w := &notify.Worker{DB: e.db, Sender: expo, Web: web}
	e.drain(w, o)
	if len(expo.msgs) != 1 || expo.msgs[0].To != phone {
		t.Errorf("Expo получил %+v", expo.msgs)
	}
	if len(web.seen) != 2 || web.msg.Data["url"] != "/today" {
		t.Errorf("браузеры: %v %+v", web.seen, web.msg)
	}
	if n := e.lastNotification(o); n.Status != models.NotificationSent {
		t.Errorf("%+v", n)
	}
	if ds := e.webDevices(o.UserID); len(ds) != 1 || ds[0].Endpoint != live {
		t.Errorf("погасшая подписка не удалена: %+v", ds)
	}
	w2 := e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/notification-prefs", o.Org), token: o.Token, org: o.Org})
	if e.json(w2)["devices"] != float64(2) {
		t.Errorf("devices: %s", w2.Body)
	}
	// Откат на прежнюю версию сервера: она шлёт в Expo всё с пустым disabled_at — браузеров там быть не должно.
	var old int64
	e.db.Model(&models.PushDevice{}).Where("user_id = ? AND disabled_at IS NULL AND platform = 'web'", o.UserID).Count(&old)
	if old != 0 {
		t.Error("прежняя версия отправила бы подписку браузера в Expo")
	}

	// Только браузер, служба занята: ждём; очередь не пуста и не отмечена отправленной.
	e.db.Where("token = ?", phone).Delete(&models.PushDevice{})
	web.res = map[string]notify.WebResult{live: notify.WebRetry}
	e.drain(w, o)
	n := e.lastNotification(o)
	if n.Status != models.NotificationQueued || time.Until(n.ScheduledFor) < 20*time.Second {
		t.Errorf("не отложено: %+v", n) // отложенное не занимает очередь и не задерживает другие дома
	}

	// Смена пароля завершает остальные входы — их браузеры отвязаны; устройство этого входа остаётся (NOTIF-20).
	e.expect("браузер другого входа", e.do(req{method: "POST", path: "/me/devices", token: e.login(o).Token, body: subscription(t, fcm())}), 200)
	e.expect("телефон", e.do(req{method: "POST", path: "/me/devices", token: o.Token, body: map[string]any{"token": phone, "platform": "ios"}}), 200)
	e.expect("пароль", e.do(req{method: "POST", path: "/auth/password", token: o.Token, body: map[string]any{"current_password": o.Password, "new_password": "new-pass-12345"}}), 200)
	var phones int64
	e.db.Model(&models.PushDevice{}).Where("user_id = ? AND token = ?", o.UserID, phone).Count(&phones)
	if len(e.webDevices(o.UserID)) != 1 || phones != 1 {
		t.Errorf("после смены пароля: браузеров %d, телефонов %d", len(e.webDevices(o.UserID)), phones)
	}
}

func ptrNow() *time.Time { now := time.Now(); return &now }
