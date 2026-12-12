package notify

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"podlevskikh/awesomeProject/internal/models"
)

// Уведомления в браузере (web push) — рядом с Expo: без посредника, прямо в службу браузера.
// Подпись сервера — VAPID (RFC 8292), шифрование для браузера — RFC 8291 (aes128gcm).

// PlatformWeb — строка push_devices про браузер: token — отпечаток адреса подписки, сам адрес в endpoint.
const PlatformWeb = "web"

// WebPushKeyEnv — закрытый ключ VAPID: 32 байта P-256 в base64url. Открытый вычисляется из него.
// Не задан — уведомлений в браузере нет (docs/ops/web-push.md).
const WebPushKeyEnv = "WEB_PUSH_VAPID_PRIVATE_KEY"

// MaxWebDevices — сколько браузеров помним у одного человека (старые вытесняются).
const MaxWebDevices = 10

var b64 = base64.RawURLEncoding

// decodeKey принимает base64url с «=» и без.
func decodeKey(s string) ([]byte, error) {
	return b64.DecodeString(strings.TrimRight(strings.TrimSpace(s), "="))
}

// Исход отправки в один браузер.
type WebResult int

const (
	WebSent   WebResult = iota
	WebGone             // подписка погасла: 404/410
	WebFailed           // не примут и при повторе (наш ключ, размер, адрес)
	WebRetry            // служба занята или нет сети — позже
)

// WebSender отправляет сообщение в браузер. nil в Worker.Web — браузеров нет.
type WebSender interface {
	SendWeb(d models.PushDevice, m Message) (WebResult, error)
}

// WebPush — отправка в службы браузеров.
type WebPush struct {
	key     *ecdsa.PrivateKey
	public  string // 65 байт, base64url — его браузер получает при подписке
	subject string
	HTTP    *http.Client
	Allowed func(*url.URL) bool // подменяется в тестах

	mu   sync.Mutex
	jwts map[string]cachedJWT
}

type cachedJWT struct {
	token string
	until time.Time
}

// NewWebPush — из закрытого ключа. Ошибка не содержит самого ключа.
func NewWebPush(private, subject string) (*WebPush, error) {
	raw, err := decodeKey(private)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("ключ VAPID: нужны 32 байта в base64url")
	}
	k, err := ecdh.P256().NewPrivateKey(raw)
	if err != nil {
		return nil, errors.New("ключ VAPID не подходит для P-256")
	}
	pub := k.PublicKey().Bytes()
	if subject == "" {
		subject = "mailto:support@helperday.app"
	}
	return &WebPush{
		key: &ecdsa.PrivateKey{
			PublicKey: ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(pub[1:33]), Y: new(big.Int).SetBytes(pub[33:])},
			D:         new(big.Int).SetBytes(raw),
		},
		public:  b64.EncodeToString(pub),
		subject: subject,
		Allowed: allowedPushService,
		jwts:    map[string]cachedJWT{},
		HTTP: &http.Client{
			Timeout: 10 * time.Second,
			// Адрес подписки прислал клиент: увести запрос на другой сервер нельзя.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// WebPushFromEnv — nil, если ключа нет или он не годится.
func WebPushFromEnv() *WebPush {
	private := os.Getenv(WebPushKeyEnv)
	if strings.TrimSpace(private) == "" {
		return nil
	}
	p, err := NewWebPush(private, os.Getenv("WEB_PUSH_SUBJECT"))
	if err != nil {
		log.Printf("notify: web push выключен: %v", err)
		return nil
	}
	return p
}

// PublicKey — ключ для подписки; "" — уведомлений в браузере нет.
func (p *WebPush) PublicKey() string {
	if p == nil {
		return ""
	}
	return p.public
}

// allowedPushService — на этот адрес сервер будет слать запросы, а прислал его клиент: только службы браузеров.
func allowedPushService(u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil || u.Port() != "" && u.Port() != "443" {
		return false
	}
	switch h := strings.ToLower(u.Hostname()); h {
	case "fcm.googleapis.com", // Chrome, Edge на Android, Samsung Internet, Opera, Яндекс
		"jmt17.google.com",
		"updates.push.services.mozilla.com", // Firefox
		"web.push.apple.com":                // Safari
		return true
	default:
		return windowsPush.MatchString(h) // Edge на Windows
	}
}

var windowsPush = regexp.MustCompile(`^[a-z0-9-]{1,32}\.notify\.windows\.com$`)

// WebSubscription — подписка браузера (PushSubscription.toJSON()).
type WebSubscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// Check — годится ли подписка: адрес службы браузера и настоящие ключи (приводит их к одной записи).
func (p *WebPush) Check(s *WebSubscription) error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || len(s.Endpoint) > 1024 || !p.Allowed(u) {
		return errors.New("unknown push service")
	}
	pub, secret, err := subscriptionKeys(s.Keys.P256dh, s.Keys.Auth)
	if err != nil {
		return err
	}
	s.Keys.P256dh, s.Keys.Auth = b64.EncodeToString(pub.Bytes()), b64.EncodeToString(secret)
	return nil
}

func subscriptionKeys(p256dh, auth string) (*ecdh.PublicKey, []byte, error) {
	raw, err := decodeKey(p256dh)
	if err != nil {
		return nil, nil, errors.New("bad p256dh")
	}
	pub, err := ecdh.P256().NewPublicKey(raw)
	if err != nil {
		return nil, nil, errors.New("bad p256dh")
	}
	secret, err := decodeKey(auth)
	if err != nil || len(secret) != 16 {
		return nil, nil, errors.New("bad auth")
	}
	return pub, secret, nil
}

