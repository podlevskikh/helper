package handlers

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/auth"
	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/models"
)

// Код из письма: 6 цифр, 10 минут, одноразовый, не больше 5 неверных попыток. Код проверяется вместе с номером
// запроса (его знает только тот, кто просил код) — чужие попытки не тратят ваши. Ответы не зависят от того,
// есть ли аккаунт с этой почтой: письмо уходит на любой адрес, лимиты — на адрес.

const (
	codeTTL         = 10 * time.Minute
	codeMaxAttempts = 5
	codePause       = time.Minute
	codesPerHour    = 5
	codesPerDay     = 10
)

// emailCodesEnabled — AUTH_EMAIL_CODE=1 и настроена почта (локально — письма в лог, MAIL_DEV_LOG=1).
func emailCodesEnabled() bool {
	return os.Getenv("AUTH_EMAIL_CODE") == "1" && (mail.Configured() || os.Getenv("MAIL_DEV_LOG") == "1")
}

func methodDisabled(c *gin.Context) {
	c.JSON(http.StatusNotFound, gin.H{"error": "this sign-in method is not available", "code": "method_disabled"})
}

// codeLimitKey — отпечаток адреса удалённого аккаунта: лимит писем помним, сам адрес — нет.
func codeLimitKey(email string) string { return "mac:" + auth.MAC("email-code-limit", email) }

func codeHash(requestHash, email, purpose, code string) string {
	return auth.MAC("email-code", requestHash, email, purpose, code)
}

// RequestCode — POST /auth/code {email, locale}.
func (h *AuthHandler) RequestCode(c *gin.Context) {
	if !emailCodesEnabled() {
		methodDisabled(c)
		return
	}
	var req struct {
		Email  string `json:"email" binding:"required"`
		Locale string `json:"locale"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request", "code": "bad_request"})
		return
	}
	email := validEmail(req.Email)
	if email == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid email", "code": "email_invalid"})
		return
	}
	h.sendCode(c, email, models.CodeSignin, pickLocale(req.Locale))
}

var errTooSoon = errors.New("too soon")
var errTooMany = errors.New("too many")

// sendCode создаёт код и отправляет письмо. Лимиты — на адрес и назначение, есть аккаунт или нет.
func (h *AuthHandler) sendCode(c *gin.Context, email, purpose, locale string) {
	if !emailCodesEnabled() {
		methodDisabled(c)
		return
	}
	defer padDuration(time.Now(), forgotMinDuration)
	raw, requestHash, err := newToken()
	n, err2 := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil || err2 != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "token error"})
		return
	}
	code := fmt.Sprintf("%06d", n.Int64())
	wait := codePause
	err = h.db.Transaction(func(tx *gorm.DB) error {
		// Одновременные запросы на один адрес — по очереди, иначе обойдут лимит.
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "email-code:"+purpose+":"+email).Error; err != nil {
			return err
		}
		now := time.Now()
		var sent []time.Time
		if err := tx.Model(&models.EmailCode{}).Where("email IN ? AND purpose = ? AND created_at > ?", []string{email, codeLimitKey(email)}, purpose, now.Add(-24*time.Hour)).
			Order("created_at DESC").Pluck("created_at", &sent).Error; err != nil {
			return err
		}
		if len(sent) > 0 && now.Sub(sent[0]) < codePause {
			wait = codePause - now.Sub(sent[0])
			return errTooSoon
		}
		hour := 0
		for _, t := range sent {
			if now.Sub(t) < time.Hour {
				hour++
			}
		}
		if hour >= codesPerHour || len(sent) >= codesPerDay {
			return errTooMany
		}
		return tx.Create(&models.EmailCode{RequestHash: requestHash, Email: email, Purpose: purpose,
			CodeHash: codeHash(requestHash, email, purpose, code), ExpiresAt: now.Add(codeTTL), CreatedAt: now}).Error
	})
	switch {
	case errors.Is(err, errTooSoon):
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "the code was just sent", "code": "too_soon", "retry_after": int(wait.Seconds()) + 1})
	case errors.Is(err, errTooMany):
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many codes for this address", "code": "too_many"})
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
	default:
		mail.SendAsync(mail.Code(email, locale, code, purpose == models.CodeReauth))
		c.JSON(http.StatusOK, gin.H{"request_id": raw, "expires_in": int(codeTTL.Seconds()), "resend_after": int(codePause.Seconds())})
	}
}

type codeVerifyRequest struct {
	RequestID   string `json:"request_id" binding:"required"`
	Code        string `json:"code"       binding:"required"`
	InviteToken string `json:"invite_token"`
	Name        string `json:"name"`
	Locale      string `json:"locale"`
}

// checkCode проверяет код и гасит его; при отказе сама отвечает. onlyEmail — код должен быть для этой почты.
func (h *AuthHandler) checkCode(c *gin.Context, req codeVerifyRequest, purpose, onlyEmail string) (email string, ok bool) {
	if !emailCodesEnabled() {
		methodDisabled(c)
		return "", false
	}
	requestHash := auth.HashToken(req.RequestID)
	live := func() *gorm.DB {
		return h.db.Model(&models.EmailCode{}).Where("request_hash = ? AND purpose = ? AND used_at IS NULL AND expires_at > ?", requestHash, purpose, time.Now())
	}
	// Попытка засчитывается до сравнения: параллельные запросы не дадут больше пяти.
	res := live().Where("attempts < ?", codeMaxAttempts).Update("attempts", gorm.Expr("attempts + 1"))
	var ec models.EmailCode
	if res.Error != nil || res.RowsAffected != 1 || h.db.Where("request_hash = ?", requestHash).First(&ec).Error != nil ||
		(onlyEmail != "" && ec.Email != onlyEmail) {
		c.JSON(http.StatusGone, gin.H{"error": "the code has expired", "code": "code_expired"})
		return "", false
	}
	code := strings.TrimSpace(req.Code)
	if subtle.ConstantTimeCompare([]byte(codeHash(requestHash, ec.Email, purpose, code)), []byte(ec.CodeHash)) != 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "wrong code", "code": "code_invalid", "attempts_left": codeMaxAttempts - ec.Attempts})
		return "", false
	}
	if res := live().Update("used_at", time.Now()); res.Error != nil || res.RowsAffected != 1 {
		c.JSON(http.StatusGone, gin.H{"error": "the code has expired", "code": "code_expired"})
		return "", false
	}
	return ec.Email, true
}

// VerifyCode — POST /auth/code/verify {request_id, code, invite_token?, name?, locale}: вход или следующий шаг.
func (h *AuthHandler) VerifyCode(c *gin.Context) {
	if !emailCodesEnabled() {
		methodDisabled(c)
		return
	}
	var req codeVerifyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request", "code": "bad_request"})
		return
	}
	// Приглашение проверяем до кода: истёкшая ссылка не должна съедать код.
	if _, ok := h.openInvite(c, req.InviteToken); !ok {
		return
	}
	email, ok := h.checkCode(c, req, models.CodeSignin, "")
	if !ok {
		return
	}
	h.resolve(c, proof{Provider: providerEmail, Email: email, Trusted: true}, req.InviteToken, req.Name, req.Locale)
}
