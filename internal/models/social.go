package models

import "time"

// Вход через Apple, Google и код из письма (docs/work/social-login/PRD.md во фронте).
// Секреты (коды, билеты, nonce) хранятся только хэшем.

// UserIdentity — привязанный способ входа. Человека узнаём по Subject, а не по почте.
type UserIdentity struct {
	ID       uint   `gorm:"primaryKey"`
	UserID   uint   `gorm:"not null;uniqueIndex:idx_identity_user_provider"`
	Provider string `gorm:"size:16;not null;uniqueIndex:idx_identity_subject;uniqueIndex:idx_identity_user_provider"`
	Subject  string `gorm:"size:255;not null;uniqueIndex:idx_identity_subject"`
	Email    string // почта у провайдера (у Apple бывает скрытая); только для показа
	// Apple: через какой клиент вошли и зашифрованный refresh-токен — чтобы отозвать доступ при удалении аккаунта.
	ClientID        string
	RefreshTokenEnc string `gorm:"type:text"`
	CreatedAt       time.Time
	LastUsedAt      *time.Time
}

// AuthNonce — одноразовый nonce для ID-токена (10 минут).
type AuthNonce struct {
	ID        uint      `gorm:"primaryKey"`
	Hash      string    `gorm:"uniqueIndex;not null"`
	ExpiresAt time.Time `gorm:"index;not null"`
	UsedAt    *time.Time
}

// Виды билетов.
const (
	TicketSignup = "signup" // нового человека ждёт шаг «дом и имя» или «имя»
	TicketLink   = "link"   // почта уже есть: «Это ваш аккаунт?»
	TicketReauth = "reauth" // подтверждение действия вместо пароля
)

// AuthTicket — одноразовый билет между двумя шагами входа (15 минут) или подтверждение действия (5 минут).
type AuthTicket struct {
	ID              uint   `gorm:"primaryKey"`
	TokenHash       string `gorm:"uniqueIndex;not null"`
	Kind            string `gorm:"size:16;not null"`
	Provider        string `gorm:"size:16"` // apple | google | email
	Subject         string `gorm:"size:255"`
	Email           string
	EmailTrusted    bool
	Name            string
	ClientID        string
	RefreshTokenEnc string `gorm:"type:text"`
	InviteToken     string
	UserID          uint `gorm:"index"` // link, reauth
	TokenVersion    int  // link, reauth: версия токена человека при выдаче — смена пароля гасит билет
	Attempts        int
	ExpiresAt       time.Time `gorm:"index;not null"`
	UsedAt          *time.Time
	CreatedAt       time.Time
}

// Назначение кода.
const (
	CodeSignin = "signin"
	CodeReauth = "reauth"
)

// EmailCode — 6-значный код из письма (10 минут, не больше 5 неверных попыток).
type EmailCode struct {
	ID          uint   `gorm:"primaryKey"`
	RequestHash string `gorm:"uniqueIndex;not null"` // номер запроса знает только тот, кто просил код
	Email       string `gorm:"index;not null"`
	Purpose     string `gorm:"size:16;not null"`
	CodeHash    string `gorm:"not null"`
	Attempts    int
	ExpiresAt   time.Time `gorm:"not null"`
	UsedAt      *time.Time
	CreatedAt   time.Time `gorm:"index"`
}

// AppleRevocation — отзыв доступа Apple после удаления аккаунта или отключения способа. Строка живёт до успеха.
type AppleRevocation struct {
	ID        uint   `gorm:"primaryKey"`
	ClientID  string `gorm:"not null"`
	TokenEnc  string `gorm:"type:text;not null"`
	Attempts  int
	NextAt    time.Time `gorm:"index"`
	CreatedAt time.Time
}
