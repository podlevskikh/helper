package models

import "time"

// Role — роль участника в организации.
type Role string

const (
	RoleOwner   Role = "owner"
	RoleAdmin   Role = "admin"
	RoleManager Role = "manager"
	RoleHelper  Role = "helper"
)

// MembershipStatus — состояние членства.
type MembershipStatus string

const (
	MembershipInvited  MembershipStatus = "invited"
	MembershipActive   MembershipStatus = "active"
	MembershipDisabled MembershipStatus = "disabled"
)

// InviteStatus — состояние приглашения.
type InviteStatus string

const (
	InvitePending  InviteStatus = "pending"
	InviteAccepted InviteStatus = "accepted"
	InviteExpired  InviteStatus = "expired"
	InviteRevoked  InviteStatus = "revoked"
)

// User — глобальный аккаунт. Может состоять в нескольких организациях через Membership.
type User struct {
	ID           uint   `gorm:"primaryKey" json:"id"`
	Email        string `gorm:"uniqueIndex;not null" json:"email"`
	PasswordHash string `gorm:"not null" json:"-"` // bcrypt; пусто — пароля нет (Apple, Google, код); никогда не отдаём наружу
	Name         string `json:"name"`
	Phone        string `json:"phone,omitempty"` // задел под P1 (магик-ссылка/OTP)
	AvatarURL    string `json:"avatar_url,omitempty"`
	Locale       string `gorm:"default:'en'" json:"locale"`  // язык интерфейса, список — handlers.supportedLocales
	TokenVersion int    `gorm:"not null;default:0" json:"-"` // +1 при смене пароля — старые access-токены недействительны
	// EmailVerifiedAt — когда человек доказал, что почта его (ссылка из письма, код, Apple, Google).
	// Пусто — почту при регистрации никто не проверял: по ней одной аккаунт не связываем.
	EmailVerifiedAt *time.Time `json:"-"`
	// Метка рекламы, по которой человек пришёл и зарегистрировался (первое касание, utm_*): пишется один раз
	// в первые сутки аккаунта (POST /auth/attribution), живёт, пока жив аккаунт (политика: «Сайт и реклама»).
	FirstTouchSource   string `gorm:"type:varchar(64);not null;default:''" json:"-"`
	FirstTouchMedium   string `gorm:"type:varchar(64);not null;default:''" json:"-"`
	FirstTouchCampaign string `gorm:"type:varchar(64);not null;default:''" json:"-"`
	FirstTouchContent  string `gorm:"type:varchar(64);not null;default:''" json:"-"`
	// IsInternal — свой аккаунт (владелица, семья, демо-дом для App Review, тестовые): из метрик исключаем.
	// Ставится вручную SQL-запросом (scripts/metrics/README.md).
	IsInternal bool `gorm:"not null;default:false" json:"-"`
	// AnalyticsOff — человек выключил «Помогать улучшать приложение» (Настройки): его событий не пишем и наружу не шлём.
	AnalyticsOff bool `gorm:"not null;default:false" json:"analytics_off"`
	// PolicySeen — дата (ГГГГ-ММ-ДД) последней политики, о которой человек прочитал сообщение «Мы обновили политику»
	// (PolicyNotice во фронте). В аккаунте, а не на устройстве: отметил на телефоне — в браузере не спрашиваем снова.
	PolicySeen string    `gorm:"type:varchar(10);not null;default:''" json:"policy_seen"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Organization — арендатор. Корень изоляции данных (organization_id во всех доменных моделях).
type Organization struct {
	ID          uint   `gorm:"primaryKey" json:"id"`
	Name        string `gorm:"not null" json:"name"`
	OwnerUserID uint   `gorm:"index" json:"owner_user_id"`
	// Сколько задач высокой важности можно поставить на один день
	HighPriorityLimit int `gorm:"default:3" json:"high_priority_limit"`
	// Часовой пояс дома (IANA): по нему считаются «сегодня», план дня, напоминания и тихие часы
	Timezone string `gorm:"default:'Europe/Nicosia'" json:"timezone"`
	// С какого дня начинается неделя в ленте дней (ISO: 1 = Пн, 6 = Сб, 7 = Вс); 0 — по часовому поясу
	// (calendar.WeekStartFor: Залив и Иордания — с воскресенья).
	WeekStart int `gorm:"default:0" json:"week_start"`
	// Детской еде можно ставить пакеты запаса и детские части в морозилку (PRD автоплана 7). Включено во всех домах
	// после ответа специалиста 10.12.2026; false — выключатель на случай отката. KID_STOCK_ENABLED=1 — всем (KidStockOn).
	KidStockEnabled bool      `gorm:"not null;default:true" json:"kid_stock_enabled"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// Membership — связь User ↔ Organization с ролью. Через неё скоупятся все данные и проверяются права.
type Membership struct {
	ID             uint             `gorm:"primaryKey" json:"id"`
	UserID         uint             `gorm:"uniqueIndex:idx_user_org;not null" json:"user_id"`
	OrganizationID uint             `gorm:"uniqueIndex:idx_user_org;index;not null" json:"organization_id"`
	Role           Role             `gorm:"not null" json:"role"`
	Permissions    string           `gorm:"type:text" json:"permissions,omitempty"` // JSON-массив ключей разделов; в MVP пусто (права от роли)
	Status         MembershipStatus `gorm:"default:'active'" json:"status"`
	InvitedBy      *uint            `json:"invited_by,omitempty"`
	// DisplayName — как человека назвал админ в карточке («Бабушка»). Пусто — показываем имя из аккаунта.
	DisplayName string `gorm:"size:80" json:"display_name"`
	// Выходные и праздники (настраивает наниматель в карточке сотрудника)
	DaysOff             string `gorm:"default:'7'" json:"days_off"`                // ISO-дни недели через запятую: 1 = Пн … 7 = Вс
	HolidayCountry      string `gorm:"size:4;default:'CY'" json:"holiday_country"` // ISO-код страны праздников; "-" — без праздников
	VacationDaysPerYear int    `gorm:"default:24" json:"vacation_days_per_year"`   // рабочих дней отпуска в году
	// WorkStartedOn — с какого дня человек работает (ставит админ); nil — со дня вступления в команду.
	WorkStartedOn *time.Time `gorm:"type:date" json:"work_started_on,omitempty"`
	// HistoryFrom — с какого дня записываем дни без пропусков: вступил, вернулся, стал помощником.
	HistoryFrom *time.Time `gorm:"type:date" json:"-"`
	// Напоминание «настроить день нового помощника» (helper/docs/work/member-setup/PRD.md).
	// DaySetupFrom — когда человек вступил по приглашению; nil — пришёл раньше этой функции, не напоминаем.
	// DaysOffSetAt — выходные выбрали явно: в приглашении или на карточке. DaySetupHiddenAt — карточку на «Доме» закрыли.
	DaySetupFrom     *time.Time `json:"-"`
	DaysOffSetAt     *time.Time `json:"-"`
	DaySetupHiddenAt *time.Time `json:"-"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// Invite — приглашение в организацию (копируемая ссылка с токеном).
type Invite struct {
	ID             uint         `gorm:"primaryKey" json:"id"`
	OrganizationID uint         `gorm:"index;not null" json:"organization_id"`
	Email          string       `gorm:"index" json:"email"`
	Role           Role         `gorm:"not null" json:"role"`
	Name           string       `gorm:"size:80" json:"name"` // как админ назвал человека: подсказка имени в форме приглашения
	Token          string       `gorm:"uniqueIndex;not null" json:"token"`
	Status         InviteStatus `gorm:"default:'pending'" json:"status"`
	ExpiresAt      time.Time    `json:"expires_at"` // TTL 7 дней
	InvitedBy      uint         `json:"invited_by"`
	RoleSetBy      uint         `gorm:"not null;default:0" json:"-"` // кто поменял роль в готовой ссылке (0 — никто); уберут его — ссылка отзовётся, как и у автора
	// Ключ человека из плана онбординга («nanny»): вступив, он забирает несделанные задачи с этой меткой (Routine.AssigneeKey).
	Label string `gorm:"type:varchar(32);not null;default:''" json:"label"`
	// Выходные, выбранные в приглашении («6,7»; "" — без выходных); nil — по поясу дома.
	DaysOff *string `gorm:"type:varchar(16)" json:"-"`
	// Как человек последний раз открыл приглашение (метрика join_method): link | paste | manual; "" — не открывал.
	OpenedVia string    `gorm:"type:varchar(8);not null;default:''" json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// InviteEvent — журнал приглашения: кто и почему создал, продлил, поправил, отозвал ссылку, кто по ней вошёл.
// Только добавление; пишется в одной транзакции с самим изменением. Живёт, пока живёт приглашение
// (RunRetention, удаление дома). Ни токена, ни почты — только номера и причина.
type InviteEvent struct {
	ID             uint      `gorm:"primaryKey" json:"-"`
	InviteID       uint      `gorm:"index;not null" json:"-"`
	OrganizationID uint      `gorm:"index;not null" json:"-"`
	ActorUserID    *uint     `json:"-"` // кто сделал; пусто — сервер сам или аккаунт удалён
	Event          string    `gorm:"size:24;not null" json:"event"`
	Reason         string    `gorm:"size:32;not null;default:''" json:"reason,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

// События журнала приглашений.
const (
	InviteEventCreated  = "created"
	InviteEventExtended = "extended" // та же ссылка выдана ещё раз, срок продлён
	InviteEventUpdated  = "updated"  // поправили роль или имя; Reason — что именно
	InviteEventRevoked  = "revoked"  // Reason — почему (InviteRevoke*)
	InviteEventAccepted = "accepted" // по ссылке вошли
)

// Почему ссылку отозвали.
const (
	InviteRevokeManual         = "manual"           // админ нажал «Отозвать»
	InviteRevokeReplaced       = "replaced"         // админ снова пригласил того же, а после ссылки кого-то убрали из команды: выдана новая
	InviteRevokeJoinedDup      = "joined_duplicate" // человек вошёл по другой ссылке
	InviteRevokeInviterLeft    = "inviter_left"     // автора ссылки (или того, кто поменял роль) убрали из команды или он ушёл
	InviteRevokeAccountSecured = "account_secured"  // автор впервые подтвердил почту (Apple, Google, код, сброс пароля) или отменил смену почты: всё прежнее закрыто
	InviteRevokeAccountDeleted = "account_deleted"  // автор или приглашённый удалил аккаунт
)

// RefreshToken — серверный refresh-токен (хранится хэш) с ротацией и отзывом.
type RefreshToken struct {
	ID     uint `gorm:"primaryKey" json:"id"`
	UserID uint `gorm:"index;not null" json:"user_id"`
	// SessionID — вход: один и тот же у всех сменяющих друг друга токенов. Вход кончился — кончаются и уведомления
	// на его устройстве (PushDevice.SessionID). Пусто — вход начался до этой версии.
	SessionID string     `gorm:"type:varchar(32);index;not null;default:''" json:"-"`
	TokenHash string     `gorm:"uniqueIndex;not null" json:"-"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// PasswordReset — одноразовая ссылка «задать новый пароль» (хранится хэш, живёт 1 час).
type PasswordReset struct {
	ID        uint       `gorm:"primaryKey" json:"id"`
	UserID    uint       `gorm:"index;not null" json:"user_id"`
	TokenHash string     `gorm:"uniqueIndex;not null" json:"-"`
	ExpiresAt time.Time  `json:"expires_at"`
	UsedAt    *time.Time `json:"used_at,omitempty"`
	// InviteID — «Забыли пароль?» нажали на экране приглашения: после нового пароля вернёмся к нему. Само не принимает.
	InviteID  *uint     `json:"-"`
	CreatedAt time.Time `json:"created_at"`
}

// EmailChange — запрос на смену почты для входа. Почта меняется только после перехода по ссылке
// из письма на новый адрес (TokenHash). На старый адрес уходит уведомление со ссылкой отмены
// (CancelTokenHash). Токены хранятся хешем, ссылка живёт 24 часа, новый запрос гасит прежний.
type EmailChange struct {
	ID              uint       `gorm:"primaryKey" json:"id"`
	UserID          uint       `gorm:"index;not null" json:"user_id"`
	NewEmail        string     `gorm:"not null" json:"new_email"`
	TokenHash       string     `gorm:"uniqueIndex;not null" json:"-"`
	CancelTokenHash string     `gorm:"uniqueIndex;not null" json:"-"`
	ExpiresAt       time.Time  `json:"expires_at"`
	SentAt          time.Time  `json:"sent_at"`
	ConfirmedAt     *time.Time `json:"confirmed_at,omitempty"`
	CanceledAt      *time.Time `json:"canceled_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	// TokenVersion — версия токена пользователя на момент запроса. Подтверждение проходит, только если
	// она не изменилась: смена/сброс пароля, «это не я», выход везде гасят незавершённую смену почты.
	TokenVersion int `gorm:"not null;default:0" json:"-"`
	// SendCount — сколько писем со ссылкой ушло на новый адрес (запрос + «отправить ещё раз»).
	SendCount int `gorm:"not null;default:1" json:"-"`
	// Откат со старого адреса после подтверждения (ссылка в письме «почта изменена», 14 дней):
	// почта возвращается, все входы завершаются, пароль сбрасывается.
	OldEmail        string     `json:"-"`
	RevertTokenHash *string    `gorm:"uniqueIndex" json:"-"`
	RevertExpiresAt *time.Time `json:"-"`
	RevertedAt      *time.Time `json:"-"`
}

// IsInvitableRole — роли, которые выдаются приглашением или в карточке человека.
// Основной админ (owner) один на дом и появляется только при создании дома или передаче роли.
func IsInvitableRole(r Role) bool {
	return r == RoleAdmin || r == RoleManager || r == RoleHelper
}
