package models

import "time"

// Чат поддержки «Написать нам» (docs/чат-поддержки/prd.md): человек пишет в приложении, отвечающие — из Telegram.
// Логика — internal/support. Удаляется вместе с аккаунтом (support.DeleteUser).

// Состояние переписки.
const (
	SupportOpen     = "open"
	SupportResolved = "resolved"
)

// Кто написал сообщение.
const (
	SupportByUser  = "user"
	SupportByAgent = "agent"
)

// Состояния сообщения. Человека — всегда SupportSent; ответа — остальные.
const (
	SupportSent        = "sent"
	SupportTranslating = "translating" // ответ принят, ждёт перевода
	SupportPending     = "pending"     // ждёт DeliverAt: минуту можно отменить или исправить
	SupportFailed      = "failed"      // перевод не получился: «Отправить как есть» или «Не отправлять»
	SupportDelivered   = "delivered"
	SupportCanceled    = "canceled"
)

// SupportThread — переписка человека, одна на аккаунт.
type SupportThread struct {
	ID     uint   `gorm:"primaryKey"`
	UserID uint   `gorm:"uniqueIndex;not null"`
	Folder string `gorm:"type:varchar(32);uniqueIndex;not null"` // папка фото в бакете: support/<Folder>/, случайная
	Status string `gorm:"type:varchar(16);not null;default:'open'"`
	Lang   string `gorm:"type:varchar(8);not null;default:''"` // язык последнего сообщения человека; пусто — не узнали

	// Telegram: тема человека, закреплённая карточка и её текст (правим, только если изменился).
	// TopicChat — группа этой темы: номера тем в разных группах повторяются.
	TopicID     int64  `gorm:"index;not null;default:0"`
	TopicChat   int64  `gorm:"not null;default:0"`
	TopicClosed bool   `gorm:"not null;default:false"`
	CardID      int64  `gorm:"not null;default:0"`
	CardText    string `gorm:"type:text;not null;default:''"`

	LastScreen    string `gorm:"type:varchar(100);not null;default:''"` // экран, о котором уже сказали в теме
	SeenMessageID uint   `gorm:"not null;default:0"`                    // до какого сообщения человека дочитал отвечающий
	SeenAgentID   *uint
	AnswerAgentID *uint     // кто отвечает: «Отвечает Таня» в карточке
	LastMessageAt time.Time `gorm:"index;not null"`
	CreatedAt     time.Time
}

// SupportAgent — кто может отвечать. Первую запись сервер создаёт сам из SUPPORT_TG_OWNER_ID.
type SupportAgent struct {
	ID          uint   `gorm:"primaryKey"`
	TelegramID  int64  `gorm:"uniqueIndex;not null"`
	DisplayName string `gorm:"type:varchar(60);not null"`
	Title       string `gorm:"type:varchar(120);not null;default:''"`
	PhotoURL    string `gorm:"type:varchar(300);not null;default:''"`
	Active      bool   `gorm:"not null;default:true"`
	CreatedAt   time.Time
}

