package costwatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/photostore"
)

// Тестовые значения — не настоящие токены и адреса.
const (
	botToken     = "123456:TEST-bot-token-not-real"
	railwayToken = "test-railway-token-not-real"
	projectID    = "proj-test"
	serviceID    = "svc-test"
)

// fakeRailway — API Railway: проект → workspace → currentUsage (или измерения, если currentUsage = nil).
type fakeRailway struct {
	mu           sync.Mutex
	srv          *httptest.Server
	currentUsage *float64
	usage        map[string]float64
	fail         bool
	auth         []string
	queries      []string
}

func newFakeRailway(t *testing.T) *fakeRailway {
	f := &fakeRailway{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.queries = append(f.queries, req.Query)
		if f.fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		switch {
		case strings.Contains(req.Query, "project(id:"):
			if req.Variables["id"] != projectID {
				_, _ = w.Write([]byte(`{"data":{"project":null},"errors":[{"message":"Project not found"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"project":{"workspaceId":"ws-test"}}}`))
		case strings.Contains(req.Query, "workspace(workspaceId:"):
			cu := "null"
			if f.currentUsage != nil {
				b, _ := json.Marshal(*f.currentUsage)
				cu = string(b)
			}
			_, _ = w.Write([]byte(`{"data":{"workspace":{"customer":{"currentUsage":` + cu +
				`,"billingPeriod":{"start":"2026-12-01T00:00:00Z","end":"2027-01-01T00:00:00Z"}}}}}`))
		case strings.Contains(req.Query, "usage("):
			var rows []map[string]any
			for m, v := range f.usage {
				rows = append(rows, map[string]any{"measurement": m, "value": v})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"usage": rows}})
		default:
			http.Error(w, "unknown query", http.StatusBadRequest)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRailway) setSpend(v float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.currentUsage = &v
}

func (f *fakeRailway) setFail(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = v
}

// fakeTelegram — Bot API: запоминает отправленные сообщения.
type fakeTelegram struct {
	mu    sync.Mutex
	srv   *httptest.Server
	paths []string
	msgs  []map[string]any
	code  int
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	f := &fakeTelegram{code: http.StatusOK}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		f.paths = append(f.paths, r.URL.Path)
		if f.code != http.StatusOK {
			w.WriteHeader(f.code)
			_, _ = w.Write([]byte(`{"ok":false,"description":"Unauthorized"}`))
			return
		}
		f.msgs = append(f.msgs, m)
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTelegram) texts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.msgs {
		s, _ := m["text"].(string)
		out = append(out, s)
	}
	return out
}

// mailbox — письма вместо почты сервера.
type mailbox struct {
	mu   sync.Mutex
	msgs []mail.Message
	err  error
}

func (b *mailbox) send(m mail.Message) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	b.msgs = append(b.msgs, m)
	return nil
}

func (b *mailbox) all() []mail.Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]mail.Message(nil), b.msgs...)
}

// clock — время, которое двигает тест.
type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func dbSize(n int64) func(context.Context) (int64, error) {
	return func(context.Context) (int64, error) { return n, nil }
}

func baseConfig() Config {
	return Config{
		TelegramToken: botToken, ChatIDs: []string{"111", "222"},
		RailwayToken: railwayToken, ProjectID: projectID, ServiceID: serviceID,
		SpendUSD: 10, BucketGB: 20, DBGB: 2,
	}
}

func newWatcher(cfg Config, rw *fakeRailway, tg *fakeTelegram, mb *mailbox, bucket photostore.Store, db func(context.Context) (int64, error), c *clock) *Watcher {
	w := New(cfg, bucket, db)
	if rw != nil {
		w.RailwayURL = rw.srv.URL
	}
	if tg != nil {
		w.TelegramURL = tg.srv.URL
	}
	w.Mail = mb.send
	w.Now = c.now
	return w
}

// captureLog — журнал теста в буфер.
func captureLog(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	old, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old); log.SetFlags(oldFlags) })
	return &buf
}

const killSwitch = "Выключить фото: Railway → проект → сервис helper → Variables → New Variable PHOTOS_OFF = 1 → Deploy (≈1 мин). Включить обратно — удалить PHOTOS_OFF."

