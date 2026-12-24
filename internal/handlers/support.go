package handlers

import (
	"errors"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/support"
)

// Чат поддержки «Написать нам» (docs/чат-поддержки/prd.md). Каждый видит только свою переписку: номер человека —
// из входа, номера чужих сообщений и загрузок не находятся.

type SupportHandler struct {
	db   *gorm.DB
	chat *support.Service
}

func NewSupportHandler(db *gorm.DB, chat *support.Service) *SupportHandler {
	return &SupportHandler{db: db, chat: chat}
}

func (h *SupportHandler) off(c *gin.Context) bool {
	if h.chat.On() {
		return false
	}
	c.JSON(http.StatusNotFound, gin.H{"error": "support chat is off", "code": "support_off"})
	return true
}

func supportFailed(c *gin.Context, err error) {
	status, code := http.StatusInternalServerError, "server_error"
	switch {
	case errors.Is(err, support.ErrText):
		status, code = http.StatusBadRequest, err.Error()
	case errors.Is(err, support.ErrPhoto):
		status, code = http.StatusBadRequest, err.Error()
	case errors.Is(err, support.ErrBadPhoto):
		status, code = http.StatusRequestEntityTooLarge, err.Error()
	case errors.Is(err, support.ErrPending):
		status, code = http.StatusConflict, err.Error()
	case errors.Is(err, support.ErrNoPhotos):
		status, code = http.StatusServiceUnavailable, err.Error()
	case errors.Is(err, support.ErrGone):
		status, code = http.StatusUnauthorized, err.Error()
	default:
		log.Printf("support: %v", err)
	}
	c.JSON(status, gin.H{"error": code, "code": code})
}

// Status — GET /me/support {on, photos, unread}: включён ли чат и сколько ответов не видели. Выключен — on: false.
func (h *SupportHandler) Status(c *gin.Context) {
	if !h.chat.On() {
		c.JSON(http.StatusOK, gin.H{"on": false, "photos": false, "unread": 0})
		return
	}
	n, err := h.chat.Unread(currentUserID(c))
	if err != nil {
		supportFailed(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"on": true, "photos": h.chat.Photos != nil, "unread": n})
}

// Thread — GET /me/support/thread?before=<id>: 50 сообщений, старые первыми.
func (h *SupportHandler) Thread(c *gin.Context) {
	if h.off(c) {
		return
	}
	before, err := strconv.ParseUint(c.DefaultQuery("before", "0"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad before", "code": "bad_input"})
		return
	}
	v, err := h.chat.Thread(c.Request.Context(), currentUserID(c), uint(before))
	if err != nil {
		supportFailed(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, v)
}

var clientIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

// Send — POST /me/support/messages {client_id, text, photos, kind, screens, platform, os, app_version}.
// 201 — сохранено; 200 — это сообщение уже было (повтор с тем же client_id).
func (h *SupportHandler) Send(c *gin.Context) {
	if h.off(c) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	var req struct {
		feedbackRequest
		Photos []string `json:"photos"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body (up to 32 KB)", "code": "invalid_body"})
		return
	}
	in := support.Incoming{ClientID: req.ClientID, Text: req.Text, Photos: req.Photos}
	if req.Kind == "week7" {
		in.Kind = "week7"
	}
	p, o, v, screens := feedbackContext(req.Platform, req.OS, req.AppVersion, req.Screens)
	in.Platform, in.OS, in.AppVersion, in.Screens = p, o, v, strings.Join(screens, " > ")
	sendSupport(c, h.db, h.chat, currentUserID(c), in, nil)
}

// sendSupport — общее для чата и формы сбоя. done — свой ответ вместо сообщения.
func sendSupport(c *gin.Context, db *gorm.DB, chat *support.Service, userID uint, in support.Incoming, done func(support.MessageView)) {
	if in.ClientID != "" && !clientIDRe.MatchString(in.ClientID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad client_id", "code": "bad_input"})
		return
	}
	home, role := eventHome(c, db, userID)
	if role == "" { // дом не назван или уже не его: роль — из первого дома
		var m models.Membership
		if db.Select("role").Where("user_id = ? AND status = ?", userID, models.MembershipActive).Order("id").Limit(1).Find(&m).Error == nil {
			role = string(m.Role)
		}
	}
	in.Role = role
	m, created, err := chat.Send(c.Request.Context(), userID, in)
	if err != nil {
		supportFailed(c, err)
		return
	}
	if created {
		kind := in.Kind
		if kind == "" {
			kind = "chat"
		}
		trackEvent(db, eventWho{c: c, user: userID, home: home, role: role}, "support_message_sent", map[string]any{"photos": len(in.Photos), "kind": kind})
	}
	if done != nil {
		done(support.MessageView{})
		return
	}
	v, err := chat.OneView(c.Request.Context(), userID, m)
	if err != nil {
		supportFailed(c, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	c.JSON(status, v)
}

// StartPhoto — POST /me/support/photos {bytes}: ссылка на запись JPEG на 5 минут и токен для сообщения.
func (h *SupportHandler) StartPhoto(c *gin.Context) {
	if h.off(c) {
		return
	}
	var req struct {
		Bytes int64 `json:"bytes"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bytes is required", "code": "bad_input"})
		return
	}
	token, url, err := h.chat.StartUpload(c.Request.Context(), currentUserID(c), req.Bytes)
	if err != nil {
		supportFailed(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"token": token, "url": url, "headers": gin.H{"Content-Type": "image/jpeg"}})
}

// Seen — POST /me/support/seen {last_id}: человек видит ответы до last_id. Ответ — сколько ещё не видел.
func (h *SupportHandler) Seen(c *gin.Context) {
	if h.off(c) {
		return
	}
	var req struct {
		LastID uint32 `json:"last_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.LastID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "last_id is required", "code": "bad_input"})
		return
	}
	user := currentUserID(c)
	n, err := h.chat.Seen(user, uint(req.LastID))
	if err != nil {
		supportFailed(c, err)
		return
	}
	if n > 0 {
		trackEvent(h.db, eventWho{c: c, user: user}, "support_reply_seen", map[string]any{"count": n})
	}
	left, err := h.chat.Unread(user)
	if err != nil {
		supportFailed(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"unread": left})
}

// SupportDelivered — событие «ответ доставлен» (время до ответа, метрика PRD).
func SupportDelivered(db *gorm.DB) func(userID, orgID uint, hours int, translated bool) {
	return func(userID, orgID uint, hours int, translated bool) {
		trackEvent(db, eventWho{user: userID, home: orgID, day: true}, "support_reply_sent", map[string]any{"hours": hours, "translated": translated})
	}
}

// SupportWebhook — POST /telegram/support/:secret. Неверный секрет — 404, как у несуществующего адреса. Чужие чаты и люди —
// 200 без действий. 500 — только если база не ответила: Telegram пришлёт обновление ещё раз.
func SupportWebhook(chat *support.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !chat.CheckSecrets(c.Param("secret"), c.GetHeader("X-Telegram-Bot-Api-Secret-Token")) {
			c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
			return
		}
		var u support.Update
		if err := c.ShouldBindJSON(&u); err != nil { // непонятное обновление: повтор не поможет
			c.Status(http.StatusOK)
			return
		}
		out, err := chat.Handle(u)
		if err != nil {
			log.Printf("support: вебхук: %v", err)
			c.Status(http.StatusInternalServerError)
			return
		}
		if out != nil {
			c.JSON(http.StatusOK, out)
			return
		}
		c.Status(http.StatusOK)
	}
}
