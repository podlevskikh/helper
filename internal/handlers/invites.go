package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	netmail "net/mail"
	"os"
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

	token, err := generateInviteToken()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate token"})
		return
	}

	email := strings.ToLower(strings.TrimSpace(req.Email))
	invite := models.Invite{
		OrganizationID: m.OrganizationID,
		Email:          email,
		Role:           req.Role,
		Name:           name,
		Token:          token,
		Status:         models.InvitePending,
		ExpiresAt:      time.Now().Add(7 * 24 * time.Hour),
		InvitedBy:      m.UserID,
	}
	if err := h.db.Create(&invite).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create invite"})
		return
	}

	inviteURL := fmt.Sprintf("%s/invite?token=%s", webOrigin(c), token)
	c.JSON(http.StatusCreated, gin.H{
		"invite_url": inviteURL,
		"token":      token,
		"expires_at": invite.ExpiresAt,
		"role":       invite.Role,
		"email":      invite.Email,
		"name":       invite.Name,
	})
}

// --- GET /invites/:token (public) ---

func (h *InviteHandler) GetInvite(c *gin.Context) {
	token := c.Param("token")

	var invite models.Invite
	if err := h.db.Where("token = ?", token).First(&invite).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "invite not found"})
		return
	}
	if invite.Status != models.InvitePending || time.Now().After(invite.ExpiresAt) {
		c.JSON(http.StatusGone, gin.H{"error": "invite expired or already used"})
		return
	}

	var org models.Organization
	h.db.First(&org, invite.OrganizationID)

	c.JSON(http.StatusOK, gin.H{
		"org_name":   org.Name,
		"role":       invite.Role,
		"email":      invite.Email,
		"name":       invite.Name,
		"expires_at": invite.ExpiresAt,
	})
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
	if invite.Status != models.InvitePending || time.Now().After(invite.ExpiresAt) {
		inviteError(c, http.StatusGone, "invite_used", "invite expired or already used")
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

	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := claimInvite(tx, &invite); err != nil {
			return err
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

		return joinHome(tx, &invite, user.ID)
	})
	if errors.Is(err, errInviteGone) {
		inviteError(c, http.StatusGone, "invite_used", "invite expired or already used")
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to accept invite"})
		return
	}
	afterJoin(c, h.db, &invite, &user)

	// Используем authHandler helper через прямой вызов
	ah := &AuthHandler{db: h.db}
	access, refreshToken, err := ah.issueTokenPair(user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to issue tokens"})
		return
	}
	memberships, _ := ah.loadMemberships(user.ID)
	c.JSON(http.StatusOK, authResponse{
		Access:      access,
		Refresh:     refreshToken,
		User:        &user,
		Memberships: memberships,
	})
}

// claimInvite «забирает» приглашение одним условным UPDATE: два параллельных принятия или отзыв между
// проверкой и этой строкой не пройдут. Вызывать внутри транзакции.
func claimInvite(tx *gorm.DB, invite *models.Invite) error {
	claim := tx.Model(&models.Invite{}).
		Where("id = ? AND status = ? AND expires_at > ?", invite.ID, models.InvitePending, time.Now()).
		Update("status", models.InviteAccepted)
	if claim.Error != nil {
		return claim.Error
	}
	if claim.RowsAffected != 1 {
		return errInviteGone
	}
	return nil
}

// joinHome — человек вступает в дом по приглашению (уже забранному claimInvite).
func joinHome(tx *gorm.DB, invite *models.Invite, userID uint) error {
	var existing models.Membership
	if tx.Where("user_id = ? AND organization_id = ?", userID, invite.OrganizationID).First(&existing).Error == nil {
		// Уже в доме — роль не трогаем (иначе владелец, открыв ссылку «помощник», понизил бы себя сам;
		// роль меняют в «Команде»). Ушедшего раньше — возвращаем с ролью из приглашения.
		// Убранного из команды возвращает только ссылка, созданная после этого.
		if existing.Status == models.MembershipActive {
			return nil
		}
		if invite.CreatedAt.Before(existing.UpdatedAt) {
			return errInviteGone
		}
		return tx.Model(&existing).Updates(map[string]interface{}{
			"role":         invite.Role,
			"status":       models.MembershipActive,
			"display_name": invite.Name,
		}).Error
	}
	// Выходной и страна праздников по умолчанию — по часовому поясу дома (Залив: пятница и праздники страны).
	var org models.Organization
	tx.Select("timezone").First(&org, invite.OrganizationID)
	return tx.Create(&models.Membership{
		UserID:         userID,
		OrganizationID: invite.OrganizationID,
		Role:           invite.Role,
		Status:         models.MembershipActive,
		InvitedBy:      &invite.InvitedBy,
		DisplayName:    invite.Name,
		DaysOff:        calendar.DefaultDaysOff(org.Timezone),
		HolidayCountry: calendar.DefaultCountryFor(org.Timezone),
	}).Error
}

// afterJoin — пуш команде и приветственное письмо новому участнику.
func afterJoin(c *gin.Context, db *gorm.DB, invite *models.Invite, user *models.User) {
	notify.MemberJoined(db, invite.OrganizationID, user.ID)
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
		out = append(out, gin.H{
			"id": inv.ID, "email": inv.Email, "name": inv.Name, "role": inv.Role, "expires_at": inv.ExpiresAt, "created_at": inv.CreatedAt,
			"invite_url": fmt.Sprintf("%s/invite?token=%s", webOrigin(c), inv.Token),
		})
	}
	c.JSON(http.StatusOK, out)
}

// RevokeInvite — DELETE /orgs/:orgId/invites/:id: ссылка перестаёт работать.
func (h *InviteHandler) RevokeInvite(c *gin.Context) {
	orgID := middleware.MustMembership(c).OrganizationID
	res := h.db.Model(&models.Invite{}).Where("id = ? AND organization_id = ? AND status = ?", c.Param("id"), orgID, models.InvitePending).
		Update("status", models.InviteRevoked)
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "invite not found"})
		return
	}
	c.Status(http.StatusNoContent)
}
