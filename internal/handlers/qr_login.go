package handlers

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"log"
	"math"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/auth"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
)

// Вход на сайт по QR-коду из приложения (docs/вход-по-qr/prd.md, разделы 7–9).
//
// Сайт создаёт запрос (POST /auth/qr) и показывает QR со ссылкой <сайт>/app/qr#<код>: код после #, в журналы
// серверов он не попадает. У вкладки свой секрет опроса, которого в QR нет: вход получит только она, а не тот,
// кто сфотографировал код. Приложение открывает ссылку и отправляет код (scan), человек нажимает «Войти» (approve),
// сайт при следующем опросе один раз получает токены. Сроки: QR — 60 с, подтверждение — 2 мин, забрать вход — 60 с.
// Код и секрет хранятся только отпечатком. Включение — QR_LOGIN_ENABLED=1.

const (
	qrPendingTTL       = 60 * time.Second
	qrApproveTTL       = 2 * time.Minute
	qrCollectTTL       = 60 * time.Second
	qrApprovalsPerHour = 10 // подтверждённых входов по QR на аккаунт за час (подсунутая ссылка, PRD §8)
	qrLivePerAddress   = 20 // одновременно ждущих QR с одного адреса: вкладке нужен один
)

func qrLoginEnabled() bool { return os.Getenv("QR_LOGIN_ENABLED") == "1" }