// COST-01: расход Railway выше порога — тревога в каждый чат Telegram и тот же текст письмом на каждый адрес:
// что выше порога, числа, ссылка на проект, выключатель фото по шагам и прямая ссылка на Variables сервиса.
func TestAlertOverSpend(t *testing.T) {
	captureLog(t)
	rw, tg, mb, c := newFakeRailway(t), newFakeTelegram(t), &mailbox{}, &clock{t: time.Now()}
	rw.setSpend(12.345)
	cfg := baseConfig()
	cfg.EmailTo = []string{"alerts-a@example.com", "alerts-b@example.com"}
	w := newWatcher(cfg, rw, tg, mb, nil, dbSize(100<<20), c)

	w.Check(context.Background())

	texts := tg.texts()
	if len(texts) != 2 {
		t.Fatalf("сообщений в Telegram %d, ждём 2 (два чата)", len(texts))
	}
	for i, chat := range []string{"111", "222"} {
		if tg.msgs[i]["chat_id"] != chat {
			t.Errorf("чат %d: %v", i, tg.msgs[i]["chat_id"])
		}
		if tg.paths[i] != "/bot"+botToken+"/sendMessage" {
			t.Errorf("путь запроса: %s", tg.paths[i])
		}
	}
	text := texts[0]
	for _, want := range []string{
		"ВЫШЕ ПОРОГА — Railway за текущий период: $12.35 (порог $10)",
		"База: 0.10 ГБ (порог 2 ГБ)",
		"https://railway.com/project/" + projectID + "\n",
		killSwitch,
		"https://railway.com/project/" + projectID + "/service/" + serviceID + "/variables",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("в тексте нет %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Бакет") {
		t.Errorf("фото выключены — строки о бакете быть не должно:\n%s", text)
	}
	if rw.auth[0] != "Bearer "+railwayToken {
		t.Errorf("Authorization к Railway: %q", rw.auth[0])
	}

	mails := mb.all()
	if len(mails) != 2 || mails[0].To != "alerts-a@example.com" || mails[1].To != "alerts-b@example.com" {
		t.Fatalf("письма: %+v", mails)
	}
	if mails[0].Text != text || mails[0].Subject != alertSubject {
		t.Errorf("письмо — не тот же текст, что в Telegram:\n%s\n---\n%s", mails[0].Text, text)
	}
	if !strings.Contains(mails[0].Text, killSwitch) {
		t.Errorf("в письме нет выключателя фото")
	}
}

// COST-02: пока выше порога — тревога каждый час, не чаще; ниже порога — тишина.
func TestAlertRepeatsHourly(t *testing.T) {
	captureLog(t)
	rw, tg, mb, c := newFakeRailway(t), newFakeTelegram(t), &mailbox{}, &clock{t: time.Now()}
	rw.setSpend(15)
	cfg := baseConfig()
	cfg.ChatIDs = []string{"111"}
	w := newWatcher(cfg, rw, tg, mb, nil, nil, c)

	w.Check(context.Background()) // 1
	c.add(20 * time.Minute)
	w.Check(context.Background()) // меньше часа — не шлём (перезапуск, смена ведущего)
	c.add(40 * time.Minute)
	w.Check(context.Background()) // 2
	c.add(time.Hour)
	w.Check(context.Background()) // 3
	if n := len(tg.texts()); n != 3 {
		t.Fatalf("за 2 часа выше порога — %d сообщений, ждём 3", n)
	}
	rw.setSpend(4)
	c.add(time.Hour)
	w.Check(context.Background())
	if n := len(tg.texts()); n != 3 {
		t.Fatalf("ниже порога сообщений быть не должно, всего %d", n)
	}
}

// COST-03: бакет и база выше порога — тревога и без токена Railway; ниже порогов — тишина.
func TestAlertBucketAndDB(t *testing.T) {
	captureLog(t)
	tg, mb, c := newFakeTelegram(t), &mailbox{}, &clock{t: time.Now()}
	cfg := baseConfig()
	cfg.RailwayToken = ""
	bucket := photostore.NewFake()
	bucket.Put("org/1/recipes/1/a.jpg", 15<<30, photostore.JPEG)
	bucket.Put("org/2/recipes/5/b.jpg", 6<<30, photostore.JPEG)
	bucket.Put("other/x.bin", 100<<30, "application/octet-stream") // не под org/ — не считаем
	w := newWatcher(cfg, nil, tg, mb, bucket, dbSize(1<<30), c)

	w.Check(context.Background())
	texts := tg.texts()
	if len(texts) != 2 || !strings.Contains(texts[0], "ВЫШЕ ПОРОГА — Бакет фото: 21.00 ГБ (порог 20 ГБ)") ||
		!strings.Contains(texts[0], "База: 1.00 ГБ (порог 2 ГБ)") || strings.Contains(texts[0], "Railway за") {
		t.Fatalf("бакет выше порога: %q", texts)
	}

	small := newWatcher(cfg, nil, tg, mb, photostore.NewFake(), dbSize(3<<30), c)
	small.Check(context.Background())
	if texts := tg.texts(); len(texts) != 4 || !strings.Contains(texts[2], "ВЫШЕ ПОРОГА — База: 3.00 ГБ") {
		t.Fatalf("база выше порога: %q", texts)
	}

	quiet := newWatcher(cfg, nil, tg, mb, photostore.NewFake(), dbSize(1<<30), c)
	quiet.Check(context.Background())
	if n := len(tg.texts()); n != 4 {
		t.Fatalf("всё ниже порогов — сообщений быть не должно, всего %d", n)
	}
}

// COST-04: currentUsage пуст — расход считаем по измерениям за период и ценам Railway.
func TestSpendFromMeasurements(t *testing.T) {
	captureLog(t)
	rw := newFakeRailway(t)
	// Месяц 1 ГБ памяти ($10) + месяц 0,5 vCPU ($10) + 10 ГБ трафика ($0,50) + месяц 2 ГБ диска ($0,30).
	rw.usage = map[string]float64{"MEMORY_USAGE_GB": 43200, "CPU_USAGE": 21600, "NETWORK_TX_GB": 10, "DISK_USAGE_GB": 86400}
	w := newWatcher(baseConfig(), rw, newFakeTelegram(t), &mailbox{}, nil, nil, &clock{t: time.Now()})
	got, err := w.railwaySpend(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got < 20.799 || got > 20.801 {
		t.Fatalf("расход %.4f, ждём 20.80", got)
	}
	// workspace узнали один раз — второй запрос проекта не нужен.
	if _, err := w.railwaySpend(context.Background()); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, q := range rw.queries {
		if strings.Contains(q, "project(id:") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("запросов проекта %d, ждём 1", n)
	}
}

// COST-05: API Railway не отвечает 3 проверки подряд — одно сообщение «проверка не работает», потом тишина;
// заработал и снова упал 3 раза — снова одно.
func TestRailwayDownNotifiesOnce(t *testing.T) {
	captureLog(t)
	rw, tg, mb, c := newFakeRailway(t), newFakeTelegram(t), &mailbox{}, &clock{t: time.Now()}
	rw.setFail(true)
	cfg := baseConfig()
	cfg.ChatIDs = []string{"111"}
	w := newWatcher(cfg, rw, tg, mb, nil, nil, c)
	for i := 0; i < 5; i++ {
		w.Check(context.Background())
		c.add(time.Hour)
	}
	texts := tg.texts()
	if len(texts) != 1 || !strings.Contains(texts[0], failSubject) || !strings.Contains(texts[0], "уже 3 ч подряд") {
		t.Fatalf("после 5 неудач: %q", texts)
	}
	rw.setFail(false)
	rw.setSpend(1)
	w.Check(context.Background())
	rw.setFail(true)
	for i := 0; i < 3; i++ {
		w.Check(context.Background())
	}
	if n := len(tg.texts()); n != 2 {
		t.Fatalf("после восстановления и новых 3 неудач сообщений %d, ждём 2", n)
	}
}

// COST-06: нет ни Telegram, ни ALERT_EMAIL_TO — выключено; только почта или только Telegram — включено.
func TestFromEnvSwitches(t *testing.T) {
	buf := captureLog(t)
	for _, k := range []string{"ALERT_TELEGRAM_BOT_TOKEN", "ALERT_TELEGRAM_CHAT_ID", "ALERT_EMAIL_TO", "RAILWAY_USAGE_TOKEN",
		"RAILWAY_PROJECT_ID", "RAILWAY_SERVICE_ID", "RAILWAY_WORKSPACE_ID", "COST_ALERT_USD", "ALERT_BUCKET_GB", "ALERT_DB_GB"} {
		t.Setenv(k, "")
	}
	if w := FromEnv(nil, nil); w != nil {
		t.Fatal("без переменных проверка должна быть выключена")
	}
	if !strings.Contains(buf.String(), "тревоги о расходах выключены") {
		t.Errorf("нет строки в журнале: %s", buf.String())
	}
	(*Watcher)(nil).Check(context.Background()) // выключенная проверка ничего не делает

	t.Setenv("ALERT_TELEGRAM_BOT_TOKEN", botToken) // токен без чата — Telegram не включается
	if w := FromEnv(nil, nil); w != nil {
		t.Fatal("токен бота без чата — выключено")
	}

	t.Setenv("ALERT_TELEGRAM_BOT_TOKEN", "")
	t.Setenv("ALERT_EMAIL_TO", " alerts-a@example.com, ,alerts-b@example.com ")
	t.Setenv("COST_ALERT_USD", "7,5")
	t.Setenv("ALERT_DB_GB", "abc")
	w := FromEnv(nil, nil)
	if w == nil {
		t.Fatal("только почта — проверка должна работать")
	}
	if len(w.cfg.EmailTo) != 2 || w.cfg.telegramOn() || w.cfg.SpendUSD != 7.5 || w.cfg.DBGB != 2 || w.cfg.BucketGB != 20 {
		t.Fatalf("настройки: %+v", w.cfg)
	}

	t.Setenv("ALERT_EMAIL_TO", "")
	t.Setenv("ALERT_TELEGRAM_BOT_TOKEN", botToken)
	t.Setenv("ALERT_TELEGRAM_CHAT_ID", "111,222")
	if w := FromEnv(nil, nil); w == nil || len(w.cfg.ChatIDs) != 2 {
		t.Fatal("только Telegram — проверка должна работать")
	}
	if strings.Contains(buf.String(), botToken) {
		t.Error("токен бота попал в журнал")
	}
}

// COST-07: только почта (Telegram не настроен) — тревога уходит письмом; почта сервера с MAIL_DEV_LOG=1 пишет её в журнал.
func TestEmailOnly(t *testing.T) {
	buf := captureLog(t)
	for _, k := range []string{"SMTP_USER", "SMTP_PASSWORD", "SMTP_HOST"} {
		t.Setenv(k, "")
	}
	t.Setenv("MAIL_DEV_LOG", "1")
	var hooked []mail.Message
	old := mail.TestHook
	mail.TestHook = func(m mail.Message) { hooked = append(hooked, m) }
	t.Cleanup(func() { mail.TestHook = old })

	cfg := baseConfig()
	cfg.TelegramToken, cfg.ChatIDs = "", nil
	cfg.RailwayToken = ""
	cfg.EmailTo = []string{"alerts-a@example.com"}
	w := New(cfg, nil, dbSize(5<<30)) // настоящая почта сервера, не подмена
	w.TelegramURL = "http://127.0.0.1:1"
	w.Check(context.Background())

	if len(hooked) != 1 || hooked[0].To != "alerts-a@example.com" || !strings.Contains(hooked[0].Text, killSwitch) ||
		!strings.Contains(hooked[0].Text, "ВЫШЕ ПОРОГА — База: 5.00 ГБ") {
		t.Fatalf("письмо: %+v", hooked)
	}
	if !strings.Contains(buf.String(), "тревога отправлена 1, не отправлена 0") || !strings.Contains(buf.String(), "PHOTOS_OFF") {
		t.Errorf("журнал: %s", buf.String())
	}
}

// COST-08: Telegram недоступен или отклонил токен — письмо всё равно уходит; в журнале нет токенов и адреса с токеном.
func TestNoSecretsInLogs(t *testing.T) {
	buf := captureLog(t)
	rw, tg, mb, c := newFakeRailway(t), newFakeTelegram(t), &mailbox{}, &clock{t: time.Now()}
	rw.setSpend(50)
	tg.code = http.StatusUnauthorized
	cfg := baseConfig()
	cfg.EmailTo = []string{"alerts-a@example.com"}
	w := newWatcher(cfg, rw, tg, mb, nil, nil, c)
	w.Check(context.Background())
	if len(mb.all()) != 1 {
		t.Fatalf("Telegram отказал — письмо всё равно должно уйти, писем %d", len(mb.all()))
	}
	if !strings.Contains(buf.String(), "тревога отправлена 1, не отправлена 2") {
		t.Errorf("журнал: %s", buf.String())
	}

	// Telegram не отвечает вовсе: ошибка клиента HTTP содержит адрес с токеном — в журнал он попасть не должен.
	tg.srv.Close()
	rw.setFail(true)
	c.add(time.Hour)
	mb.err = errors.New("550 <alerts-a@example.com>: rejected")
	w.Check(context.Background())
	rw.setFail(false)
	c.add(time.Hour)
	w.Check(context.Background())

	out := buf.String()
	for _, secret := range []string{botToken, railwayToken, "/bot", "alerts-a@example.com"} {
		if strings.Contains(out, secret) {
			t.Errorf("в журнале %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "telegram: не отправлено") || !strings.Contains(out, "railway: не удалось (HTTP 502)") {
		t.Errorf("журнал без ожидаемых строк:\n%s", out)
	}
}

// COST-09: нет RAILWAY_SERVICE_ID — вместо ссылки на Variables ссылка на проект; нет и проекта — без ссылок,
// но шаги выключателя на месте.
func TestLinksFallback(t *testing.T) {
	w := New(Config{ProjectID: projectID, SpendUSD: 10, BucketGB: 20, DBGB: 2}, nil, nil)
	text := w.alertText(reading{db: 3 << 30, dbOK: true})
	if strings.Contains(text, "/service/") || strings.Count(text, "https://railway.com/project/"+projectID) != 2 || !strings.Contains(text, killSwitch) {
		t.Fatalf("без сервиса:\n%s", text)
	}
	w = New(Config{SpendUSD: 10, BucketGB: 20, DBGB: 2}, nil, nil)
	text = w.alertText(reading{db: 3 << 30, dbOK: true})
	if strings.Contains(text, "https://") || !strings.Contains(text, killSwitch) {
		t.Fatalf("без проекта:\n%s", text)
	}
}
