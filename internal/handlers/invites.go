package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	netmail "net/mail"
	"os"
	"strconv"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/auth"
	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// InviteHandler обрабатывает создание и принятие инвайтов.
type InviteHandler struct {
	db *gorm.DB
}

func NewInviteHandler(db *gorm.DB) *InviteHandler {
	return &InviteHandler{db: db}
}

// --- helpers ---

func generateInviteToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// DefaultPublicAppURL — адрес веб-версии на проде, если ничего не задано.
// Когда подключим свой домен — PUBLIC_APP_URL=https://helperday.app/app (переменная или запечатанный секрет).
const DefaultPublicAppURL = "https://www.helperday.app/app"

// webOrigin — куда ведут ссылки в письмах и приглашениях.
// Только из доверенных источников: WEB_ORIGIN (первый адрес), PUBLIC_APP_URL, константа прода.
// Заголовки Host / X-Forwarded-* атакующий подставляет сам — по ним строим ссылку только для
// локального адреса (localhost), чтобы работали локальные проверки.
func webOrigin(c *gin.Context) string {
	if o := strings.TrimSpace(strings.Split(os.Getenv("WEB_ORIGIN"), ",")[0]); o != "" {
		return strings.TrimRight(o, "/")
	}
	if u := strings.TrimSpace(os.Getenv("PUBLIC_APP_URL")); u != "" {
		return strings.TrimRight(u, "/")
	}
	if c != nil && isLocalHost(c.Request.Host) {
		return "http://" + c.Request.Host + WebAppPrefix
	}
	return DefaultPublicAppURL
}

func isLocalHost(hostport string) bool {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".localhost")
}

// --- POST /orgs/:orgId/invites ---
// Требует Auth + OrgContext + RoleOwner-or-Admin.

type createInviteRequest struct {
	Email string      `json:"email"` // опционально
	Role  models.Role `json:"role" binding:"required"`
	Name  string      `json:"name"` // как человека зовут в команде; опционально
	// Онбординг: ключ человека из плана («nanny») — вступив, он заберёт задачи с этой меткой; выходные из формы приглашения.
	Label   string `json:"label"`
	DaysOff *[]int `json:"days_off"`
}

// inviteDaysOff — выходные из приглашения: ISO-дни без повторов, хотя бы один рабочий день. nil — не прислали.
func inviteDaysOff(days *[]int) (*string, bool) {
	if days == nil {
		return nil, true
	}
	seen := map[int]bool{}
	for _, d := range *days {
		if d < 1 || d > 7 || seen[d] {
			return nil, false
		}
		seen[d] = true
	}
	if len(seen) == 7 {
		return nil, false
	}
	v := calendar.FormatDaysOff(*days)
	return &v, true
}

func (h *InviteHandler) CreateInvite(c *gin.Context) {
	var req createInviteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	m := middleware.MustMembership(c)
	if !middleware.Can(m, middleware.CapManageTeam) {
		c.JSON(http.StatusForbidden, gin.H{"error": "only owner/admin can invite"})
		return
	}

	// Основного админа приглашением не назначить — только передать роль (transfer-ownership).
	if !models.IsInvitableRole(req.Role) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "role must be admin, manager or helper"})
		return
	}
	name, ok := cleanTeamName(req.Name)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name is too long"})
		return
	}

	if req.Label != "" && !planKeyRe.MatchString(req.Label) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "label: [a-z0-9_-]{1,32}", "code": "bad_label"})
		return
	}
	daysOff, ok := inviteDaysOff(req.DaysOff)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "days_off: 1 = Mon … 7 = Sun, no repeats, at least one working day", "code": "bad_days_off"})
		return
	}

	invite, created, err := h.createOrRenewInvite(m, req.Role, name, strings.ToLower(strings.TrimSpace(req.Email)), req.Label, daysOff)
	if errors.Is(err, errNotManager) {
		c.JSON(http.StatusForbidden, gin.H{"error": "only owner/admin can invite"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create invite"})
		return
	}
	status := http.StatusOK // такое приглашение уже ждёт ответа — отдаём ту же ссылку
	if created {
		status = http.StatusCreated
	}
	v := inviteView(c, *invite)
	v["token"] = invite.Token
	v["existing"] = !created
	c.JSON(status, v)
}

// inviteTTL — сколько действует ссылка.
const inviteTTL = 7 * 24 * time.Hour

// errNotManager — пока шёл запрос, человека убрали из команды или понизили.
var errNotManager = errors.New("not a team manager anymore")

// lockManager проверяет право вести команду ещё раз, внутри транзакции, и держит строку членства до её конца:
// убранный из команды (deactivateMember ждёт эту строку) не оставит после себя приглашений.
func lockManager(tx *gorm.DB, m *models.Membership) error {
	var now models.Membership
	err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Where("id = ? AND status = ?", m.ID, models.MembershipActive).First(&now).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && !middleware.Can(&now, middleware.CapManageTeam)) {
		return errNotManager
	}
	return err
}