// WebToken — короткое имя подписки: адрес длинный и со слэшами, в DELETE /me/devices/:token не годится.
func WebToken(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return "web:" + hex.EncodeToString(sum[:])
}

const webRecordSize = 4096

// encryptWeb шифрует сообщение для браузера (RFC 8291). server и salt — новые на каждое сообщение.
func encryptWeb(plain []byte, client *ecdh.PublicKey, auth []byte, server *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	shared, err := server.ECDH(client)
	if err != nil {
		return nil, err
	}
	serverPub := server.PublicKey().Bytes()
	info := "WebPush: info\x00" + string(client.Bytes()) + string(serverPub)
	ikm, err := hkdf.Key(sha256.New, shared, auth, info, 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := bytes.NewBuffer(nil)
	out.Write(salt)
	_ = binary.Write(out, binary.BigEndian, uint32(webRecordSize))
	out.WriteByte(byte(len(serverPub)))
	out.Write(serverPub)
	out.Write(gcm.Seal(nil, nonce, append(append([]byte{}, plain...), 2), nil)) // 2 — последняя запись
	if out.Len() > webRecordSize {
		return nil, errors.New("message too long")
	}
	return out.Bytes(), nil
}

// authorization — подпись сервера для службы (aud — её адрес), одна на час.
func (p *WebPush) authorization(u *url.URL) (string, error) {
	aud := u.Scheme + "://" + strings.ToLower(u.Host)
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	c, ok := p.jwts[aud]
	if !ok || now.After(c.until) {
		if len(p.jwts) > 100 {
			clear(p.jwts)
		}
		tok, err := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
			"aud": aud, "sub": p.subject, "exp": now.Add(12 * time.Hour).Unix(),
		}).SignedString(p.key)
		if err != nil {
			return "", err
		}
		c = cachedJWT{token: tok, until: now.Add(time.Hour)}
		p.jwts[aud] = c
	}
	return "vapid t=" + c.token + ", k=" + p.public, nil
}

// webPayload — что получит service worker (public/sw.js фронта).
func webPayload(m Message) []byte {
	payload := map[string]any{
		"title": clipRunes(m.Title, 120),
		"body":  clipRunes(m.Body, 400),
		"tag":   webTag(m),
		"data":  m.Data,
	}
	if len(m.Actions) > 0 { // кнопки — где браузер их показывает; иначе нажатие просто открывает задачу
		payload["actions"] = m.Actions
	}
	raw, _ := json.Marshal(payload)
	return raw
}

// webTag — повтор того же уведомления заменяет прежнее, а не ложится рядом.
func webTag(m Message) string {
	if m.Tag != "" {
		return m.Tag
	}
	return fmt.Sprintf("n-%v", m.Data["notification_id"])
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// webTTL — сколько служба ждёт, пока телефон появится в сети: напоминание через час уже не нужно.
func webTTL(m Message) int {
	switch m.Data["kind"] {
	case string(KindReminder), string(KindTaskCheck):
		return 3600
	case string(KindMarkLeft):
		return 3 * 3600
	}
	return 12 * 3600
}

func (p *WebPush) SendWeb(d models.PushDevice, m Message) (WebResult, error) {
	u, err := url.Parse(d.Endpoint)
	if err != nil || !p.Allowed(u) {
		return WebGone, errors.New("web push: unknown push service")
	}
	client, auth, err := subscriptionKeys(d.P256dh, d.Auth)
	if err != nil {
		return WebGone, err
	}
	server, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return WebRetry, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return WebRetry, err
	}
	body, err := encryptWeb(webPayload(m), client, auth, server, salt)
	if err != nil {
		return WebFailed, err
	}
	vapid, err := p.authorization(u)
	if err != nil {
		return WebFailed, err
	}
	req, err := http.NewRequest(http.MethodPost, d.Endpoint, bytes.NewReader(body))
	if err != nil {
		return WebGone, errors.New("web push: bad endpoint")
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", fmt.Sprint(webTTL(m)))
	if m.Priority == "high" {
		req.Header.Set("Urgency", "high")
	} else {
		req.Header.Set("Urgency", "normal")
	}
	req.Header.Set("Authorization", vapid)
	if m.CollapseID != "" { // ещё не доставленное с той же темой служба заменит
		sum := sha256.Sum256([]byte(m.CollapseID))
		req.Header.Set("Topic", b64.EncodeToString(sum[:])[:32])
	}
	resp, err := p.HTTP.Do(req)
	if err != nil {
		var dns *net.DNSError
		if errors.As(err, &dns) && dns.IsNotFound {
			return WebFailed, fmt.Errorf("web push %s: no such host", u.Host)
		}
		var ue *url.Error // в тексте ошибки — адрес подписки, в журнал и базу он не идёт
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return WebRetry, fmt.Errorf("web push %s: %w", u.Host, err)
	}
	defer resp.Body.Close()
	code := resp.StatusCode
	err = fmt.Errorf("web push %s: HTTP %d", u.Host, code)
	switch {
	case code >= 200 && code < 300:
		return WebSent, nil
	case code == http.StatusNotFound || code == http.StatusGone:
		return WebGone, err
	case code == http.StatusTooManyRequests || code >= 500:
		return WebRetry, err
	}
	return WebFailed, err // 401/403 — наш ключ: подписки не выключаем, их обновит само приложение
}

// LogWebSender — «сухой» режим (PUSH_DRY_RUN=1).
type LogWebSender struct{ Printf func(string, ...any) }

func (l LogWebSender) SendWeb(d models.PushDevice, m Message) (WebResult, error) {
	l.Printf("web push (dry run) → %d | %s | %s | %v", d.ID, m.Title, m.Body, m.Data["url"])
	return WebSent, nil
}
