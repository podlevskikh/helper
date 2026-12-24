// Package support — чат «Написать нам»: переписка человека с отвечающими, которые пишут из Telegram
// (docs/чат-поддержки/prd.md, docs/ops/support-chat.md).
//
// Выключено, пока не заданы SUPPORT_TG_BOT_TOKEN и SUPPORT_TG_CHAT_ID и нет ни одного отвечающего: приложение тогда
// показывает прежнее «Сообщить об ошибке». Всё исходящее в Telegram — через очередь SupportJob на ведущем сервере
// (worker.go); вебхук (webhook.go) только пишет в базу. Тексты переписки не попадают в журнал и Sentry.
package support

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/photostore"
)

const (
	MaxText   = 2000 // букв в сообщении
	MaxPhotos = 3
	// undoFor — сколько ответ ждёт перед доставкой: его можно отменить или исправить.
	undoFor = time.Minute
	// UploadTTL — начатая загрузка фото ждёт отправки сообщения.
	UploadTTL = time.Hour
	// keepResolved — закрытая переписка без новых сообщений живёт столько (политика конфиденциальности).
	keepResolvedMonths = 12
)

// Config — подключение к Telegram.
type Config struct {
	Token  string
	ChatID int64  // группа с темами; 0 — ещё не задана (бот отвечает только на /id)
	Secret string // основа секретов вебхука
	API    string // адрес Bot API; другой — только локальная заглушка
	// Hook — сервер сам подключает вебхук (прод или заглушка): копия с настоящим токеном не должна его перехватить.
	Hook bool
}

// Service — чат поддержки.
type Service struct {
	DB     *gorm.DB
	Cfg    Config
	Photos photostore.Store // nil — фото выключены
	tg     *client
	wake   chan struct{}
	// Доставлен ответ (для аналитики): кому, дом, часов от вопроса, был ли перевод.
	OnDelivered func(userID, orgID uint, hours int, translated bool)
	pausedUntil time.Time
	mailedAt    time.Time // последнее запасное письмо
}

const telegramAPI = "https://api.telegram.org"

// ConfigFromEnv — SUPPORT_TG_BOT_TOKEN, SUPPORT_TG_CHAT_ID, SUPPORT_TG_WEBHOOK_SECRET (необязательно),
// SUPPORT_TG_API_URL (только localhost — cmd/tgstub).
func ConfigFromEnv() Config {
	c := Config{Token: strings.TrimSpace(os.Getenv("SUPPORT_TG_BOT_TOKEN")), API: telegramAPI,
		Secret: strings.TrimSpace(os.Getenv("SUPPORT_TG_WEBHOOK_SECRET"))}
	if v := strings.TrimSpace(os.Getenv("SUPPORT_TG_CHAT_ID")); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id >= 0 { // у групп номер отрицательный; свой личный номер вставили по ошибке — не включаемся
			log.Println("support: SUPPORT_TG_CHAT_ID — не номер группы (он начинается с минуса): чат выключен")
		} else {
			c.ChatID = id
		}
	}
	c.Hook = os.Getenv("RAILWAY_ENVIRONMENT_NAME") == "production"
	if v := strings.TrimRight(strings.TrimSpace(os.Getenv("SUPPORT_TG_API_URL")), "/"); v != "" {
		if u, err := url.Parse(v); err == nil && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1") {
			c.API, c.Hook = v, true
		} else {
			log.Println("support: SUPPORT_TG_API_URL — только localhost, пропускаем")
		}
	}
	return c
}

// New — сервис по настройкам. Без токена чат выключен (On() == false), но очередь ещё убирает файлы удалённых переписок.
func New(db *gorm.DB, cfg Config, photos photostore.Store) *Service {
	if cfg.API == "" {
		cfg.API = telegramAPI
	}
	if cfg.Secret == "" && cfg.Token != "" {
		cfg.Secret = mac(cfg.Token, "support-webhook")
	}
	return &Service{DB: db, Cfg: cfg, Photos: photos, tg: newClient(cfg), wake: make(chan struct{}, 1)}
}

