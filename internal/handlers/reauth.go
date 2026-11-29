package handlers

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/auth"
	"podlevskikh/awesomeProject/internal/models"
)

// Подтверждение важных действий (удалить аккаунт, передать дом, сменить почту или пароль, способы входа):
// пароль или одноразовое подтверждение (reauth, 5 минут) через Apple, Google или код на почту аккаунта.

const reauthTTL = 5 * time.Minute

// confirmation — поля подтверждения в теле запроса.
type confirmation struct {
	Password string `json:"password"`
	Reauth   string `json:"reauth"`
}

func (b confirmation) empty() bool { return b.Password == "" && b.Reauth == "" }

var errReauthGone = errors.New("reauth gone")

func reauthRequired(c *gin.Context) {
	c.JSON(http.StatusForbidden, gin.H{"error": "confirm it's you again", "code": "reauth_required"})
}

func reauthQuery(db *gorm.DB, user *models.User, raw string) *gorm.DB {
	return db.Model(&models.AuthTicket{}).
		Where("token_hash = ? AND kind = ? AND user_id = ? AND token_version = ? AND used_at IS NULL AND expires_at > ?",
			auth.HashToken(raw), models.TicketReauth, user.ID, user.TokenVersion, time.Now())
}

// confirmed проверяет пароль или подтверждение; при отказе сама отвечает 403. Подтверждение здесь не гаснет —
// его гасит useReauth в транзакции действия: отказ по другой причине не заставит подтверждать заново.
func (h *AuthHandler) confirmed(c *gin.Context, user *models.User, b confirmation) bool {
	if b.Reauth != "" {
		var n int64
		if reauthQuery(h.db, user, b.Reauth).Count(&n); n == 1 {
			return true
		}
		reauthRequired(c)
		return false
	}
	if auth.CheckPasswordTimingSafe(b.Password, user.PasswordHash) == nil {
		return true
	}
	if user.PasswordHash == noPassword {
		reauthRequired(c)
		return false
	}
	c.JSON(http.StatusForbidden, gin.H{"error": "wrong password", "code": "wrong_password"})
	return false
}

// useReauth гасит подтверждение (условным UPDATE — два действия по одному не пройдут). Вызывать первым в транзакции.
func useReauth(tx *gorm.DB, user *models.User, b confirmation) error {
	if b.Reauth == "" {
		return nil
	}
	res := reauthQuery(tx, user, b.Reauth).Update("used_at", time.Now())
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errReauthGone
	}
	return nil
}

// issueReauth — выдать подтверждение.
func (h *AuthHandler) issueReauth(c *gin.Context, user *models.User) {
	raw, hash, err := newToken()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "token error"})
		return
	}
	t := models.AuthTicket{TokenHash: hash, Kind: models.TicketReauth, UserID: user.ID, TokenVersion: user.TokenVersion, ExpiresAt: time.Now().Add(reauthTTL)}
	if err := h.db.Create(&t).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"reauth": raw, "expires_in": int(reauthTTL.Seconds())})
}

// ReauthPassword — POST /auth/reauth/password {password}: подтверждение для действий в два шага (подключить Google на
// вебе: между шагами — переход к провайдеру, пароль хранить негде).
func (h *AuthHandler) ReauthPassword(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	var b struct {
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&b); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "password is required", "code": "bad_request"})
		return
	}
	if h.confirmed(c, user, confirmation{Password: b.Password}) {
		h.issueReauth(c, user)
	}
}

// ReauthSocial — POST /auth/reauth/social/:provider {id_token, nonce}: только привязанный способ.
func (h *AuthHandler) ReauthSocial(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	req, id, ok := h.verifySocial(c, http.StatusForbidden)
	if !ok || req == nil {
		return
	}
	var n int64
	h.db.Model(&models.UserIdentity{}).Where("user_id = ? AND provider = ? AND subject = ?", user.ID, id.Provider, id.Subject).Count(&n)
	if n != 1 {
		c.JSON(http.StatusForbidden, gin.H{"error": "this sign-in method belongs to another account", "code": "identity_mismatch"})
		return
	}
	h.issueReauth(c, user)
}

// ReauthCode — POST /auth/reauth/code: код на почту аккаунта.
func (h *AuthHandler) ReauthCode(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	h.sendCode(c, user.Email, models.CodeReauth, user.Locale)
}

// ReauthCodeVerify — POST /auth/reauth/code/verify {request_id, code}.
func (h *AuthHandler) ReauthCodeVerify(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	var req codeVerifyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request", "code": "bad_request"})
		return
	}
	if _, ok := h.checkCode(c, req, models.CodeReauth, user.Email); ok {
		h.issueReauth(c, user)
	}
}