// lockHome — вступления и создание приглашений одного дома идут по очереди: ни двойных ссылок, ни взаимных блокировок.
func lockHome(tx *gorm.DB, orgID uint) error {
	var org models.Organization
	return tx.Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).Select("id").First(&org, orgID).Error
}

// createOrRenewInvite — новое приглашение или уже ожидающее ответа с той же ролью и тем же человеком
// (имя без учёта регистра и почта), которое создал этот же админ: срок продлеваем, второй ссылки не заводим.
// Безымянные приглашения без почты не склеиваем — неизвестно, один ли это человек.
// Строка дома на время проверки заблокирована: двойное нажатие не создаст двух приглашений.
func (h *InviteHandler) createOrRenewInvite(m *models.Membership, role models.Role, name, email, label string, daysOff *string) (*models.Invite, bool, error) {
	var invite models.Invite
	created := false
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockHome(tx, m.OrganizationID); err != nil {
			return err
		}
		if err := lockManager(tx, m); err != nil {
			return err
		}
		now := time.Now()
		if name != "" || email != "" {
			// Чужие приглашения не переиспользуем: при уходе их автора из команды ссылка отзывается.
			same := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("organization_id = ? AND invited_by = ? AND status = ? AND expires_at > ?", m.OrganizationID, m.UserID, models.InvitePending, now).
				Where("role = ? AND LOWER(name) = LOWER(?) AND LOWER(email) = ?", role, name, email).
				Order("id DESC").Limit(1).Find(&invite)
			if same.Error != nil {
				return same.Error
			}
			if same.RowsAffected == 1 {
				// Кого-то убрали из команды уже после этой ссылки: убранного она не вернёт (joinHome),
				// поэтому заменяем её новой, а не отдаём нерабочую.
				var removed int64
				if err := tx.Model(&models.Membership{}).Where("organization_id = ? AND status = ? AND updated_at > ?",
					m.OrganizationID, models.MembershipDisabled, invite.CreatedAt).Count(&removed).Error; err != nil {
					return err
				}
				updates := map[string]any{"expires_at": now.Add(inviteTTL)}
				if label != "" {
					updates["label"] = label
				}
				if daysOff != nil {
					updates["days_off"] = *daysOff
				}
				if removed > 0 {
					updates = map[string]any{"status": models.InviteRevoked}
				}
				// Условие на статус: за это время приглашение могли принять.
				res := tx.Model(&models.Invite{}).Where("id = ? AND status = ?", invite.ID, models.InvitePending).Updates(updates)
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected == 1 {
					if removed == 0 {
						// Перечитываем: могли поменяться метка и выходные (онбординг), не только срок.
						if err := tx.First(&invite, invite.ID).Error; err != nil {
							return err
						}
						return logInviteEvent(tx, &invite, models.InviteEventExtended, "", m.UserID)
					}
					if err := logInviteEvent(tx, &invite, models.InviteEventRevoked, models.InviteRevokeReplaced, m.UserID); err != nil {
						return err
					}
				}
			}
		}
		token, err := generateInviteToken()
		if err != nil {
			return err
		}
		invite = models.Invite{
			OrganizationID: m.OrganizationID,
			Email:          email,
			Role:           role,
			Name:           name,
			Token:          token,
			Status:         models.InvitePending,
			ExpiresAt:      now.Add(inviteTTL),
			InvitedBy:      m.UserID,
			Label:          label,
			DaysOff:        daysOff,
		}
		created = true
		if err := tx.Create(&invite).Error; err != nil {
			return err
		}
		return logInviteEvent(tx, &invite, models.InviteEventCreated, "", m.UserID)
	})
	return &invite, created, err
}

