package handlers

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/auth"
	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
)

// Языки интерфейса, которые есть в приложении (LOCALES в src/i18n/index.ts фронта).
var supportedLocales = map[string]bool{
	"en": true, "ru": true, "es": true, "fil": true, "id": true, "el": true, "uk": true, "ne": true, "si": true, "ar": true,
}

// defaultLocale — язык интерфейса по умолчанию: английский.
const defaultLocale = "en"

// pickLocale — язык, который клиент прислал при регистрации (уже выбран на устройстве),
// иначе английский.
func pickLocale(l string) string {
	if supportedLocales[l] {
		return l
	}
	return defaultLocale
}

func (h *AuthHandler) currentUser(c *gin.Context) (*models.User, bool) {
	userID, _ := c.Get(middleware.ContextKeyUserID)
	var user models.User
	if err := h.db.First(&user, userID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "user not found"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		}
		return nil, false
	}
	return &user, true
}

// UpdateMe — PATCH /auth/me {name?, locale?, analytics_off?}: имя, язык интерфейса и «Помогать улучшать приложение».
func (h *AuthHandler) UpdateMe(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	var body struct {
		Name         *string `json:"name"`
		Locale       *string `json:"locale"`
		AnalyticsOff *bool   `json:"analytics_off"`
		PolicySeen   *string `json:"policy_seen"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	updates := map[string]any{}
	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		if name == "" || utf8.RuneCountInString(name) > 60 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "name must be 1..60 characters"})
			return
		}
		updates["name"] = name
	}
	if body.Locale != nil {
		if !supportedLocales[*body.Locale] {
			c.JSON(http.StatusBadRequest, gin.H{"error": "unsupported locale"})
			return
		}
		updates["locale"] = *body.Locale
	}
	if body.AnalyticsOff != nil {
		updates["analytics_off"] = *body.AnalyticsOff
	}
	if body.PolicySeen != nil {
		if _, err := time.Parse("2006-01-02", *body.PolicySeen); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "policy_seen must be YYYY-MM-DD"})
			return
		}
		// Только вперёд: старое устройство со старой датой не возвращает уже прочитанное сообщение.
		if *body.PolicySeen > user.PolicySeen {
			updates["policy_seen"] = *body.PolicySeen
		}
	}
	before := user.Locale
	if len(updates) > 0 {
		err := h.db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(user).Updates(updates).Error; err != nil {
				return err
			}
			if _, ok := updates["name"]; !ok {
				return nil
			}
			return followAccountName(tx, user.ID)
		})
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			return
		}
		if body.AnalyticsOff != nil && *body.AnalyticsOff {
			analytics.Forget(user.ID) // выключил — из внешней витрины тоже уходим (своя app_events остаётся до удаления аккаунта)
		}
		if body.Locale != nil && *body.Locale != before {
			languageChanged(h.db, c, user.ID, before, *body.Locale)
		}
	}
	memberships, _ := h.loadMemberships(user.ID)
	c.JSON(http.StatusOK, gin.H{"user": user, "memberships": memberships})
}

// followAccountName — человек сменил своё имя: в домах, где он сам ведёт команду (владелец и админ), команда
// видит новое. Помощнику и модератору имя, которое админ дал в карточке («Бабушка»), остаётся; если админ не
// переименовывал, имени в команде нет вовсе и новое имя видно сразу.
func followAccountName(tx *gorm.DB, userID uint) error {
	return tx.Model(&models.Membership{}).
		Where("user_id = ? AND display_name <> '' AND status = ? AND role IN ?", userID, models.MembershipActive,
			[]models.Role{models.RoleOwner, models.RoleAdmin}).
		UpdateColumn("display_name", "").Error
}

// ChangePassword — POST /auth/password {current_password | reauth, new_password}.
// Без reauth нужен текущий пароль; у аккаунта без пароля (Apple, Google, код) так пароль задают впервые.
// Все остальные сессии пользователя выходят; текущая получает новую пару токенов.
func (h *AuthHandler) ChangePassword(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	var body struct {
		Current string `json:"current_password"`
		Reauth  string `json:"reauth"`
		New     string `json:"new_password" binding:"required,min=8"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "new password must be at least 8 characters"})
		return
	}
	conf := confirmation{Password: body.Current, Reauth: body.Reauth}
	if conf.empty() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "current password is required"})
		return
	}
	if !h.confirmed(c, user, conf) {
		return
	}
	hash, err := auth.HashPassword(body.New)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "hash error"})
		return
	}
	now := time.Now()
	var access, refresh string
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockUser(tx, user.ID); err != nil {
			return err
		}
		if err := sameUser(tx, user); err != nil {
			return err
		}
		if err := useReauth(tx, user, conf); err != nil {
			return err
		}
		if err := tx.Model(user).Updates(map[string]interface{}{
			"password_hash": hash, "token_version": gorm.Expr("token_version + 1")}).Error; err != nil {
			return err
		}
		// Незавершённую смену почты гасим: её мог запросить тот, кто знал старый пароль.
		if err := CancelPendingEmailChanges(tx, user.ID, now); err != nil {
			return err
		}
		if err := tx.Model(&models.RefreshToken{}).
			Where("user_id = ? AND revoked_at IS NULL", user.ID).
			Update("revoked_at", now).Error; err != nil {
			return err
		}
		// ИИ-приложения тоже: их мог подключить тот, кто знал старый пароль (MCP-58).
		if err := models.RevokeAllOAuthGrants(tx, user.ID); err != nil {
			return err
		}
		// Остальные входы кончились — и уведомления там. Этот продолжается новым входом: отпечатки прежних его
		// токенов (после выхода без сети их помнит телефон) закончить его не смогут. Его устройство переезжает.
		next, err := auth.NewSessionID()
		if err != nil {
			return err
		}
		if old := currentSessionID(c); old != "" {
			if err := tx.Model(&models.PushDevice{}).Where("user_id = ? AND session_id = ?", user.ID, old).
				UpdateColumn("session_id", next).Error; err != nil {
				return err
			}
		}
		if err := dropOtherDevices(tx, user.ID, next); err != nil {
			return err
		}
		access, refresh, err = issueTokens(tx, user.ID, next)
		return err
	})
	if errors.Is(err, errReauthGone) {
		reauthRequired(c)
		return
	}
	if errors.Is(err, errSessionEnded) { // пока проверяли, пароль сменили или сбросили — и этот вход кончился
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired token"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	mail.SendAsync(mail.PasswordChanged(user.Email, user.Locale, webOrigin(c)))
	c.JSON(http.StatusOK, gin.H{"access": access, "refresh": refresh})
}
