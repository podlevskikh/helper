package handlers

import (
	"net/http"
	"os"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/routines"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// NotificationsHandler — устройства для пушей и настройки уведомлений.
type NotificationsHandler struct {
	db *gorm.DB
	// Web — уведомления в браузере; nil — ключа VAPID нет (см. notify.WebPushFromEnv).
	Web *notify.WebPush
}

func NewNotificationsHandler(db *gorm.DB) *NotificationsHandler {
	return &NotificationsHandler{db: db}
}

type registerDeviceRequest struct {
	Token      string `json:"token"`
	Platform   string `json:"platform"`
	DeviceName string `json:"device_name"`
	Locale     string `json:"locale"`
	Timezone   string `json:"timezone"`
	AppVersion string `json:"app_version"`
	// Subscription — подписка браузера (platform: web, тогда token не нужен).
	Subscription *notify.WebSubscription `json:"subscription"`
}

// WebPushKey — GET /me/web-push: открытый ключ для подписки браузера; пусто — уведомлений в браузере нет.
func (h *NotificationsHandler) WebPushKey(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"public_key": h.Web.PublicKey()})
}

// checkDevice — что прислал клиент: токен Expo телефона или подписка браузера.
func (h *NotificationsHandler) checkDevice(req *registerDeviceRequest) (msg, code string) {
	if req.Platform == notify.PlatformWeb {
		if h.Web == nil {
			return "web push is off", "web_push_off"
		}
		if req.Subscription == nil {
			return "subscription required", ""
		}
		if err := h.Web.Check(req.Subscription); err != nil {
			return err.Error(), "bad_subscription"
		}
		req.Token = notify.WebToken(req.Subscription.Endpoint)
		return "", ""
	}
	if !strings.HasPrefix(req.Token, "ExponentPushToken[") && !strings.HasPrefix(req.Token, "ExpoPushToken[") {
		return "expo push token required", ""
	}
	if req.Platform != "ios" && req.Platform != "android" {
		return "platform must be ios, android or web", ""
	}
	return "", ""
}

// RegisterDevice — POST /me/devices. Токен один на устройство: если им уже
// пользовался другой аккаунт, устройство переходит к текущему.
func (h *NotificationsHandler) RegisterDevice(c *gin.Context) {
	var req registerDeviceRequest
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "expo push token required"})
		return
	}
	if msg, code := h.checkDevice(&req); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg, "code": code})
		return
	}
	uid := currentUserID(c)
	now := time.Now()
	var d models.PushDevice
	if h.db.Where("token = ?", req.Token).First(&d).Error != nil {
		d = models.PushDevice{Token: req.Token}
	} else if d.UserID != uid && (d.DisabledAt == nil || d.Platform == notify.PlatformWeb) && now.Sub(d.LastSeenAt) < 30*24*time.Hour {
		// Токен уже у другого активного пользователя: перехват запрещён. На общем телефоне приложение
		// при выходе отвязывает токен (DELETE /me/devices/:token), и тогда новый вход его заберёт.
		c.JSON(http.StatusConflict, gin.H{"error": "device registered to another account", "code": "device_taken"})
		return
	}
	d.UserID = uid
	d.Platform = req.Platform
	if s := req.Subscription; req.Platform == notify.PlatformWeb {
		d.Endpoint, d.P256dh, d.Auth = s.Endpoint, s.Keys.P256dh, s.Keys.Auth
	}
	d.DeviceName = clipStr(req.DeviceName, 80)
	d.Locale = clipStr(req.Locale, 16)
	d.Timezone = clipStr(req.Timezone, 64)
	d.AppVersion = clipStr(req.AppVersion, 32)
	d.LastSeenAt = now
	d.DisabledAt = nil
	if d.Platform == notify.PlatformWeb {
		d.DisabledAt = &now // не для Expo, см. models.PushDevice
	}
	if err := h.db.Save(&d).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if d.Platform == notify.PlatformWeb {
		// Каждая новая подписка — новая строка; забытые браузеры не копим.
		keep := h.db.Model(&models.PushDevice{}).Select("id").Where("user_id = ? AND platform = ?", uid, notify.PlatformWeb).
			Order("last_seen_at DESC, id DESC").Limit(notify.MaxWebDevices)
		h.db.Where("user_id = ? AND platform = ? AND id NOT IN (?)", uid, notify.PlatformWeb, keep).Delete(&models.PushDevice{})
	}
	c.JSON(http.StatusOK, gin.H{"id": d.ID, "token": d.Token})
}

// UnregisterDevice — DELETE /me/devices/:token (при выходе из аккаунта).
func (h *NotificationsHandler) UnregisterDevice(c *gin.Context) {
	h.db.Where("token = ? AND user_id = ?", c.Param("token"), currentUserID(c)).Delete(&models.PushDevice{})
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// GetPrefs — GET /orgs/:orgId/notification-prefs.
func (h *NotificationsHandler) GetPrefs(c *gin.Context) {
	m := middleware.MustMembership(c)
	var devices int64
	notify.ActiveDevices(h.db, h.Web != nil, m.UserID).Count(&devices)
	c.JSON(http.StatusOK, gin.H{
		"prefs":   notify.LoadPrefs(h.db, m.UserID, m.OrganizationID),
		"devices": devices,
	})
}

// UpdatePrefs — PUT /orgs/:orgId/notification-prefs (своё, прав не нужно).
func (h *NotificationsHandler) UpdatePrefs(c *gin.Context) {
	m := middleware.MustMembership(c)
	p := notify.LoadPrefs(h.db, m.UserID, m.OrganizationID)
	if err := c.ShouldBindJSON(&p); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if p.Disabled == nil {
		p.Disabled = []string{}
	}
	if err := p.Validate(); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := notify.SavePrefs(h.db, m.UserID, m.OrganizationID, p); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.GetPrefs(c)
}

// SendTest — POST /orgs/:orgId/notification-prefs/test: пробный пуш себе.
// Только вне продакшена (GIN_MODE != release) или при PUSH_TEST_ENABLED=1.
func (h *NotificationsHandler) SendTest(c *gin.Context) {
	if os.Getenv("GIN_MODE") == "release" && os.Getenv("PUSH_TEST_ENABLED") != "1" {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	m := middleware.MustMembership(c)
	notify.Enqueue(h.db, notify.Item{OrgID: m.OrganizationID, UserID: m.UserID, Kind: notify.KindTest})
	c.JSON(http.StatusAccepted, gin.H{"queued": true})
}

func clipStr(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

// EnsureDay достраивает день дома для пушей по времени: повторяющиеся задачи
// появляются в расписании, даже если сегодня приложение ещё никто не открывал.
func EnsureDay(db *gorm.DB) func(orgID uint, day time.Time) {
	return func(orgID uint, day time.Time) {
		if len(recurringFor(db, orgID, day)) == 0 && !routines.HasAny(db, orgID) {
			return
		}
		from, to := day.Add(-12*time.Hour), day.Add(12*time.Hour)
		var schedule models.DailySchedule
		if db.Where("organization_id = ? AND date >= ? AND date < ?", orgID, from, to).First(&schedule).Error != nil {
			var err error
			if schedule, err = models.EnsureDailySchedule(db, orgID, utcDay(day), false); err != nil {
				return
			}
		}
		materializeRecurring(db, orgID, &schedule, day)
		routines.MaterializeDay(db, orgID, &schedule, day)
	}
}