// SeedOwner — первая запись отвечающего из SUPPORT_TG_OWNER_ID: Таня. Есть кто-то в списке — ничего не меняет.
func SeedOwner(db *gorm.DB) {
	v := strings.TrimSpace(os.Getenv("SUPPORT_TG_OWNER_ID"))
	if v == "" {
		return
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id <= 0 {
		log.Println("support: SUPPORT_TG_OWNER_ID — не номер человека")
		return
	}
	var n int64
	if db.Model(&models.SupportAgent{}).Count(&n).Error != nil || n > 0 {
		return
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&models.SupportAgent{TelegramID: id, DisplayName: "Таня",
		Title: "основатель Helper's Day", Active: true}).Error; err != nil {
		log.Printf("support: первый отвечающий: %v", err)
	}
}

// On — чат работает: бот, группа и хотя бы один отвечающий.
func (s *Service) On() bool {
	if s == nil || s.Cfg.Token == "" || s.Cfg.ChatID == 0 {
		return false
	}
	var n int64
	return s.DB.Model(&models.SupportAgent{}).Where("active").Count(&n).Error == nil && n > 0
}

func mac(key, msg string) string {
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte(msg))
	return hex.EncodeToString(h.Sum(nil))
}

// HookPath — секрет в адресе вебхука, HookHeader — в заголовке. Разные: адрес видят журналы прокси.
func (s *Service) HookPath() string   { return mac(s.Cfg.Secret, "path") }
func (s *Service) HookHeader() string { return mac(s.Cfg.Secret, "header") }

// Wake — в очереди появилось дело: не ждать следующего тика.
func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Дела очереди.
const (
	jobPost    = "post"    // сообщение человека → в его тему
	jobAnswer  = "answer"  // ответ → перевести и показать подтверждение
	jobConfirm = "confirm" // обновить подтверждение под ответом
	jobCard    = "card"    // обновить закреплённую карточку
	jobNote    = "note"    // служебный текст бота в тему или чат
	jobClose   = "close"   // закрыть тему
	jobDrop    = "drop"    // удалить тему (аккаунт удалён)
	jobFiles   = "files"   // удалить папку фото
)

func enqueue(tx *gorm.DB, j models.SupportJob) error {
	if j.RunAt.IsZero() {
		j.RunAt = time.Now()
	}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&j).Error
}

// DeleteUser — переписка человека удаляется вместе с аккаунтом; тему и файлы убирает очередь. Звать внутри транзакции.
func DeleteUser(tx *gorm.DB, userID uint) error {
	var ts []models.SupportThread
	if err := tx.Where("user_id = ?", userID).Find(&ts).Error; err != nil {
		return err
	}
	for _, t := range ts {
		if err := deleteThread(tx, t); err != nil {
			return err
		}
	}
	return nil
}

func deleteThread(tx *gorm.DB, t models.SupportThread) error {
	// Замок: сообщение, которое пишется в эту секунду, либо попадёт под удаление, либо не найдёт переписку.
	var id uint
	if err := tx.Raw("SELECT id FROM support_threads WHERE id = ? FOR UPDATE", t.ID).Scan(&id).Error; err != nil {
		return err
	}
	if id == 0 {
		return nil
	}
	if err := tx.First(&t, t.ID).Error; err != nil { // тема могла появиться, пока ждали замок
		return err
	}
	for _, m := range []any{&models.SupportPhoto{}, &models.SupportRef{}, &models.SupportJob{}, &models.SupportMessage{}} {
		if err := tx.Where("thread_id = ?", t.ID).Delete(m).Error; err != nil {
			return err
		}
	}
	if err := tx.Delete(&models.SupportThread{}, t.ID).Error; err != nil {
		return err
	}
	if t.TopicID != 0 {
		if err := enqueue(tx, models.SupportJob{Kind: jobDrop, ChatID: t.TopicChat, TopicID: t.TopicID}); err != nil {
			return err
		}
	}
	// Сразу и ещё раз через 10 минут: ссылка на запись живёт 5 минут, по ней могли положить файл после удаления.
	for _, wait := range []time.Duration{0, 10 * time.Minute} {
		if err := enqueue(tx, models.SupportJob{Kind: jobFiles, Text: "support/" + t.Folder + "/", RunAt: time.Now().Add(wait)}); err != nil {
			return err
		}
	}
	return nil
}
