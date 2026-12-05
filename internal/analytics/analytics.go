// Package analytics — куда уходят события, кроме своей таблицы app_events (план аналитики фронта,
// docs/work/analytics/plan.md, §2 и §7): PostHog (этап 3) и Meta Conversions API (этап 4).
//
// Оба выключены по умолчанию и включаются только переменными окружения (docs/ops/analytics.md):
//   - POSTHOG_API_KEY — ключ проекта PostHog Cloud EU. Нет ключа — в PostHog ничего не уходит;
//   - META_PIXEL_ID + META_CAPI_TOKEN — Conversions API, только CompleteRegistration и только с согласием человека.
//
// Политика (05.12.2026) описывает свою статистику использования, но не PostHog и не Meta: ключи не задаём, пока её
// не дополнят после ответа юриста (TODO фронта, п. 19–20).
// Dev, e2e и смоук ничего не шлют: ключей там нет.
package analytics

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strconv"
	"sync"
	"time"
)

// SchemaVersion — версия модели событий (план, §4). Поменяли смысл поля или события — +1 и строка в
// docs/analytics/changelog.md фронта.
const SchemaVersion = 3

// Common — общие свойства события (план, §4): добавляет сервер, клиент их не выбирает.
type Common struct {
	OS         string // ios | android | desktop | "" (сервер сам, без запроса)
	Client     string // app | web | mcp | "" (сервер сам)
	PWA        bool   // веб-версия установлена на экран «Домой»
	AppVersion string // X-App-Version
	Lang       string // язык приложения
	Internal   bool   // свой аккаунт (users.is_internal): из метрик исключаем
	// Устройство (решение владелицы 05.12.2026): заголовок X-App-Device приложения и User-Agent браузера.
	// Без IP, рекламных ID и отпечатков.
	Build          string // номер сборки
	OSVersion      string // версия ОС
	DeviceModel    string // модель: iPhone15,2, Pixel 8 (expo-device); в вебе пусто
	Browser        string // веб: safari | chrome | firefox | edge | samsung | opera | instagram | facebook | other
	BrowserVersion string // веб: мажорная.минорная
	TZ             string // часовой пояс устройства (IANA)
	Screen         string // размер экрана в точках, 393x852
	DeviceLang     string // язык устройства (ru-RU); язык интерфейса — Lang
	// OptOut — человек выключил «Помогать улучшать приложение»: событие не пишем и не шлём. В свойства не входит.
	OptOut bool
}

// Props — общие свойства для записи рядом с полями события. Пустые не пишем.
func (c Common) Props() map[string]any {
	p := map[string]any{"v": SchemaVersion}
	if c.OS != "" {
		p["os"] = c.OS
	}
	if c.Client != "" {
		p["client"] = c.Client
	}
	if c.PWA {
		p["pwa"] = true
	}
	if c.AppVersion != "" {
		p["app_version"] = c.AppVersion
	}
	if c.Lang != "" {
		p["lang"] = c.Lang
	}
	if c.Internal {
		p["internal"] = true
	}
	for k, v := range map[string]string{"build": c.Build, "os_version": c.OSVersion, "device_model": c.DeviceModel,
		"browser": c.Browser, "browser_version": c.BrowserVersion, "tz": c.TZ, "screen": c.Screen, "device_lang": c.DeviceLang} {
		if v != "" {
			p[k] = v
		}
	}
	return p
}

// Event — событие для внешней витрины (в PostHog — под псевдонимами). 0 — без человека (заход на лендинг,
// ночная сводка дома).
type Event struct {
	Name   string
	Props  map[string]any // уже из белого списка; общие свойства — в Common
	Common Common
	UserID uint
	HomeID uint
	Role   string // роль в доме: owner | admin | manager | helper
	Time   time.Time
}

// Sink — внешняя витрина. Send не блокирует запрос: копит и шлёт в фоне.
type Sink interface {
	Send(Event)
	SetOnce(userID uint, props map[string]any) // свойства человека, которые пишутся один раз
	Forget(userID uint)                        // удаление аккаунта: стереть человека и его события
	Close(ctx context.Context) error
}

var (
	mu    sync.RWMutex
	sinks []Sink
)

// Init — витрины по переменным окружения. Вызывать один раз при старте; без переменных — ничего.
func Init() {
	var list []Sink
	if s := posthogFromEnv(); s != nil {
		list = append(list, s)
	}
	mu.Lock()
	sinks = list
	mu.Unlock()
}

// SetSinks — для тестов.
func SetSinks(list ...Sink) {
	mu.Lock()
	sinks = list
	mu.Unlock()
}

// Enabled — есть ли куда слать (для журнала при старте и для тестов).
func Enabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return len(sinks) > 0
}

// Forward — отдать событие витринам. Вызывать ПОСЛЕ коммита транзакции: откатившееся не должно уйти наружу.
// Свои аккаунты не шлём совсем: их исключаем всегда (план, §3).
func Forward(e Event) {
	if e.Common.Internal || e.Common.OptOut {
		return
	}
	mu.RLock()
	defer mu.RUnlock()
	for _, s := range sinks {
		s.Send(e)
	}
}

// SetOnce — свойства человека, которые не перезаписываются (первое касание рекламы).
func SetOnce(userID uint, props map[string]any) {
	if userID == 0 {
		return
	}
	mu.RLock()
	defer mu.RUnlock()
	for _, s := range sinks {
		s.SetOnce(userID, props)
	}
}

// Forget — удалить человека из витрин (удаление аккаунта, план §6).
func Forget(userID uint) {
	mu.RLock()
	defer mu.RUnlock()
	for _, s := range sinks {
		s.Forget(userID)
	}
}

// Close — дослать накопленное. Railway гасит сервер SIGTERM на каждой выкатке: без этого хвост событий теряется.
func Close(ctx context.Context) {
	mu.Lock()
	list := sinks
	sinks = nil
	mu.Unlock()
	for _, s := range list {
		_ = s.Close(ctx)
	}
	WaitMeta(ctx)
}

// DistinctID — псевдоним человека во внешней витрине: HMAC от номера аккаунта, а не сам номер и не почта.
// Соль POSTHOG_ID_SALT; без неё — постоянная (псевдоним остаётся тем же, но угадывается перебором номеров).
func DistinctID(userID uint) string { return pseudo("u", userID) }

// HomeKey — псевдоним дома (свойство события, не group: groups в бесплатном PostHog платные).
func HomeKey(homeID uint) string { return pseudo("h", homeID) }

func pseudo(kind string, id uint) string {
	if id == 0 {
		return ""
	}
	salt := os.Getenv("POSTHOG_ID_SALT")
	if salt == "" {
		salt = "helperday"
	}
	m := hmac.New(sha256.New, []byte(salt))
	m.Write([]byte(kind + ":" + strconv.FormatUint(uint64(id), 10)))
	return kind + "_" + hex.EncodeToString(m.Sum(nil))[:24]
}
