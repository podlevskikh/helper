package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/observability"
)

// «Сообщить об ошибке» — письмо в поддержку. Нигде, кроме почты, текст не остаётся: ни в базе, ни в журнале,
// ни в Sentry (в нём бывают личные данные). Название дома и команда в письмо не попадают; почта — только
// если человек разрешил ответить.

const (
	feedbackMaxText    = 2000 // букв
	feedbackMaxScreens = 4
	feedbackSendLimit  = 10 * time.Second // приложение ждёт ответ 15 с
)

var appVersionRe = regexp.MustCompile(`^[0-9A-Za-z.()+ -]{1,32}$`)

type feedbackRequest struct {
	Text       string   `json:"text"`
	Reply      bool     `json:"reply"`
	Screens    []string `json:"screens"`
	Platform   string   `json:"platform"`
	OS         string   `json:"os"`
	AppVersion string   `json:"app_version"`
}

// supportAddress — куда приходят сообщения.
func supportAddress() string {
	if a := strings.TrimSpace(os.Getenv("SUPPORT_EMAIL")); a != "" {
		return a
	}
	return "support@helperday.app"
}

// plainText — без управляющих символов, кроме переводов строк.
func plainText(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r != '\n' && (unicode.IsControl(r) || r == utf8.RuneError) {
			return -1
		}
		return r
	}, s))
}

// SendFeedback — POST /me/feedback. 204 — письмо принято почтой; 400 — нет текста, он длиннее 2000 букв или тело
// больше 16 КБ; 503 — почта не настроена или не приняла письмо.
func SendFeedback(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		var req feedbackRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body (up to 16 KB)", "code": "invalid_body"})
			return
		}
		text := plainText(req.Text)
		if text == "" || utf8.RuneCountInString(text) > feedbackMaxText {
			c.JSON(http.StatusBadRequest, gin.H{"error": "text required (up to 2000 characters)", "code": "invalid_text"})
			return
		}
		userID, _ := c.Get(middleware.ContextKeyUserID)
		var user models.User
		if err := db.First(&user, userID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(http.StatusUnauthorized, gin.H{"error": "user not found"})
			} else {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			}
			return
		}

		platform := cut(req.Platform, 16)
		switch platform {
		case "ios", "android", "web":
		default:
			platform = "other"
		}
		version := strings.TrimSpace(req.AppVersion)
		if !appVersionRe.MatchString(version) {
			version = "?"
		}
		screens := make([]string, 0, feedbackMaxScreens)
		for _, s := range req.Screens {
			if len(screens) == feedbackMaxScreens {
				break
			}
			if s = observability.OneLine(observability.RouteTemplate(cut(s, 100))); s != "" {
				screens = append(screens, s)
			}
		}

		answer := "нет"
		m := mail.Message{To: supportAddress(), Subject: fmt.Sprintf("Сообщение об ошибке: %s %s", platform, version)}
		if req.Reply && user.Email != "" {
			m.ReplyTo, answer = user.Email, "да, "+user.Email
		}
		// Служебное — сверху, текст человека — в конце: он не может подделать то, что выше.
		m.Text = fmt.Sprintf("От: %s (аккаунт %d)\nМожно ответить: %s\nПриложение: %s %s, %s\nПоследние экраны: %s\n\nЧто случилось:\n%s\n",
			observability.OneLine(user.Name), user.ID, answer, platform, version,
			observability.OneLine(cut(req.OS, 60)), strings.Join(screens, " → "), text)

		if err := mail.SendWithin(m, feedbackSendLimit); err != nil {
			log.Printf("feedback: письмо не ушло: %s", mail.SafeError(err))
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "mail unavailable", "code": "mail_unavailable"})
			return
		}
		c.Status(http.StatusNoContent)
	}
}