var (
	qrIDRe   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	qrCodeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`) // 128 бит, base64url без «=»
)

func qrError(c *gin.Context, status int, code, msg string) {
	c.Set(qrFailKey, code)
	c.JSON(status, gin.H{"error": msg, "code": code})
}

// qrFailKey — код отказа в контексте запроса: trackQRFail пишет его в qr_login_failed.
const qrFailKey = "qr_fail"

// trackQRFail — отказ приложению при открытии или подтверждении кода (ANL-34): stage scan | approve,
// reason — код без приставки qr_ (expired, used, invalid, too_many, native_only, session_ended). Вызывать через defer.
func (h *AuthHandler) trackQRFail(c *gin.Context, stage string) {
	v, ok := c.Get(qrFailKey)
	code, _ := v.(string)
	if !ok || code == "" {
		return
	}
	trackEvent(h.db, eventWho{c: c}, "qr_login_failed", map[string]any{"stage": stage, "reason": strings.TrimPrefix(code, "qr_")})
}

func qrInvalid(c *gin.Context) { qrError(c, http.StatusNotFound, "qr_invalid", "unknown sign-in code") }
func qrExpired(c *gin.Context) {
	qrError(c, http.StatusGone, "qr_expired", "the sign-in code has expired")
}
func qrUsed(c *gin.Context) {
	qrError(c, http.StatusConflict, "qr_used", "the sign-in code was already used")
}

// secondsLeft — сколько целых секунд до срока (не меньше 1: срок ещё не вышел).
func secondsLeft(deadline, now time.Time) int {
	return max(1, int(math.Ceil(deadline.Sub(now).Seconds())))
}

// CreateQR — POST /auth/qr (сайт, без входа): новый запрос входа → {id, qr_url, poll_secret, expires_in}.
func (h *AuthHandler) CreateQR(c *gin.Context) {
	if !qrLoginEnabled() {
		methodDisabled(c)
		return
	}
	c.Header("Cache-Control", "no-store")
	now := clock.Now()
	ip := middleware.ClientKey(c)
	var live int64
	if err := h.db.Model(&models.QRLogin{}).Where("ip = ? AND status = ? AND expires_at > ?", ip, models.QRPending, now).
		Count(&live).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	if live >= qrLivePerAddress {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many sign-in requests", "code": "rate_limited", "retry_after": int(qrPendingTTL.Seconds())})
		return
	}
	b := make([]byte, 16)
	id, err := auth.NewSessionID()
	secret, pollHash, err2 := newToken()
	_, err3 := rand.Read(b)
	if err != nil || err2 != nil || err3 != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "token error"})
		return
	}
	code := base64.RawURLEncoding.EncodeToString(b)
	browser, osName := parseUserAgent(c.GetHeader("User-Agent"))
	row := models.QRLogin{ID: id, CodeHash: auth.HashToken(code), PollHash: pollHash, Status: models.QRPending,
		Browser: browser, OS: osName, IP: ip, CreatedAt: now, ExpiresAt: now.Add(qrPendingTTL)}
	if err := h.db.Create(&row).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": id, "qr_url": webOrigin(c) + "/qr#" + code, "poll_secret": secret,
		"expires_in": int(qrPendingTTL.Seconds())})
}

// PollQR — GET /auth/qr/:id, заголовок X-QR-Secret (сайт опрашивает раз в 2 с). Неизвестный номер и неверный
// секрет — одинаковый 404. При «approved» — вход, один раз: следующий опрос получит «expired».
func (h *AuthHandler) PollQR(c *gin.Context) {
	if !qrLoginEnabled() {
		methodDisabled(c)
		return
	}
	c.Header("Cache-Control", "no-store")
	id := c.Params.ByName("id") // случайная строка, не номер строки (middleware.textIDs): проверяем шаблоном
	secret := c.GetHeader("X-QR-Secret")
	var row models.QRLogin
	found := qrIDRe.MatchString(id) && h.db.Where("id = ?", id).Take(&row).Error == nil
	if subtle.ConstantTimeCompare([]byte(auth.HashToken(secret)), []byte(row.PollHash)) != 1 || !found || secret == "" {
		qrError(c, http.StatusNotFound, "qr_not_found", "sign-in request not found")
		return
	}
	now := clock.Now()
	live := now.Before(row.ExpiresAt)
	switch {
	case row.Status == models.QRPending && live:
		c.JSON(http.StatusOK, gin.H{"status": models.QRPending, "expires_in": secondsLeft(row.ExpiresAt, now)})
	case row.Status == models.QRScanned && live && row.UserID != nil:
		c.JSON(http.StatusOK, gin.H{"status": models.QRScanned, "name": h.firstName(*row.UserID)})
	case row.Status == models.QRDeclined:
		c.JSON(http.StatusOK, gin.H{"status": models.QRDeclined})
	case row.Status == models.QRApproved && live && row.UserID != nil:
		h.collectQR(c, &row, now)
	default:
		c.JSON(http.StatusOK, gin.H{"status": models.QRExpired})
	}
}

// firstName — «Подтвердите в телефоне: Анна»: первое слово имени из аккаунта.
func (h *AuthHandler) firstName(userID uint) string {
	var u models.User
	if h.db.Select("id", "name").Take(&u, userID).Error != nil {
		return ""
	}
	if f := strings.Fields(u.Name); len(f) > 0 {
		return f[0]
	}
	return ""
}

// collectQR — сайт забирает подтверждённый вход. Под замком человека: запрос гасится условным UPDATE (вход —
// ровно один раз), аккаунт с подтверждения не меняли (смена пароля и почты меняют версию) и вход телефона, который
// подтвердил, жив. Иначе запрос сгорает без входа.
// Вместо sameUser — версия входа на момент «Войти»: пароль здесь не проверяли, сравнивать password_hash не с чем,
// а смена и сброс пароля и смена почты меняют token_version.
func (h *AuthHandler) collectQR(c *gin.Context, row *models.QRLogin, now time.Time) {
	userID := *row.UserID
	var access, refresh string
	issued := false
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockUser(tx, userID); err != nil {
			return err
		}
		claim := tx.Model(&models.QRLogin{}).Where("id = ? AND status = ? AND expires_at > ?", row.ID, models.QRApproved, now).
			Update("status", models.QRConsumed)
		if claim.Error != nil || claim.RowsAffected != 1 {
			return claim.Error // забрал другой опрос
		}
		// Что подтвердили — из строки под замком, а не из прочитанной до него.
		if err := tx.Where("id = ?", row.ID).Take(row).Error; err != nil {
			return err
		}
		if row.UserID == nil || *row.UserID != userID {
			return tx.Model(&models.QRLogin{}).Where("id = ?", row.ID).Update("status", models.QRExpired).Error
		}
		var u models.User
		err := tx.Select("id", "token_version").Take(&u, userID).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		ok := err == nil && u.TokenVersion == row.TokenVersion && row.ApproverSessionID != ""
		if ok {
			if ok, err = liveSession(tx, row.ApproverSessionID, true); err != nil {
				return err
			}
		}
		if !ok {
			return tx.Model(&models.QRLogin{}).Where("id = ?", row.ID).Update("status", models.QRExpired).Error
		}
		access, refresh, err = issueTokens(tx, userID, "")
		issued = err == nil
		return err
	})
	if err != nil {
		log.Printf("qr: вход не выдан: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to issue tokens"})
		return
	}
	if !issued {
		c.JSON(http.StatusOK, gin.H{"status": models.QRExpired})
		return
	}
	var user models.User
	if err := h.db.First(&user, userID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	memberships, _ := h.loadMemberships(userID)
	trackEvent(h.db, eventWho{c: c, user: userID}, "qr_login_completed", map[string]any{})
	c.JSON(http.StatusOK, gin.H{"status": models.QRApproved, "access": access, "refresh": refresh, "user": &user, "memberships": memberships})
}

type qrCodeRequest struct {
	Code string `json:"code"`
}

// qrFromApp — общее у scan, approve, decline: способ включён, запрос из приложения, код по шаблону.
// Возвращает отпечаток кода; при отказе отвечает сама. X-App-Platform — мягкая проверка, настоящая — вход приложения.
func qrFromApp(c *gin.Context) (codeHash string, ok bool) {
	if !qrLoginEnabled() {
		methodDisabled(c)
		return "", false
	}
	if p := strings.ToLower(strings.TrimSpace(c.GetHeader("X-App-Platform"))); p != "ios" && p != "android" {
		qrError(c, http.StatusForbidden, "qr_native_only", "confirm the sign-in in the Helper's Day app")
		return "", false
	}
	var req qrCodeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request", "code": "bad_request"})
		return "", false
	}
	code := strings.TrimSpace(req.Code)
	if !qrCodeRe.MatchString(code) {
		qrInvalid(c)
		return "", false
	}
	return auth.HashToken(code), true
}

func (h *AuthHandler) qrByCode(codeHash string) (*models.QRLogin, error) {
	var row models.QRLogin
	if err := h.db.Where("code_hash = ?", codeHash).Take(&row).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

func ownedBy(row *models.QRLogin, userID uint) bool {
	return row.UserID != nil && *row.UserID == userID
}

// ScanQR — POST /auth/qr/scan {code} (приложение): запрос привязывается к человеку, сайт видит «отсканирован».
// → {browser, os, created_at, expires_in} — время на подтверждение. Повтор тем же человеком — тот же ответ.
func (h *AuthHandler) ScanQR(c *gin.Context) {
	defer h.trackQRFail(c, "scan")
	codeHash, ok := qrFromApp(c)
	if !ok {
		return
	}
	userID := currentUserID(c)
	for range 2 { // проиграли гонку — смотрим ещё раз, что стало с запросом
		row, err := h.qrByCode(codeHash)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			qrInvalid(c)
			return
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			return
		}
		now := clock.Now()
		live := now.Before(row.ExpiresAt)
		switch {
		case row.Status == models.QRPending && live:
			deadline := now.Add(qrApproveTTL)
			res := h.db.Model(&models.QRLogin{}).Where("id = ? AND status = ? AND expires_at > ?", row.ID, models.QRPending, now).
				Updates(map[string]any{"status": models.QRScanned, "user_id": userID, "scanned_at": now, "expires_at": deadline})
			if res.Error != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
				return
			}
			if res.RowsAffected != 1 {
				continue
			}
			trackEvent(h.db, eventWho{c: c}, "qr_login_scanned", map[string]any{})
			row.ExpiresAt = deadline
			scanned(c, row, now)
		case row.Status == models.QRScanned && ownedBy(row, userID) && live:
			scanned(c, row, now)
		case row.Status == models.QRPending, row.Status == models.QRScanned && ownedBy(row, userID):
			qrExpired(c)
		default:
			h.dropContested(row, userID, now)
			qrUsed(c)
		}
		return
	}
	qrUsed(c)
}

// dropContested — открытый или подтверждённый код пришёл со второго аккаунта: код видели двое (например, QR
// сфотографировали с чужого экрана), и сайт мог бы войти в чужой аккаунт. Такой код гасим: сайт покажет новый.
func (h *AuthHandler) dropContested(row *models.QRLogin, userID uint, now time.Time) {
	if row.UserID == nil || *row.UserID == userID || !now.Before(row.ExpiresAt) ||
		(row.Status != models.QRScanned && row.Status != models.QRApproved) {
		return
	}
	if err := h.db.Model(&models.QRLogin{}).Where("id = ? AND status = ?", row.ID, row.Status).
		Update("status", models.QRExpired).Error; err != nil {
		log.Printf("qr: не погасили спорный код: %v", err)
	}
}

func scanned(c *gin.Context, row *models.QRLogin, now time.Time) {
	c.JSON(http.StatusOK, gin.H{"browser": row.Browser, "os": row.OS, "created_at": row.CreatedAt.UTC().Format(time.RFC3339),
		"expires_in": secondsLeft(row.ExpiresAt, now)})
}

var errQRRefused = errors.New("qr refused")

// ApproveQR — POST /auth/qr/approve {code} (приложение): «Войти». Сайт заберёт вход при следующем опросе (60 с);
// на другие устройства человека — пуш «Новый вход на сайте». Не больше 10 входов по QR в час на аккаунт.
func (h *AuthHandler) ApproveQR(c *gin.Context) {
	defer h.trackQRFail(c, "approve")
	codeHash, ok := qrFromApp(c)
	if !ok {
		return
	}
	userID, session := currentUserID(c), currentSessionID(c)
	var row models.QRLogin
	refuse := func(*gin.Context) {}
	again, contested := false, false
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockUser(tx, userID); err != nil {
			return err
		}
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("code_hash = ?", codeHash).Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			refuse = qrInvalid
			return errQRRefused
		}
		if err != nil {
			return err
		}
		now := clock.Now()
		mine, live := ownedBy(&row, userID), now.Before(row.ExpiresAt)
		switch {
		case (row.Status == models.QRApproved || row.Status == models.QRConsumed) && mine && row.ApproverSessionID == session:
			again = true // повтор: ответ мог не дойти до телефона
			return nil
		case row.Status == models.QRScanned && mine && live:
		case row.Status == models.QRScanned && mine, row.Status == models.QRPending && !live:
			refuse = qrExpired
			return errQRRefused
		case row.Status == models.QRPending: // сначала scan
			refuse = qrInvalid
			return errQRRefused
		default:
			if !mine {
				contested = true
			}
			refuse = qrUsed
			return errQRRefused
		}
		// Вход телефона жив, и пароль с начала запроса не меняли: иначе подтверждать нечем.
		var version int
		if err := tx.Raw("SELECT token_version FROM users WHERE id = ?", userID).Scan(&version).Error; err != nil {
			return err
		}
		alive := false
		if session != "" && version == c.GetInt(middleware.ContextKeyTokenVersion) {
			if alive, err = liveSession(tx, session, false); err != nil {
				return err
			}
		}
		if !alive {
			refuse = func(c *gin.Context) { qrError(c, http.StatusUnauthorized, "session_ended", "session ended") }
			return errQRRefused
		}
		var recent int64
		if err := tx.Model(&models.QRLogin{}).Where("user_id = ? AND approved_at > ?", userID, now.Add(-time.Hour)).
			Count(&recent).Error; err != nil {
			return err
		}
		if recent >= qrApprovalsPerHour {
			refuse = func(c *gin.Context) {
				qrError(c, http.StatusTooManyRequests, "qr_too_many", "too many sign-ins by QR code, try again later")
			}
			return errQRRefused
		}
		return tx.Model(&models.QRLogin{}).Where("id = ?", row.ID).Updates(map[string]any{"status": models.QRApproved,
			"approved_at": now, "expires_at": now.Add(qrCollectTTL), "token_version": version, "approver_session_id": session}).Error
	})
	switch {
	case errors.Is(err, errQRRefused):
		if contested {
			h.dropContested(&row, userID, clock.Now())
		}
		refuse(c)
		return
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	if !again {
		notify.QRSignIn(h.db, userID, session, row.Browser, row.OS)
		trackEvent(h.db, eventWho{c: c}, "qr_login_approved", map[string]any{})
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// DeclineQR — POST /auth/qr/decline {code} (приложение): «Это не я» / «Отмена». Отменить можно ждущий код и свой
// (открытый или подтверждённый, пока сайт не забрал вход). Повтор — тот же ответ.
func (h *AuthHandler) DeclineQR(c *gin.Context) {
	codeHash, ok := qrFromApp(c)
	if !ok {
		return
	}
	userID := currentUserID(c)
	for range 2 {
		row, err := h.qrByCode(codeHash)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			qrInvalid(c)
			return
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			return
		}
		now := clock.Now()
		mine, live := ownedBy(row, userID), now.Before(row.ExpiresAt)
		open := row.Status == models.QRPending || mine && (row.Status == models.QRScanned || row.Status == models.QRApproved)
		switch {
		case open && live:
			res := h.db.Model(&models.QRLogin{}).Where("id = ? AND status = ? AND expires_at > ?", row.ID, row.Status, now).
				Updates(map[string]any{"status": models.QRDeclined, "user_id": gorm.Expr("COALESCE(user_id, ?)", userID)})
			if res.Error != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
				return
			}
			if res.RowsAffected != 1 {
				continue
			}
			trackEvent(h.db, eventWho{c: c}, "qr_login_declined", map[string]any{"stage": row.Status})
			c.JSON(http.StatusOK, gin.H{"ok": true})
		case row.Status == models.QRDeclined && mine:
			c.JSON(http.StatusOK, gin.H{"ok": true})
		case open:
			qrExpired(c)
		default:
			h.dropContested(row, userID, now)
			qrUsed(c)
		}
		return
	}
	qrUsed(c)
}

// ── Браузер и система из User-Agent ─────────────────────────────────────────

// qrBrowsers — по порядку: у Edge, Opera, Яндекса и Samsung в строке есть и «Chrome», у Chrome — «Safari».
var qrBrowsers = []struct {
	re   *regexp.Regexp
	name string
}{
	{regexp.MustCompile(`YaBrowser/|YaSearchBrowser/`), "Yandex"},
	{regexp.MustCompile(`SamsungBrowser/`), "Samsung Internet"},
	{regexp.MustCompile(`OPR/|OPiOS/|Opera`), "Opera"},
	{regexp.MustCompile(`Edg/|EdgA/|EdgiOS/|Edge/`), "Edge"},
	{regexp.MustCompile(`Firefox/|FxiOS/`), "Firefox"},
	{regexp.MustCompile(`CriOS/|Chrome/|Chromium/`), "Chrome"},
	{regexp.MustCompile(`Version/[0-9.]+.*Safari/`), "Safari"},
}

// qrSystems — iPhone и iPad раньше macOS («like Mac OS X»), Android и ChromeOS раньше Linux.
var qrSystems = []struct {
	re   *regexp.Regexp
	name string
}{
	{regexp.MustCompile(`iPad`), "iPadOS"},
	{regexp.MustCompile(`iPhone|iPod`), "iOS"},
	{regexp.MustCompile(`Android`), "Android"},
	{regexp.MustCompile(`CrOS`), "ChromeOS"},
	{regexp.MustCompile(`Windows`), "Windows"},
	{regexp.MustCompile(`Macintosh|Mac OS X`), "macOS"},
	{regexp.MustCompile(`Linux|X11`), "Linux"},
}

// parseUserAgent — «Chrome», «macOS» для экрана подтверждения и пуша; не узнали — пусто.
func parseUserAgent(ua string) (browser, system string) {
	if len(ua) > 512 {
		ua = ua[:512]
	}
	for _, b := range qrBrowsers {
		if b.re.MatchString(ua) {
			browser = b.name
			break
		}
	}
	for _, s := range qrSystems {
		if s.re.MatchString(ua) {
			system = s.name
			break
		}
	}
	return browser, system
}
