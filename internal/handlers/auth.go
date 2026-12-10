package handlers

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/auth"
	"podlevskikh/awesomeProject/internal/database"
	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/photostore"
	"podlevskikh/awesomeProject/internal/social"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// AuthHandler обрабатывает аутентификацию и управление сессиями.
type AuthHandler struct {
	db *gorm.DB
	// Social — вход через Apple и Google (nil — выключен).
	Social *social.Service
	// Photos — бакет фото рецептов: файлы удалённых домов (nil — фото выключены).
	Photos photostore.Store
}

func NewAuthHandler(db *gorm.DB) *AuthHandler {
	return &AuthHandler{db: db}
}

// refreshReuseGrace — повтор только что ротированного refresh-токена в эти секунды считаем потерянным ответом
// сети или второй вкладкой, а не кражей: цепочку входа не обрываем. Как RefreshGrace в internal/oauth.
const refreshReuseGrace = 30 * time.Second

// --- DTO ---

type registerRequest struct {
	Email    string `json:"email"    binding:"required,email"`
	Password string `json:"password" binding:"required,min=8"`
	OrgName  string `json:"org_name" binding:"required"`
	Name     string `json:"name"` // как к нанимателю обращаться; не задано — часть почты до @
	Locale   string `json:"locale"`
	Timezone string `json:"timezone"` // часовой пояс устройства (IANA) — станет часовым поясом дома
}

type loginRequest struct {
	Email    string `json:"email"    binding:"required,email"`
	Password string `json:"password" binding:"required"`
}

type refreshRequest struct {
	Refresh string `json:"refresh" binding:"required"`
}

// logoutRequest — токен или его отпечаток (SHA-256, hex). Отпечаток телефон хранит после выхода без сети и досылает
// потом: войти по нему нельзя, только закончить этот вход.
type logoutRequest struct {
	Refresh     string `json:"refresh"`
	RefreshHash string `json:"refresh_hash"`
}

type membershipView struct {
	ID             uint                    `json:"id"`
	OrganizationID uint                    `json:"organization_id"`
	OrgName        string                  `json:"org_name"`
	Role           models.Role             `json:"role"`
	Status         models.MembershipStatus `json:"status"`
	OwnerName      string                  `json:"owner_name"`   // основной админ — «Покинуть команду Анны?»
	DisplayName    string                  `json:"display_name"` // как человека назвал админ в этом доме; пусто — имя из аккаунта
}

type authResponse struct {
	Access      string           `json:"access"`
	Refresh     string           `json:"refresh"`
	User        *models.User     `json:"user"`
	Memberships []membershipView `json:"memberships"`
}

// --- helpers ---

// issueTokenPair — новый вход.
func (h *AuthHandler) issueTokenPair(userID uint) (accessToken, rawRefresh string, err error) {
	return issueTokens(h.db, userID, "")
}

// issueTokens — пара токенов: новый вход или продолжение входа sessionID.
func issueTokens(db *gorm.DB, userID uint, sessionID string) (accessToken, rawRefresh string, err error) {
	if sessionID == "" {
		if sessionID, err = auth.NewSessionID(); err != nil {
			return
		}
	}
	var u models.User
	if err = db.Select("id", "token_version").First(&u, userID).Error; err != nil {
		return
	}
	accessToken, err = auth.GenerateAccessToken(userID, u.TokenVersion, sessionID)
	if err != nil {
		return
	}
	var tokenHash string
	var expiresAt time.Time
	rawRefresh, tokenHash, expiresAt, err = auth.GenerateRefreshToken()
	if err != nil {
		return
	}
	rt := models.RefreshToken{
		UserID:    userID,
		SessionID: sessionID,
		TokenHash: tokenHash,
		ExpiresAt: expiresAt,
	}
	err = db.Create(&rt).Error
	return
}

