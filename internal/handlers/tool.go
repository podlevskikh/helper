package handlers

import (
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/models"
)

// Анкета «Договорённости и первая неделя» (helperday.app/tool, PRD — docs/work/rules-tool/PRD.md фронта).
// Страница статическая (scripts/landing/tool.py); ответы живут в браузере и на сервер не приходят.
// Здесь: язык для /tool (QR на листе печатает короткий адрес), счётчик нажатий без людей и подписка на письма.

// toolHome — /tool и /tool/: английская страница или переадресация на язык человека, как на главной (siteHome).
// Метки (utm_*) сохраняются: по ним видно, откуда пришли — с листа, с листовки агентства.
func toolHome(root string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-cache")
		c.Header("Vary", "Accept-Language, Cookie")
		lang := ""
		if q := strings.ToLower(c.Query("lang")); isSiteLang(q) {
			lang = q
			rememberSiteLang(c, q)
		} else if v, err := c.Cookie(siteLangCookie); err == nil && isSiteLang(v) {
			lang = v
		} else {
			for _, l := range legalLangs(c.GetHeader("Accept-Language")) {
				if isSiteLang(l) {
					lang = l
					break
				}
			}
		}
		rest := withoutLang(c.Request.URL.RawQuery)
		if lang != "" && lang != "en" && isRegularFile(filepath.Join(root, lang, "tool", "index.html")) {
			c.Redirect(http.StatusFound, (&url.URL{Path: "/" + lang + "/tool/", RawQuery: rest}).String())
			return
		}
		if c.Request.URL.Path != "/tool/" {
			c.Redirect(http.StatusMovedPermanently, (&url.URL{Path: "/tool/", RawQuery: rest}).String())
			return
		}
		countLandingView(c, "en", "tool")
		c.File(filepath.Join(root, "tool", "index.html"))
	}
}

// Что считаем на анкете: начали, сохранили PDF, распечатали, отправили ссылку, открыли «Сделать живым планом»,
// ушли в приложение. Без людей и ответов: событие tool_clicked {event, lang}, время — до дня.
var toolEvents = map[string]bool{"start": true, "pdf": true, "print": true, "send": true, "plan": true, "app": true}

// ToolEvent — POST /tool/event {event, lang}. Всегда 204: счётчик не важнее страницы.
func ToolEvent(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<10)
		var req struct {
			Event string `json:"event"`
			Lang  string `json:"lang"`
		}
		ua := c.GetHeader("User-Agent")
		if c.ShouldBindJSON(&req) == nil && toolEvents[req.Event] && ua != "" && !botUA.MatchString(ua) && db != nil &&
			landingViewAllowed(time.Now()) {
			if !isSiteLang(req.Lang) {
				req.Lang = "en"
			}
			com := eventCommon(c, nil, 0) // до go: контекст запроса gin переиспользует
			go trackEvent(db, eventWho{day: true, common: &com}, "tool_clicked", map[string]any{"event": req.Event, "lang": req.Lang})
		}
		c.Status(http.StatusNoContent)
	}
}

var toolEmailRe = regexp.MustCompile(`^[^@\s<>"]{1,64}@[^@\s<>"]+\.[^@\s<>".]{2,}$`)

func toolPath(lang string) string {
	if lang == "en" {
		return "/tool/"
	}
	return "/" + lang + "/tool/"
}

