package models

import "time"

// Вход на сайт по QR-коду из приложения (docs/вход-по-qr/prd.md, разделы 7–9).
// Код из QR и секрет опроса хранятся только отпечатком (SHA-256); строки старше суток удаляет RunRetention.

// Состояния запроса QR-входа.
const (
	QRPending  = "pending"  // сайт показал QR
	QRScanned  = "scanned"  // приложение открыло код: запрос привязан к человеку
	QRApproved = "approved" // человек нажал «Войти»: сайт заберёт вход при следующем опросе
	QRConsumed = "consumed" // сайт забрал вход
	QRDeclined = "declined" // человек отказался
	QRExpired  = "expired"  // срок вышел или вход не выдан (сменили пароль, телефон вышел)
)

// QRLogin — запрос входа на сайт по QR. ExpiresAt — срок текущего шага: QR 60 с, подтверждение 2 мин,
// сайт забирает вход 60 с.
type QRLogin struct {
	ID       string `gorm:"type:varchar(32);primaryKey"` // случайный номер для опроса; кода не раскрывает
	CodeHash string `gorm:"type:varchar(64);uniqueIndex;not null"`
	PollHash string `gorm:"type:varchar(64);not null"`
	Status   string `gorm:"type:varchar(16);not null;default:'pending'"`
	UserID   *uint  `gorm:"index"` // кто открыл код в приложении
	// Подтвердивший вход телефона и версия аккаунта в момент подтверждения: вышел телефон или сменили пароль
	// (почту) до того, как сайт забрал вход, — входа не будет.
	ApproverSessionID string    `gorm:"type:varchar(32);not null;default:''"`
	TokenVersion      int       `gorm:"not null;default:0"`
	Browser           string    `gorm:"type:varchar(32);not null;default:''"`       // из User-Agent сайта: Chrome, Safari…
	OS                string    `gorm:"type:varchar(32);not null;default:''"`       // macOS, Windows…
	IP                string    `gorm:"type:varchar(64);not null;default:'';index"` // только для лимитов
	CreatedAt         time.Time `gorm:"index;not null"`
	ScannedAt         *time.Time
	ApprovedAt        *time.Time `gorm:"index"`
	ExpiresAt         time.Time  `gorm:"not null"`
}