// loadMemberships — дома человека в порядке вступления: первый открывается, если приложение не помнит последний.
func (h *AuthHandler) loadMemberships(userID uint) ([]membershipView, error) {
	var memberships []models.Membership
	if err := h.db.Where("user_id = ? AND status = ?", userID, models.MembershipActive).Order("id").Find(&memberships).Error; err != nil {
		return nil, err
	}
	views := make([]membershipView, 0, len(memberships))
	for _, m := range memberships {
		var org models.Organization
		h.db.First(&org, m.OrganizationID)
		views = append(views, membershipView{
			ID:             m.ID,
			OrganizationID: m.OrganizationID,
			OrgName:        org.Name,
			Role:           m.Role,
			Status:         m.Status,
			OwnerName:      h.ownerName(m.OrganizationID),
			DisplayName:    m.DisplayName,
		})
	}
	return views, nil
}

// ownerName — как зовут основного админа дома (имя в команде, иначе из аккаунта).
func (h *AuthHandler) ownerName(orgID uint) string {
	var o models.Membership
	if h.db.Where("organization_id = ? AND role = ? AND status = ?", orgID, models.RoleOwner, models.MembershipActive).First(&o).Error != nil {
		return ""
	}
	var u models.User
	h.db.First(&u, o.UserID)
	return memberView(o, u).Name
}

// --- handlers ---

// Register godoc
// POST /auth/register
// Body: {email, password, org_name}
// Создаёт User + Organization + owner Membership. Возвращает токены.
func (h *AuthHandler) Register(c *gin.Context) {
	var req registerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	orgName, ok := cleanHomeName(req.OrgName)
	if !ok {
		badHomeName(c)
		return
	}

	// Проверяем дубликат email
	var existing models.User
	if err := h.db.Where("email = ?", req.Email).First(&existing).Error; err == nil {
		c.JSON(http.StatusConflict, gin.H{"error": "email already registered"})
		return
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to hash password"})
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = strings.SplitN(req.Email, "@", 2)[0]
	}
	user := models.User{Email: req.Email, PasswordHash: hash, Name: name, Locale: pickLocale(req.Locale)}
	var org models.Organization
	// Транзакция: user + org + membership
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&user).Error; err != nil {
			return err
		}
		var err error
		org, err = createHome(tx, user.ID, orgName, req.Timezone)
		return err
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "registration failed"})
		return
	}

	access, refresh, err := h.issueTokenPair(user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to issue tokens"})
		return
	}
	memberships, _ := h.loadMemberships(user.ID)
	signupCompleted(c, h.db, user.ID, org.ID, "owner", "password")
	mail.SendAsync(mail.Welcome(user.Email, user.Locale, user.Name, org.Name, webOrigin(c), false))
	c.JSON(http.StatusCreated, authResponse{Access: access, Refresh: refresh, User: &user, Memberships: memberships})
}

// createHome — новый дом с основным админом. Вызывать внутри транзакции.
func createHome(tx *gorm.DB, userID uint, name, timezone string) (models.Organization, error) {
	org := models.Organization{Name: strings.TrimSpace(name), OwnerUserID: userID}
	if tz := strings.TrimSpace(timezone); tz != "" && len(tz) <= 64 {
		if _, err := time.LoadLocation(tz); err == nil {
			org.Timezone = tz
		}
	}
	if err := tx.Create(&org).Error; err != nil {
		return org, err
	}
	membership := models.Membership{
		UserID:         userID,
		OrganizationID: org.ID,
		Role:           models.RoleOwner,
		Status:         models.MembershipActive,
	}
	if err := tx.Create(&membership).Error; err != nil {
		return org, err
	}
	// Системные категории задач — сразу, а не после перезапуска сервера
	database.EnsureDefaultCategories(tx, org.ID)
	// Приёмов пищи по умолчанию больше нет: «Ритм дома» новый дом заполняет сам (типы блюд, рецепты, регулярные задачи).
	return org, nil
}

