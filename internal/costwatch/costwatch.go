// Package costwatch — тревога о расходах в Telegram (docs/ops/alerts.md).
//
// Раз в час на ведущем сервере: расход Railway за текущий период (публичный GraphQL API), размер бакета фото
// (сумма файлов под org/) и размер базы. Что-то выше порога — сообщение в Telegram и тот же текст письмом
// (ALERT_EMAIL_TO), и так каждый час, пока выше. Каналы независимы: нет ни Telegram (ALERT_TELEGRAM_BOT_TOKEN и
// ALERT_TELEGRAM_CHAT_ID), ни адресов почты — выключено целиком; без RAILWAY_USAGE_TOKEN следим только за бакетом
// и базой. В журнал — только числа и «отправлено/не отправлено»: ни токенов, ни адресов с токеном, ни почты.
package costwatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/photostore"
)

const gb = 1 << 30

const (
	alertSubject = "Helper's Day: расходы выше порога"
	failSubject  = "Helper's Day: проверка расходов Railway не работает"
)

// Повтор тревоги — не чаще, чем раз в RepeatEvery: ведущий сменился или сервер перезапустили — лишнего не шлём.
// Чуть меньше часа, чтобы почасовой тикер не проскакивал повтор из-за секунд.
const RepeatEvery = 55 * time.Minute

// railwayFailLimit — столько проверок подряд API Railway не ответил → одно сообщение «проверка расходов не работает».
const railwayFailLimit = 3

// Config — переменные окружения (docs/ops/alerts.md).
type Config struct {
	TelegramToken string
	ChatIDs       []string
	EmailTo       []string // ALERT_EMAIL_TO — копия тревоги письмом
	RailwayToken  string
	ProjectID     string // RAILWAY_PROJECT_ID — Railway ставит сам
	ServiceID     string // RAILWAY_SERVICE_ID — Railway ставит сам; для ссылки на Variables
	WorkspaceID   string // RAILWAY_WORKSPACE_ID — необязательно: без него узнаём по проекту
	SpendUSD      float64
	BucketGB      float64
	DBGB          float64
}

// ConfigFromEnv читает переменные. ok=false — некуда слать (нет ни Telegram, ни адресов почты): тревоги выключены.
func ConfigFromEnv() (Config, bool) {
	c := Config{
		TelegramToken: strings.TrimSpace(os.Getenv("ALERT_TELEGRAM_BOT_TOKEN")),
		RailwayToken:  strings.TrimSpace(os.Getenv("RAILWAY_USAGE_TOKEN")),
		ProjectID:     strings.TrimSpace(os.Getenv("RAILWAY_PROJECT_ID")),
		ServiceID:     strings.TrimSpace(os.Getenv("RAILWAY_SERVICE_ID")),
		WorkspaceID:   strings.TrimSpace(os.Getenv("RAILWAY_WORKSPACE_ID")),
		SpendUSD:      envFloat("COST_ALERT_USD", 10),
		BucketGB:      envFloat("ALERT_BUCKET_GB", 20),
		DBGB:          envFloat("ALERT_DB_GB", 2),
	}
	c.ChatIDs = list(os.Getenv("ALERT_TELEGRAM_CHAT_ID"))
	c.EmailTo = list(os.Getenv("ALERT_EMAIL_TO"))
	return c, c.telegramOn() || len(c.EmailTo) > 0
}

func (c Config) telegramOn() bool { return c.TelegramToken != "" && len(c.ChatIDs) > 0 }