// SupportMessage — сообщение переписки. Text — как написал автор; Translated — перевод (человека — на русский, для
// темы; ответа — на язык человека, его и видит приложение).
type SupportMessage struct {
	ID       uint   `gorm:"primaryKey"`
	ThreadID uint   `gorm:"not null;index:idx_support_thread_visible,priority:1;uniqueIndex:idx_support_client,priority:1,where:client_id <> ''"`
	ClientID string `gorm:"type:varchar(64);not null;default:'';uniqueIndex:idx_support_client,priority:2,where:client_id <> ''"` // повтор отправки не создаёт второе сообщение
	Author   string `gorm:"type:varchar(8);not null"`
	AgentID  *uint
	Kind     string `gorm:"type:varchar(8);not null;default:''"` // "" | week7 | crash — откуда написали

	Text       string `gorm:"type:text;not null;default:''"`
	Lang       string `gorm:"type:varchar(8);not null;default:''"` // язык Text (у ответа — язык Translated)
	Translated string `gorm:"type:text;not null;default:''"`

	// Со слов приложения: последние экраны и устройство.
	Role       string `gorm:"type:varchar(16);not null;default:''"`
	Screens    string `gorm:"type:varchar(500);not null;default:''"`
	Platform   string `gorm:"type:varchar(16);not null;default:''"`
	OS         string `gorm:"type:varchar(60);not null;default:''"`
	AppVersion string `gorm:"type:varchar(32);not null;default:''"`

	State     string `gorm:"type:varchar(16);not null;index"`
	Rev       int    `gorm:"not null;default:0"` // +1 при каждой правке ответа: старый перевод и старые кнопки не сработают
	Edited    bool   `gorm:"not null;default:false"`
	ShowText  bool   `gorm:"not null;default:false"` // «Показать перевод» нажали
	DeliverAt *time.Time
	// VisibleAt — когда сообщение появилось у человека; пусто — ещё не появилось. По нему порядок в чате.
	VisibleAt *time.Time `gorm:"index:idx_support_thread_visible,priority:2"`
	SeenAt    *time.Time // человек открыл чат и увидел ответ

	TGMessageID int64 `gorm:"not null;default:0"` // сообщение в теме: человека — от бота, ответ — от отвечающего
	TGParts     int   `gorm:"not null;default:0"` // сколько кусков сообщения человека уже в теме
	TGEditDate  int64 `gorm:"not null;default:0"` // время последней принятой правки ответа: старая правка новую не заменит
	ConfirmID   int64 `gorm:"not null;default:0"` // сообщение бота с кнопками под ответом
	MailedAt    *time.Time
	CreatedAt   time.Time
}

// SupportPhoto — фото человека: сначала загрузка (MessageID пуст, живёт час), потом часть сообщения.
type SupportPhoto struct {
	ID        uint   `gorm:"primaryKey"`
	ThreadID  uint   `gorm:"not null;index"`
	MessageID *uint  `gorm:"index"`
	Token     string `gorm:"type:varchar(64);uniqueIndex;not null"`
	Key       string `gorm:"type:varchar(200);not null"`
	Bytes     int64  `gorm:"not null"`
	Width     int    `gorm:"not null"`
	Height    int    `gorm:"not null"`
	Position  int    `gorm:"not null;default:0"`
	CreatedAt time.Time
}

// SupportRef — сообщение Telegram → сообщение переписки: повтор вебхука, реакции, правки.
type SupportRef struct {
	ID          uint  `gorm:"primaryKey"`
	ChatID      int64 `gorm:"not null;uniqueIndex:idx_support_ref,priority:1"`
	TGMessageID int64 `gorm:"not null;uniqueIndex:idx_support_ref,priority:2"`
	ThreadID    uint  `gorm:"not null;index"`
	MessageID   uint  `gorm:"not null;index"`
}

// SupportJob — очередь исходящего в Telegram и уборки (internal/support/worker.go). Дела одной переписки идут по порядку.
type SupportJob struct {
	ID        uint      `gorm:"primaryKey"`
	ThreadID  uint      `gorm:"not null;default:0;index"` // 0 — без переписки
	Kind      string    `gorm:"type:varchar(16);not null"`
	MessageID uint      `gorm:"not null;default:0"`
	ChatID    int64     `gorm:"not null;default:0"`
	TopicID   int64     `gorm:"not null;default:0"`
	Text      string    `gorm:"type:text;not null;default:''"` // служебный текст бота или папка фото
	Key       *string   `gorm:"type:varchar(120);uniqueIndex"` // повтор с тем же ключом не ставится
	RunAt     time.Time `gorm:"index;not null"`
	Tries     int       `gorm:"not null;default:0"`
	DoneAt    *time.Time
	CreatedAt time.Time
}

// SupportAICall — запрос на перевод: только токены и цена, без текста и человека. По сумме за месяц — лимит.
type SupportAICall struct {
	ID           uint `gorm:"primaryKey"`
	InputTokens  int64
	OutputTokens int64
	USD          float64
	CreatedAt    time.Time `gorm:"index"`
}
