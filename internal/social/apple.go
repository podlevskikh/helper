package social

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// ErrCodeRejected — Apple не принял код или токен (истёк, уже использован): повтор не поможет.
var ErrCodeRejected = errors.New("social: apple rejected")

var pemEdge = regexp.MustCompile(`-----[A-Z ]+-----`)

// parseAppleKey — ключ .p8 (PKCS#8, EC P-256). Панель переменных портит переносы: вместо них приходят «\n» или
// пробелы, а строки BEGIN/END теряются при копировании. Поэтому берём только base64 между ними.
func parseAppleKey(s string) (*ecdsa.PrivateKey, []byte, error) {
	s = pemEdge.ReplaceAllString(strings.NewReplacer(`\n`, "", `\r`, "").Replace(s), "")
	s = strings.Join(strings.Fields(strings.Trim(strings.TrimSpace(s), `"'`)), "")
	if s == "" {
		return nil, nil, errors.New("social: нет ключа Apple")
	}
	der, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, nil, errors.New("social: ключ Apple не base64") // сам текст ключа в лог не попадает
	}
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, nil, err
	}
	ec, ok := k.(*ecdsa.PrivateKey)
	if !ok || ec.Curve.Params().BitSize != 256 {
		return nil, nil, errors.New("social: ключ Apple не P-256")
	}
	return ec, der, nil
}

// clientSecret — JWT, которым мы представляемся Apple (5 минут).
func (s *Service) clientSecret(clientID string) (string, error) {
	now := time.Now()
	t := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": s.appleTeamID, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "aud": appleBase, "sub": clientID,
	})
	t.Header["kid"] = s.appleKeyID
	return t.SignedString(s.appleKey)
}

func (s *Service) applePost(ctx context.Context, path, clientID string, form url.Values) ([]byte, error) {
	secret, err := s.clientSecret(clientID)
	if err != nil {
		return nil, err
	}
	form.Set("client_id", clientID)
	form.Set("client_secret", secret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.appleBase+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := s.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: сеть", ErrUnavailable) // текст ошибки http содержит адрес, тело с кодом — нет
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	switch {
	case res.StatusCode == http.StatusOK:
		return body, nil
	case res.StatusCode == http.StatusBadRequest:
		var e struct{ Error string }
		_ = json.Unmarshal(body, &e)
		// invalid_client — неверно настроен ключ: это не «код отклонён», повторим после исправления.
		if e.Error == "invalid_grant" || e.Error == "invalid_request" {
			return nil, fmt.Errorf("%w: %s", ErrCodeRejected, e.Error)
		}
		return nil, fmt.Errorf("%w: apple %s", ErrUnavailable, safeCode(e.Error))
	default:
		return nil, fmt.Errorf("%w: apple HTTP %d", ErrUnavailable, res.StatusCode)
	}
}

func safeCode(s string) string {
	if len(s) > 40 {
		return s[:40]
	}
	return s
}

// ExchangeAppleCode меняет код авторизации на refresh-токен (для отзыва) и шифрует его.
// subject — чей ID-токен мы уже проверили: код должен быть его же, иначе токен чужой.
func (s *Service) ExchangeAppleCode(ctx context.Context, clientID, code, redirectURI, subject string) (string, error) {
	if !s.Enabled(Apple) || code == "" || !contains(s.providers[Apple].audiences, clientID) {
		return "", ErrCodeRejected
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}}
	if redirectURI != "" {
		form.Set("redirect_uri", redirectURI)
	}
	body, err := s.applePost(ctx, "/auth/token", clientID, form)
	if err != nil {
		return "", err
	}
	var out struct {
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.RefreshToken == "" {
		return "", ErrCodeRejected
	}
	// Ответ пришёл от Apple по TLS — подпись повторно не проверяем, сверяем только владельца.
	var cl jwt.RegisteredClaims
	if _, _, err := jwt.NewParser().ParseUnverified(out.IDToken, &cl); err != nil || cl.Subject != subject {
		return "", ErrCodeRejected
	}
	return s.seal(out.RefreshToken)
}

// RevokeApple отзывает доступ приложения. nil — отозван (или уже был отозван).
func (s *Service) RevokeApple(ctx context.Context, clientID, sealed string) error {
	if !s.Enabled(Apple) {
		return ErrUnavailable
	}
	token, err := s.open(sealed)
	if err != nil {
		return ErrCodeRejected // зашифрован прежним ключом Apple — отозвать нечем
	}
	_, err = s.applePost(ctx, "/auth/revoke", clientID, url.Values{"token": {token}, "token_type_hint": {"refresh_token"}})
	return err
}

// ── Шифрование refresh-токенов ──────────────────────────────────────────────
// Ключ выводится из закрытого ключа Apple: он есть только в окружении сервера, в базе его нет.

func deriveTokenKey(appleKey []byte) []byte {
	k, err := hkdf.Key(sha256.New, appleKey, nil, "helperday apple refresh token v1", 32)
	if err != nil {
		return nil
	}
	return k
}

func (s *Service) aead() (cipher.AEAD, error) {
	b, err := aes.NewCipher(s.tokenKey)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func (s *Service) seal(plain string) (string, error) {
	a, err := s.aead()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, a.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(a.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (s *Service) open(sealed string) (string, error) {
	a, err := s.aead()
	if err != nil {
		return "", err
	}
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(raw) < a.NonceSize() {
		return "", errors.New("social: повреждённый токен")
	}
	p, err := a.Open(nil, raw[:a.NonceSize()], raw[a.NonceSize():], nil)
	return string(p), err
}