// ToolSubscribe — POST /tool/subscribe {email, lang, consent}: письмо со ссылкой подтверждения (двойное согласие).
// 202 — приняли (и когда почта уже подписана: не говорим чужому, есть ли она у нас); 400 — нет согласия или адрес неверный.
func ToolSubscribe(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<10)
		var req struct {
			Email   string `json:"email"`
			Lang    string `json:"lang"`
			Consent bool   `json:"consent"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			bad(c, "bad_json", "invalid body")
			return
		}
		if !req.Consent {
			bad(c, "no_consent", "consent is required")
			return
		}
		email := strings.ToLower(strings.TrimSpace(req.Email))
		if len(email) > 254 || !toolEmailRe.MatchString(email) {
			bad(c, "bad_email", "invalid email")
			return
		}
		lang := strings.ToLower(req.Lang)
		if !isSiteLang(lang) {
			lang = "en"
		}
		token, err := generateInviteToken()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "token"})
			return
		}
		var s models.ToolSubscriber
		found := db.Where("email = ?", email).First(&s).Error == nil
		switch {
		case found && s.ConfirmedAt != nil:
			c.Status(http.StatusAccepted)
			return
		case found && time.Since(s.CreatedAt) < 10*time.Minute:
			// Письмо только что ушло: второе не шлём, чтобы адрес нельзя было засыпать письмами.
			c.Status(http.StatusAccepted)
			return
		case found:
			err = db.Model(&s).Updates(map[string]any{"token": token, "lang": lang, "created_at": time.Now()}).Error
		default:
			err = db.Create(&models.ToolSubscriber{Email: email, Lang: lang, Token: token}).Error
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			return
		}
		mail.SendAsync(mail.ToolConfirm(email, lang, siteOrigin(c)+"/tool/confirm?t="+token))
		c.Status(http.StatusAccepted)
	}
}

func toolPage(c *gin.Context, code int, lang, title, text, button, link string, form bool) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Robots-Tag", "noindex")
	c.Data(code, "text/html; charset=utf-8", []byte(mail.ToolPage(lang, title, text, button, link, form)))
}

func toolToken(c *gin.Context) string {
	t := c.Query("t")
	if t == "" {
		t = c.PostForm("t")
	}
	if len(t) != 48 {
		return ""
	}
	return t
}

// ToolConfirm — GET /tool/confirm?t=…: подписка подтверждена.
func ToolConfirm(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var s models.ToolSubscriber
		t := toolToken(c)
		if t == "" || db.Where("token = ?", t).First(&s).Error != nil {
			l := pageLang(c)
			toolPage(c, http.StatusNotFound, l, "tool.bad.title", "tool.bad.p1", "tool.back", toolPath(l), false)
			return
		}
		if s.ConfirmedAt == nil {
			now := time.Now()
			db.Model(&s).Update("confirmed_at", &now)
		}
		toolPage(c, http.StatusOK, s.Lang, "tool.ok.title", "tool.ok.p1", "tool.back", toolPath(s.Lang), false)
	}
}

// ToolUnsubscribe — GET /tool/unsubscribe?t=… показывает кнопку (почтовые программы сами открывают ссылки из писем),
// POST — удаляет почту совсем.
func ToolUnsubscribe(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var s models.ToolSubscriber
		t := toolToken(c)
		found := t != "" && db.Where("token = ?", t).First(&s).Error == nil
		l := pageLang(c)
		if found {
			l = s.Lang
		}
		if c.Request.Method == http.MethodGet && found {
			toolPage(c, http.StatusOK, l, "tool.unsub.title", "", "tool.unsub.btn", t, true)
			return
		}
		if found {
			db.Delete(&s)
		}
		// Уже удалена или ссылка чужая — результат тот же: писем не будет.
		toolPage(c, http.StatusOK, l, "tool.gone.title", "tool.gone.p1", "tool.back", toolPath(l), false)
	}
}

func pageLang(c *gin.Context) string {
	if v, err := c.Cookie(siteLangCookie); err == nil && isSiteLang(v) {
		return v
	}
	for _, l := range legalLangs(c.GetHeader("Accept-Language")) {
		if isSiteLang(l) {
			return l
		}
	}
	return "en"
}

// RunToolMail — раз в час на ведущем: письмо через неделю после подтверждения; неподтверждённые старше 7 дней — удалить.
func RunToolMail(db *gorm.DB) {
	if err := db.Where("confirmed_at IS NULL AND created_at < ?", time.Now().AddDate(0, 0, -7)).Delete(&models.ToolSubscriber{}).Error; err != nil {
		log.Printf("tool mail: retention: %v", err)
	}
	var due []models.ToolSubscriber
	db.Where("confirmed_at IS NOT NULL AND confirmed_at < ? AND week_sent_at IS NULL", time.Now().AddDate(0, 0, -7)).
		Order("id").Limit(200).Find(&due)
	site := siteOrigin(nil)
	for _, s := range due {
		now := time.Now()
		// Сначала отметка, потом письмо: упавшее письмо не повторится каждый час.
		if db.Model(&models.ToolSubscriber{}).Where("id = ? AND week_sent_at IS NULL", s.ID).Update("week_sent_at", &now).RowsAffected != 1 {
			continue
		}
		mail.SendAsync(mail.ToolWeek(s.Email, s.Lang, site+toolPath(s.Lang)+"?utm_source=email&utm_medium=week",
			site+"/tool/unsubscribe?t="+url.QueryEscape(s.Token)))
	}
}