// list — значения через запятую, без пустых.
func list(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func envFloat(name string, def float64) float64 {
	s := strings.TrimSpace(os.Getenv(name))
	if s == "" {
		return def
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", "."), 64)
	if err != nil || v <= 0 {
		log.Printf("costwatch: %s — не число больше нуля, беру %g", name, def)
		return def
	}
	return v
}

// Watcher — почасовая проверка. Создавать через New или FromEnv; nil — выключено (Check ничего не делает).
type Watcher struct {
	cfg    Config
	bucket photostore.Store                         // nil — фото выключены, бакет не меряем
	dbSize func(ctx context.Context) (int64, error) // nil — базу не меряем

	// Адреса API (тесты подставляют свои серверы).
	RailwayURL  string
	TelegramURL string
	HTTP        *http.Client
	Now         func() time.Time
	// Mail — отправить письмо (тесты подставляют свою); по умолчанию — почта сервера (internal/mail),
	// с MAIL_DEV_LOG=1 и без SMTP — в журнал.
	Mail func(mail.Message) error

	lastAlert    time.Time
	railwayFails int
	failNotified bool
}

// New — проверка с заданными настройками. bucket и dbSize могут быть nil.
func New(cfg Config, bucket photostore.Store, dbSize func(ctx context.Context) (int64, error)) *Watcher {
	return &Watcher{
		cfg: cfg, bucket: bucket, dbSize: dbSize,
		RailwayURL:  "https://backboard.railway.com/graphql/v2",
		TelegramURL: "https://api.telegram.org",
		HTTP:        &http.Client{Timeout: 20 * time.Second},
		Now:         time.Now,
		Mail:        func(m mail.Message) error { return mail.SendWithin(m, 30*time.Second) },
	}
}

// FromEnv — проверка из переменных окружения; nil (и одна строка в журнале) — нет ни Telegram, ни ALERT_EMAIL_TO.
func FromEnv(bucket photostore.Store, dbSize func(ctx context.Context) (int64, error)) *Watcher {
	cfg, ok := ConfigFromEnv()
	if !ok {
		log.Println("costwatch: тревоги о расходах выключены (нет ALERT_TELEGRAM_BOT_TOKEN и ALERT_TELEGRAM_CHAT_ID, нет ALERT_EMAIL_TO)")
		return nil
	}
	railway := "нет RAILWAY_USAGE_TOKEN — только бакет и база"
	if cfg.RailwayToken != "" {
		railway = "да"
		if cfg.ProjectID == "" && cfg.WorkspaceID == "" {
			railway = "нет RAILWAY_PROJECT_ID — только бакет и база"
		}
	}
	chats := 0
	if cfg.telegramOn() {
		chats = len(cfg.ChatIDs)
	}
	log.Printf("costwatch: тревоги о расходах включены: чатов Telegram %d, адресов почты %d, Railway: %s; пороги $%g, бакет %g ГБ, база %g ГБ",
		chats, len(cfg.EmailTo), railway, cfg.SpendUSD, cfg.BucketGB, cfg.DBGB)
	return New(cfg, bucket, dbSize)
}

// PostgresSize — размер текущей базы в байтах.
func PostgresSize(db *sql.DB) func(ctx context.Context) (int64, error) {
	return func(ctx context.Context) (int64, error) {
		var n int64
		err := db.QueryRowContext(ctx, `SELECT pg_database_size(current_database())`).Scan(&n)
		return n, err
	}
}

// reading — что намеряли за проверку; ok=false — не удалось узнать.
type reading struct {
	spend    float64
	spendOK  bool
	bucket   int64
	bucketOK bool
	db       int64
	dbOK     bool
}

// Check — одна проверка: меряем, выше порога — тревога (не чаще RepeatEvery). Вызывать раз в час на ведущем.
func (w *Watcher) Check(ctx context.Context) {
	if w == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	r := w.measure(ctx)

	var over []string
	if r.spendOK && r.spend >= w.cfg.SpendUSD {
		over = append(over, "railway")
	}
	if r.bucketOK && float64(r.bucket)/gb >= w.cfg.BucketGB {
		over = append(over, "bucket")
	}
	if r.dbOK && float64(r.db)/gb >= w.cfg.DBGB {
		over = append(over, "db")
	}
	line := fmt.Sprintf("costwatch: railway %s, бакет %s, база %s", usd(r.spend, r.spendOK), size(r.bucket, r.bucketOK), size(r.db, r.dbOK))

	now := w.Now()
	if len(over) > 0 && (w.lastAlert.IsZero() || now.Sub(w.lastAlert) >= RepeatEvery) {
		sent, failed := w.send(ctx, alertSubject, w.alertText(r))
		if sent > 0 {
			w.lastAlert = now
		}
		line += fmt.Sprintf("; выше порога: %s; тревога отправлена %d, не отправлена %d", strings.Join(over, ", "), sent, failed)
	} else if len(over) > 0 {
		line += fmt.Sprintf("; выше порога: %s; тревога была меньше часа назад", strings.Join(over, ", "))
	}
	log.Println(line)

	if w.railwayFails >= railwayFailLimit && !w.failNotified {
		sent, failed := w.send(ctx, failSubject, w.failText())
		if sent > 0 {
			w.failNotified = true
		}
		log.Printf("costwatch: API Railway не отвечает %d проверок подряд; сообщение отправлено %d, не отправлено %d", w.railwayFails, sent, failed)
	}
}

func (w *Watcher) measure(ctx context.Context) reading {
	var r reading
	if w.cfg.RailwayToken != "" && (w.cfg.ProjectID != "" || w.cfg.WorkspaceID != "") {
		spend, err := w.railwaySpend(ctx)
		if err != nil {
			w.railwayFails++
			log.Printf("costwatch: railway: не удалось (%s)", safeErr(err, w.cfg.RailwayToken))
		} else {
			r.spend, r.spendOK = spend, true
			w.railwayFails, w.failNotified = 0, false
		}
	}
	if w.bucket != nil {
		objs, err := w.bucket.List(ctx, "org/")
		if err == nil { // фото чата поддержки
			var chat []photostore.Object
			chat, err = w.bucket.List(ctx, "support/")
			objs = append(objs, chat...)
		}
		if err != nil {
			log.Printf("costwatch: бакет: не удалось (%s)", safeErr(err, ""))
		} else {
			for _, o := range objs {
				r.bucket += o.Size
			}
			r.bucketOK = true
		}
	}
	if w.dbSize != nil {
		n, err := w.dbSize(ctx)
		if err != nil {
			log.Printf("costwatch: база: не удалось (%s)", safeErr(err, ""))
		} else {
			r.db, r.dbOK = n, true
		}
	}
	return r
}

// alertText — сообщение о превышении: что выше порога, числа, ссылки, выключатель фото. Без данных людей.
func (w *Watcher) alertText(r reading) string {
	var b strings.Builder
	b.WriteString(alertSubject + "\n\n")
	mark := func(over bool) string {
		if over {
			return "ВЫШЕ ПОРОГА — "
		}
		return ""
	}
	if r.spendOK {
		fmt.Fprintf(&b, "%sRailway за текущий период: $%.2f (порог $%g)\n", mark(r.spend >= w.cfg.SpendUSD), r.spend, w.cfg.SpendUSD)
	}
	if r.bucketOK {
		fmt.Fprintf(&b, "%sБакет фото: %.2f ГБ (порог %g ГБ)\n", mark(float64(r.bucket)/gb >= w.cfg.BucketGB), float64(r.bucket)/gb, w.cfg.BucketGB)
	}
	if r.dbOK {
		fmt.Fprintf(&b, "%sБаза: %.2f ГБ (порог %g ГБ)\n", mark(float64(r.db)/gb >= w.cfg.DBGB), float64(r.db)/gb, w.cfg.DBGB)
	}
	b.WriteString("\n")
	if p := w.projectURL(); p != "" {
		fmt.Fprintf(&b, "Проект: %s\n", p)
	}
	b.WriteString("Выключить фото: Railway → проект → сервис helper → Variables → New Variable PHOTOS_OFF = 1 → Deploy (≈1 мин). " +
		"Включить обратно — удалить PHOTOS_OFF.\n")
	if v := w.variablesURL(); v != "" {
		fmt.Fprintf(&b, "%s\n", v)
	}
	b.WriteString("\nПовторю через час, пока выше порога.")
	return b.String()
}

func (w *Watcher) failText() string {
	s := fmt.Sprintf(failSubject+": уже %d ч подряд API Railway не отвечает "+
		"или токен RAILWAY_USAGE_TOKEN не подходит. Бакет и база проверяются дальше. Что делать — docs/ops/alerts.md.", w.railwayFails)
	if p := w.projectURL(); p != "" {
		s += "\nПроект: " + p
	}
	return s
}

func (w *Watcher) projectURL() string {
	if w.cfg.ProjectID == "" {
		return ""
	}
	return "https://railway.com/project/" + url.PathEscape(w.cfg.ProjectID)
}

// variablesURL — прямая ссылка на Variables сервиса; нет RAILWAY_SERVICE_ID — ссылка на проект.
func (w *Watcher) variablesURL() string {
	p := w.projectURL()
	if p == "" || w.cfg.ServiceID == "" {
		return p
	}
	return p + "/service/" + url.PathEscape(w.cfg.ServiceID) + "/variables"
}

func usd(v float64, ok bool) string {
	if !ok {
		return "—"
	}
	return fmt.Sprintf("$%.2f", v)
}

func size(n int64, ok bool) string {
	if !ok {
		return "—"
	}
	return fmt.Sprintf("%.2f ГБ", float64(n)/gb)
}

// safeErr — текст ошибки для журнала: без адреса запроса (у Telegram токен в адресе) и без токена.
func safeErr(err error, secrets ...string) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	s := err.Error()
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "***")
		}
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