// Login godoc
// POST /auth/login
// Body: {email, password}
func (h *AuthHandler) Login(c *gin.Context) {
	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))

	var user models.User
	found := h.db.Where("email = ?", req.Email).First(&user).Error == nil
	hash := ""
	if found {
		hash = user.PasswordHash
	}
	// Одинаковое время и ответ для «нет такого email» и «неверный пароль».
	if err := auth.CheckPasswordTimingSafe(req.Password, hash); err != nil || !found {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid credentials"})
		return
	}

	access, refresh, err := h.signInChecked(&user)
	if errors.Is(err, errSessionEnded) { // пока проверяли, пароль сменили или сбросили
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid credentials"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to issue tokens"})
		return
	}
	memberships, _ := h.loadMemberships(user.ID)
	c.JSON(http.StatusOK, authResponse{Access: access, Refresh: refresh, User: &user, Memberships: memberships})
}

// Refresh godoc
// POST /auth/refresh
// Body: {refresh} — ротация: старый токен отзывается, выдаётся новая пара.
func (h *AuthHandler) Refresh(c *gin.Context) {
	var req refreshRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	hash := auth.HashToken(req.Refresh)
	var rt models.RefreshToken
	err := h.db.Where("token_hash = ? AND revoked_at IS NULL AND expires_at > ?", hash, time.Now()).First(&rt).Error
	if err != nil {
		// Токен недействителен. Если он есть в базе, но уже отозван (ротирован) — это повтор украденного токена:
		// обрываем всю цепочку входа, чтобы перестали работать и вор, и прежняя сессия (как в OAuth, oauth.go).
		// Но повтор только что ротированного токена в пределах grace — это потерянный ответ сети или вторая
		// вкладка со старым токеном, а не кража: отдаём 401, цепочку не трогаем (как RefreshGrace в oauth.go).
		var old models.RefreshToken
		if h.db.Where("token_hash = ?", hash).First(&old).Error == nil && old.RevokedAt != nil && old.SessionID != "" &&
			time.Since(*old.RevokedAt) > refreshReuseGrace {
			now := time.Now()
			h.db.Model(&models.RefreshToken{}).
				Where("session_id = ? AND revoked_at IS NULL", old.SessionID).
				Update("revoked_at", &now)
		}
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired refresh token"})
		return
	}

	// Отзываем старый токен условным UPDATE: два одновременных обновления не дадут двух пар. Отзыв всех входов
	// (смена пароля, почты) и выход идут по очереди с обновлением (lockUser): новый токен их не переживёт.
	// Вместе с выдачей нового: у входа нет мига без действующего токена (по нему живут уведомления).
	now := time.Now()
	var access, refresh string
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockUser(tx, rt.UserID); err != nil {
			return err
		}
		claim := tx.Model(&models.RefreshToken{}).Where("id = ? AND revoked_at IS NULL", rt.ID).Update("revoked_at", &now)
		if claim.Error != nil {
			return claim.Error
		}
		if claim.RowsAffected != 1 {
			return errSessionEnded
		}
		var err error
		access, refresh, err = issueTokens(tx, rt.UserID, rt.SessionID)
		return err
	})
	if errors.Is(err, errSessionEnded) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired refresh token"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to issue tokens"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"access": access, "refresh": refresh})
}

// Logout godoc
// POST /auth/logout
// Body: {refresh | refresh_hash} — заканчивает вход: токен отозван, уведомления на его устройстве кончились. Возвращает 204.
func (h *AuthHandler) Logout(c *gin.Context) {
	var req logoutRequest
	if err := c.ShouldBindJSON(&req); err != nil || (req.Refresh == "" && req.RefreshHash == "") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "refresh is required"})
		return
	}
	hash := req.RefreshHash
	if req.Refresh != "" {
		hash = auth.HashToken(req.Refresh)
	}
	if err := h.db.Transaction(func(tx *gorm.DB) error { return endSession(tx, hash, time.Now()) }); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	c.Status(http.StatusNoContent)
}

// Me godoc
// GET /auth/me — требует Auth middleware
func (h *AuthHandler) Me(c *gin.Context) {
	userID, _ := c.Get(middleware.ContextKeyUserID)

	var user models.User
	if err := h.db.First(&user, userID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "user not found"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		}
		return
	}

	memberships, _ := h.loadMemberships(user.ID)
	c.JSON(http.StatusOK, gin.H{"user": user, "memberships": memberships})
}
