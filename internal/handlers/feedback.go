package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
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
	"podlevskikh/awesomeProject/internal/support"
)

// «Сообщить об ошибке» — письмо в поддержку; из приложения с чатом (chat: true) — сообщение в переписку (support.go).
// Письмо: у нас на сервере текст не остаётся: ни в базе, ни в журнале,
// ни в Sentry (в нём бывают личные данные); письмо проходит через почтовый сервис (Resend). Название дома и команда в письмо не попадают; почта — только
// если человек разрешил ответить.

const (
	feedbackMaxText    = 2000 // букв
	feedbackMaxScreens = 4
	feedbackSendLimit  = 10 * time.Second // приложение ждёт ответ 15 с
)

var (
	appVersionRe = regexp.MustCompile(`^[0-9A-Za-z.()+ -]{1,32}$`)
	screenRe     = regexp.MustCompile(`^/[A-Za-z0-9/_:.+\[\]-]*$`)
	osRe         = regexp.MustCompile(`^[A-Za-z0-9., -]{1,60}$`)
)

type feedbackRequest struct {
	Text       string   `json:"text"`
	Reply      bool     `json:"reply"`
	Screens    []string `json:"screens"`
	Platform   string   `json:"platform"`
	OS         string   `json:"os"`
	AppVersion string   `json:"app_version"`
	// Откуда письмо: "" — «Сообщить об ошибке», "week7" — «Чего не хватило?» с карточки седьмого дня (онбординг).
	Kind string `json:"kind"`
	// Chat — приложение умеет чат поддержки: сообщение уходит в переписку, ответ придёт туда. Без него — письмо, как раньше.
	Chat     bool   `json:"chat"`
	ClientID string `json:"client_id"`
}

// feedbackContext — что приложение рассказало о себе, проверенное: версия, система, экраны.
func feedbackContext(platform, osName, version string, screens []string) (p, o, v string, s []string) {
	p = cut(platform, 16)
	switch p {
	case "ios", "android", "web":
	default:
		p = "other"
	}
	if v = strings.TrimSpace(version); !appVersionRe.MatchString(v) {
		v = "?"
	}
	if o = strings.TrimSpace(osName); !osRe.MatchString(o) {
		o = "?"
	}
	s = make([]string, 0, feedbackMaxScreens)
	for _, x := range screens {
		if len(s) == feedbackMaxScreens {
			break
		}
		if x = observability.RouteTemplate(cut(x, 100)); screenRe.MatchString(x) {
			s = append(s, x)
		}
	}
	return p, o, v, s
}

// safeLine — короткое значение для строки письма: без управляющих и невидимых символов и разрывов строк
// (в том числе U+2028, U+202E), не длиннее n букв.
func safeLine(s string, n int) string {
	return cut(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, s), n)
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
// больше 16 КБ; 429 — пределы в router.go; 503 — почта не настроена или не приняла письмо; 504 — не ответила вовремя.
func SendFeedback(db *gorm.DB, chat *support.Service) gin.HandlerFunc {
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

		platform, osName, version, screens := feedbackContext(req.Platform, req.OS, req.AppVersion, req.Screens)
		if req.Chat && chat.On() {
			kind := "crash"
			if req.Kind == "week7" {
				kind = "week7"
			}
			sendSupport(c, db, chat, user.ID, support.Incoming{ClientID: req.ClientID, Text: text, Kind: kind,
				Platform: platform, OS: osName, AppVersion: version, Screens: strings.Join(screens, " > ")}, func(support.MessageView) {
				c.Status(http.StatusNoContent)
			})
			return
		}

		answer := "нет"
		subject, about := "Сообщение об ошибке", "Что случилось"
		if req.Kind == "week7" {
			subject, about = "Чего не хватило", "Чего не хватило"
		}
		m := mail.Message{To: mail.SupportAddress(), Subject: fmt.Sprintf("%s: %s %s", subject, platform, version)}
		if req.Reply && user.Email != "" {
			m.ReplyTo, answer = user.Email, "да, "+safeLine(user.Email, 254)
			if user.EmailVerifiedAt == nil {
				answer += " (почта не подтверждена)"
			}
		}
		// Сначала только то, что знает сервер; имя, экраны и текст — со слов человека и приложения, ниже и в кавычках:
		// подделать верхние строки ими нельзя.
		m.Text = fmt.Sprintf("Аккаунт: %d\nМожно ответить: %s\n\n"+
			"Со слов приложения (проверить нельзя):\nИмя: %q\nВерсия: %s %s, %s\nПоследние экраны: %s\n\n"+
			"%s, со слов человека:\n%s\n",
			user.ID, answer, safeLine(user.Name, 60), platform, version, osName, strings.Join(screens, " > "), about, text)

		if err := mail.SendWithin(m, feedbackSendLimit); err != nil {
			log.Printf("feedback: письмо не ушло: %s", mail.SafeError(err))
			status := http.StatusServiceUnavailable // попытка не засчитывается
			if errors.Is(err, mail.ErrTimeout) {
				status = http.StatusGatewayTimeout // письмо ещё может уйти — засчитывается
			}
			c.JSON(status, gin.H{"error": "mail unavailable", "code": "mail_unavailable"})
			return
		}
		// Сколько пишут в поддержку и откуда (ANL-34): без текста, только вид письма.
		kind := "problem"
		if req.Kind == "week7" {
			kind = "week7"
		}
		trackEvent(db, eventWho{c: c, user: user.ID}, "problem_reported", map[string]any{"kind": kind})
		c.Status(http.StatusNoContent)
	}
}