// inviteView — приглашение в списке «Ждём» и в ответе на создание и правку.
func inviteView(c *gin.Context, inv models.Invite) gin.H {
	v := gin.H{
		"id": inv.ID, "email": inv.Email, "name": inv.Name, "role": inv.Role, "expires_at": inv.ExpiresAt, "created_at": inv.CreatedAt,
		"invited_by": inv.InvitedBy, // кто пригласил: в карточке видно, если это другой админ
		"invite_url": fmt.Sprintf("%s/invite?token=%s", webOrigin(c), inv.Token),
		"label":      inv.Label, // онбординг: чьи задачи человек заберёт («nanny»)
	}
	if inv.DaysOff != nil {
		v["days_off"] = daysOffList(*inv.DaysOff)
	}
	return v
}

// UpdateInvite — PATCH /orgs/:orgId/invites/:id {name?, role?} (manage_team): поправить имя или роль
// в ещё не принятом приглашении. Ссылка остаётся той же — второе приглашение создавать не нужно.
func (h *InviteHandler) UpdateInvite(c *gin.Context) {
	m := middleware.MustMembership(c)
	var body struct {
		Role *models.Role `json:"role"`
		Name *string      `json:"name"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || (body.Role == nil && body.Name == nil) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "role or name is required"})
		return
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "invite not found"})
		return
	}
	updates := map[string]any{}
	if body.Role != nil {
		if !models.IsInvitableRole(*body.Role) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "role must be admin, manager or helper", "code": "bad_role"})
			return
		}
		updates["role"] = *body.Role
		// За роль отвечает и тот, кто её поменял: уберут из команды его или автора — ссылка отзовётся (deactivateMember).
		updates["role_set_by"] = m.UserID
	}
	if body.Name != nil {
		name, ok := cleanTeamName(*body.Name)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "name is too long", "code": "name_too_long"})
			return
		}
		updates["name"] = name
	}
	// Только ожидающее: принятое меняют уже в карточке человека.
	var invite models.Invite
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockManager(tx, m); err != nil {
			return err
		}
		res := tx.Model(&models.Invite{}).
			Where("id = ? AND organization_id = ? AND status = ? AND expires_at > ?", id, m.OrganizationID, models.InvitePending, time.Now()).
			Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errInviteGone
		}
		if err := tx.First(&invite, id).Error; err != nil {
			return err
		}
		return logInviteEvent(tx, &invite, models.InviteEventUpdated, changedFields(body.Role != nil, body.Name != nil), m.UserID)
	})
	switch {
	case errors.Is(err, errNotManager):
		c.JSON(http.StatusForbidden, gin.H{"error": "only owner/admin can change invites"})
		return
	case errors.Is(err, errInviteGone):
		c.JSON(http.StatusNotFound, gin.H{"error": "invite not found"})
		return
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	c.JSON(http.StatusOK, inviteView(c, invite))
}

// changedFields — что поправили в приглашении (причина события updated).
func changedFields(role, name bool) string {
	switch {
	case role && name:
		return "role,name"
	case role:
		return "role"
	default:
		return "name"
	}
}

// --- GET /invites/:token (public) ---

func (h *InviteHandler) GetInvite(c *gin.Context) {
	token := c.Param("token")

	var invite models.Invite
	if err := h.db.Where("token = ?", token).First(&invite).Error; err != nil {
		inviteError(c, http.StatusNotFound, "invite_not_found", "invite not found")
		return
	}
	if deadInvite(c, &invite) {
		return
	}

	var org models.Organization
	h.db.First(&org, invite.OrganizationID)
	h.inviteOpened(c, &invite)

	c.JSON(http.StatusOK, gin.H{
		"org_name":        org.Name,
		"inviter_name":    inviterName(h.db, &invite), // «Анна зовёт вас помогать по дому»
		"organization_id": invite.OrganizationID,      // вошедший: «вы уже в этом доме» — по id, а не по названию
		"role":            invite.Role,
		"email":           invite.Email,
		"name":            invite.Name,
		"expires_at":      invite.ExpiresAt,
	})
}

// inviteOpened — метрика воронки помощника: приглашение открыли (invite_opened — один раз на приглашение) и как
// (?via=link | paste | manual; без параметра — link: старое приложение открывает экран только по ссылке).
// Способ последнего открытия уходит в invite_joined как join_method.
func (h *InviteHandler) inviteOpened(c *gin.Context, inv *models.Invite) {
	via := c.Query("via")
	if via != "paste" && via != "manual" {
		via = "link"
	}
	if inv.OpenedVia == via {
		return
	}
	res := h.db.Model(&models.Invite{}).Where("id = ? AND opened_via = ?", inv.ID, inv.OpenedVia).Update("opened_via", via)
	if res.Error != nil || res.RowsAffected == 0 || inv.OpenedVia != "" {
		inv.OpenedVia = via
		return
	}
	inv.OpenedVia = via
	trackEvent(h.db, eventWho{c: c, home: inv.OrganizationID, role: string(inv.Role), day: true}, "invite_opened",
		map[string]any{"role": string(inv.Role), "via": via})
}

// inviterName — как зовут позвавшего в этом доме (имя в команде, иначе из аккаунта); не в команде или нет имени — "".
func inviterName(db *gorm.DB, inv *models.Invite) string {
	var mb models.Membership
	if db.Where("organization_id = ? AND user_id = ? AND status = ?", inv.OrganizationID, inv.InvitedBy, models.MembershipActive).First(&mb).Error != nil {
		return ""
	}
	var u models.User
	if db.Select("id", "name").First(&u, inv.InvitedBy).Error != nil {
		return ""
	}
	return safeLine(strings.TrimSpace(memberView(mb, u).Name), 60)
}

// --- POST /invites/:token/accept ---

type acceptInviteRequest struct {
	Name     string `json:"name"`
	Email    string `json:"email"` // нужен, если в приглашении email не указан
	Password string `json:"password"`
	Locale   string `json:"locale"`
}

// errInviteGone — приглашение успели принять или отозвать, пока шёл запрос.
var errInviteGone = errors.New("invite gone")

// inviteError — ответ с машинным кодом: экран приглашения показывает по нему понятный текст.
func inviteError(c *gin.Context, status int, code, msg string) {
	c.JSON(status, gin.H{"error": msg, "code": code})
}

// deadInvite — по ссылке уже не войти: отвечает 410 и говорит почему (true — ответ отправлен).
// Причина и больше ничего: ни дома, ни имён — ссылку могли отозвать именно затем, чтобы их не видели.
// code прежний (invite_used): по нему судят приложения, которые причину не знают.
func deadInvite(c *gin.Context, inv *models.Invite) bool {
	reason := ""
	switch {
	case inv.Status == models.InviteAccepted:
		reason = "used"
	case inv.Status == models.InviteExpired, inv.Status == models.InvitePending && time.Now().After(inv.ExpiresAt):
		reason = "expired"
	case inv.Status != models.InvitePending:
		reason = "revoked"
	default:
		return false
	}
	// Ссылку открыли, а по ней уже не войти: в логе видно, какую и почему (журнал — в invite_events).
	log.Printf("invite_dead_link invite=%d org=%d reason=%s", inv.ID, inv.OrganizationID, reason)
	c.JSON(http.StatusGone, gin.H{"error": "invite expired or already used", "code": "invite_used", "reason": reason})
	return true
}

func (h *InviteHandler) AcceptInvite(c *gin.Context) {
	token := c.Param("token")

	var req acceptInviteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		inviteError(c, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		inviteError(c, http.StatusBadRequest, "name_required", "name is required")
		return
	}
	if len([]rune(req.Password)) < 8 {
		inviteError(c, http.StatusBadRequest, "password_too_short", "password must be at least 8 characters")
		return
	}

	var invite models.Invite
	if err := h.db.Where("token = ?", token).First(&invite).Error; err != nil {
		inviteError(c, http.StatusNotFound, "invite_not_found", "invite not found")
		return
	}
	if deadInvite(c, &invite) {
		return
	}

	// Email для входа: из приглашения, а если там пусто — тот, что ввёл сам приглашённый.
	email := invite.Email
	if email == "" {
		email = strings.ToLower(strings.TrimSpace(req.Email))
		if _, err := netmail.ParseAddress(email); err != nil || !strings.Contains(email, "@") || strings.ContainsAny(email, " <>") {
			inviteError(c, http.StatusBadRequest, "email_invalid", "a valid email is required")
			return
		}
	}

	// Уже есть аккаунт с этим email — присоединяем только с его паролем, чужой пароль не перезаписываем.
	var user models.User
	existing := h.db.Where("LOWER(email) = ?", email).First(&user).Error == nil
	if existing && auth.CheckPassword(req.Password, user.PasswordHash) != nil {
		inviteError(c, http.StatusConflict, "account_exists", "this email is already registered; use its password")
		return
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to hash password"})
		return
	}

	joined := false
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := claimInvite(tx, &invite); err != nil {
			return err
		}
		if existing {
			// Пароль проверили до замка: его могли сменить или сбросить.
			if err := lockUser(tx, user.ID); err != nil {
				return err
			}
			if err := sameUser(tx, &user); err != nil {
				return err
			}
		}
		if !existing {
			user = models.User{
				Email:        email,
				PasswordHash: hash,
				Name:         req.Name,
				Locale:       pickLocale(req.Locale),
			}
			if txErr := tx.Create(&user).Error; txErr != nil {
				return txErr
			}
		} else if strings.TrimSpace(user.Name) == "" {
			tx.Model(&user).Update("name", req.Name)
		}

		var err error
		if joined, err = joinHome(tx, &invite, user.ID); err != nil || joined {
			return err
		}
		return reopenInvite(tx, &invite)
	})
	if errors.Is(err, errInviteGone) {
		inviteError(c, http.StatusGone, "invite_used", "invite expired or already used")
		return
	}
	if errors.Is(err, errSessionEnded) {
		inviteError(c, http.StatusConflict, "account_exists", "this email is already registered; use its password")
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to accept invite"})
		return
	}
	if !existing {
		signupCompleted(c, h.db, user.ID, invite.OrganizationID, "invite", "password")
	}
	if joined {
		afterJoin(c, h.db, &invite, &user)
	}

	// Используем authHandler helper через прямой вызов
	ah := &AuthHandler{db: h.db}
	access, refreshToken, err := ah.signInChecked(&user)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to issue tokens"})
		return
	}
	memberships, _ := ah.loadMemberships(user.ID)
	c.JSON(http.StatusOK, acceptResponse{
		authResponse:   authResponse{Access: access, Refresh: refreshToken, User: &user, Memberships: memberships},
		OrganizationID: invite.OrganizationID,
	})
}

// acceptResponse — как вход, плюс дом, в который пригласили (его и открывает приложение).
type acceptResponse struct {
	authResponse
	OrganizationID uint `json:"organization_id"`
}

// JoinInvite — POST /invites/:token/join (вошедший): присоединиться к дому аккаунтом, в который уже вошли.
// Ни пароля, ни имени не нужно: кто присоединяется, говорит токен доступа. Приглашение на почту принимает
// только аккаунт с этой почтой. Кто уже в доме, приглашение не тратит и роль не меняет.
func (h *InviteHandler) JoinInvite(c *gin.Context) {
	ah := &AuthHandler{db: h.db}
	user, ok := ah.currentUser(c)
	if !ok {
		return
	}
	var invite models.Invite
	if err := h.db.Where("token = ?", c.Param("token")).First(&invite).Error; err != nil {
		inviteError(c, http.StatusNotFound, "invite_not_found", "invite not found")
		return
	}
	if deadInvite(c, &invite) {
		return
	}
	var member int64
	h.db.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ? AND status = ?",
		user.ID, invite.OrganizationID, models.MembershipActive).Count(&member)
	if member == 0 {
		if invite.Email != "" && !strings.EqualFold(invite.Email, user.Email) {
			inviteError(c, http.StatusForbidden, "invite_other_email", "this invite is for another email")
			return
		}
		joined := false
		err := h.db.Transaction(func(tx *gorm.DB) error {
			if err := claimInvite(tx, &invite); err != nil {
				return err
			}
			var err error
			if joined, err = joinHome(tx, &invite, user.ID); err != nil || joined {
				return err
			}
			return reopenInvite(tx, &invite)
		})
		if errors.Is(err, errInviteGone) {
			inviteError(c, http.StatusGone, "invite_used", "invite expired or already used")
			return
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to join"})
			return
		}
		if joined {
			afterJoin(c, h.db, &invite, user)
		}
	}
	memberships, err := ah.loadMemberships(user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"user": user, "memberships": memberships,
		"organization_id": invite.OrganizationID, "already_member": member > 0})
}

// claimInvite «забирает» приглашение одним условным UPDATE: два параллельных принятия или отзыв между
// проверкой и этой строкой не пройдут. Вызывать внутри транзакции.
func claimInvite(tx *gorm.DB, invite *models.Invite) error {
	if err := lockHome(tx, invite.OrganizationID); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errInviteGone
		}
		return err
	}
	claim := tx.Model(&models.Invite{}).
		Where("id = ? AND status = ? AND expires_at > ?", invite.ID, models.InvitePending, time.Now()).
		Update("status", models.InviteAccepted)
	if claim.Error != nil {
		return claim.Error
	}
	if claim.RowsAffected != 1 {
		return errInviteGone
	}
	// Роль и имя админ мог поправить, пока человек заполнял форму, — берём то, что в базе сейчас.
	return tx.First(invite, invite.ID).Error
}

// reopenInvite — человек и так в доме: забранное в этой транзакции приглашение снова ждёт того, кого звали.
func reopenInvite(tx *gorm.DB, invite *models.Invite) error {
	invite.Status = models.InvitePending
	return tx.Model(&models.Invite{}).Where("id = ?", invite.ID).Update("status", models.InvitePending).Error
}

// joinHome — человек вступает в дом по приглашению (уже забранному claimInvite).
// joined=false — он и так в доме.
func joinHome(tx *gorm.DB, invite *models.Invite, userID uint) (joined bool, err error) {
	var user models.User
	if err := tx.Select("id", "name", "email").First(&user, userID).Error; err != nil {
		return false, err
	}
	// Имя из приглашения — подсказка для формы, а не имя в команде: команда видит имя, которое человек указал
	// сам, пока админ не переименует его в карточке. Нет своего имени — берём из приглашения.
	if strings.TrimSpace(user.Name) == "" && invite.Name != "" {
		if err := tx.Model(&models.User{}).Where("id = ?", userID).Update("name", invite.Name).Error; err != nil {
			return false, err
		}
	}
	var existing models.Membership
	found := tx.Where("user_id = ? AND organization_id = ?", userID, invite.OrganizationID).First(&existing).Error == nil
	switch {
	case found && existing.Status == models.MembershipActive:
		// Уже в доме — роль не трогаем (иначе владелец, открыв ссылку «помощник», понизил бы себя сам;
		// роль меняют в «Команде»).
		return false, nil
	case found:
		// Ушедшего раньше — возвращаем с ролью из приглашения.
		// Убранного из команды возвращает только ссылка, созданная после этого.
		// Условие — в самой записи: за это время человека могли вернуть, передать ему дом или убрать снова.
		res := tx.Model(&models.Membership{}).
			Where("id = ? AND status <> ? AND updated_at <= ?", existing.ID, models.MembershipActive, invite.CreatedAt).
			Updates(map[string]interface{}{
				"role":   invite.Role,
				"status": models.MembershipActive,
			})
		if err = res.Error; err == nil && res.RowsAffected != 1 {
			return false, errInviteGone
		}
	default:
		// Выходной и страна праздников по умолчанию — по часовому поясу дома (Залив: пятница и праздники страны).
		var org models.Organization
		tx.Select("timezone").First(&org, invite.OrganizationID)
		now := time.Now()
		err = tx.Create(&models.Membership{
			DaySetupFrom:   &now, // новый человек: напоминаем настроить его день (day_setup.go)
			UserID:         userID,
			OrganizationID: invite.OrganizationID,
			Role:           invite.Role,
			Status:         models.MembershipActive,
			InvitedBy:      &invite.InvitedBy,
			DaysOff:        calendar.DefaultDaysOff(org.Timezone),
			HolidayCountry: calendar.DefaultCountryFor(org.Timezone),
		}).Error
	}
	if err != nil {
		return false, err
	}
	// Выходные, выбранные в приглашении (онбординг). UpdateColumn: Create подставил бы значение по умолчанию вместо
	// пустой строки, а updated_at решает, пустит ли ссылка убранного человека.
	// Выбрали их в приглашении — шаг «Выходные» в напоминании уже сделан.
	if invite.DaysOff != nil {
		if err := tx.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ?", userID, invite.OrganizationID).
			UpdateColumns(map[string]any{"days_off": *invite.DaysOff, "days_off_set_at": time.Now()}).Error; err != nil {
			return false, err
		}
	}
	// Задачи, которые ждали его с меткой («няня»), — его, в этой же транзакции.
	if err := takeLabelledTasks(tx, invite.OrganizationID, invite.Label, userID); err != nil {
		return false, err
	}
	if err := beginHistory(tx, invite.OrganizationID, userID); err != nil {
		return false, err
	}
	if err := logSetting(tx, models.DayEventJoined, invite.OrganizationID, userID, userID, "role", "", string(invite.Role)); err != nil {
		return false, err
	}
	if err := logInviteEvent(tx, invite, models.InviteEventAccepted, "", userID); err != nil {
		return false, err
	}
	if err := revokeDuplicates(tx, invite, user.Email, userID); err != nil {
		return false, err
	}
	// Имя и почта из приглашения были подсказкой для формы: человек в доме — они больше не нужны.
	return true, tx.Model(&models.Invite{}).Where("id = ?", invite.ID).UpdateColumns(map[string]any{"email": "", "name": ""}).Error
}

// revokeDuplicates — человек пришёл: остальные его приглашения в этот дом больше не ждут ответа.
// «Его» — на его почту или с тем же именем и той же ролью без почты (случайный дубль). Приглашения
// с другим именем или ролью не трогаем: это могут быть другие люди, отзывает их админ сам.
func revokeDuplicates(tx *gorm.DB, invite *models.Invite, email string, userID uint) error {
	_, err := revokeInvites(tx, models.InviteRevokeJoinedDup, userID,
		"organization_id = ? AND id <> ? AND (LOWER(email) = LOWER(?) OR (email = '' AND ? <> '' AND LOWER(name) = LOWER(?) AND role = ?))",
		invite.OrganizationID, invite.ID, email, invite.Name, invite.Name, invite.Role)
	return err
}

// afterJoin — пуш команде и приветственное письмо новому участнику.
func afterJoin(c *gin.Context, db *gorm.DB, invite *models.Invite, user *models.User) {
	notify.MemberJoined(db, invite.OrganizationID, user.ID)
	trackEvent(db, eventWho{c: c, user: user.ID, home: invite.OrganizationID, role: string(invite.Role), day: true},
		"invite_joined", map[string]any{"role": string(invite.Role), "join_method": joinMethod(invite.OpenedVia)})
	var org models.Organization
	db.First(&org, invite.OrganizationID)
	mail.SendAsync(mail.Welcome(user.Email, user.Locale, user.Name, org.Name, webOrigin(c), true))
}

// ListInvites — GET /orgs/:orgId/invites: отправленные, но ещё не принятые приглашения дома
// (чтобы наниматель видел, кого ждёт, и мог переслать ссылку или отозвать).
func (h *InviteHandler) ListInvites(c *gin.Context) {
	orgID := middleware.MustMembership(c).OrganizationID
	var invites []models.Invite
	h.db.Where("organization_id = ? AND status = ? AND expires_at > ?", orgID, models.InvitePending, time.Now()).
		Order("created_at DESC").Find(&invites)
	out := make([]gin.H, 0, len(invites))
	for _, inv := range invites {
		out = append(out, inviteView(c, inv))
	}
	c.JSON(http.StatusOK, out)
}

// RevokeInvite — DELETE /orgs/:orgId/invites/:id: ссылка перестаёт работать.
// В журнал пишется, кто отозвал (причина manual).
func (h *InviteHandler) RevokeInvite(c *gin.Context) {
	m := middleware.MustMembership(c)
	var revoked []models.Invite
	err := h.db.Transaction(func(tx *gorm.DB) error {
		var err error
		revoked, err = revokeInvites(tx, models.InviteRevokeManual, m.UserID, "id = ? AND organization_id = ?", middleware.ID(c, "id"), m.OrganizationID)
		return err
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	if len(revoked) == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "invite not found"})
		return
	}
	c.Status(http.StatusNoContent)
}
