// Package social — вход через Apple и Google: проверка ID-токенов на сервере, обмен и отзыв токенов Apple.
// Спецификация — docs/work/social-login/PRD.md во фронте.
//
// Способ включён, только если заданы его переменные (Railway → Variables). Нет переменных — кнопок нет,
// точки API отвечают method_disabled.
package social

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Способы входа.
const (
	Apple  = "apple"
	Google = "google"
)

const (
	googleJWKS = "https://www.googleapis.com/oauth2/v3/certs"
	appleBase  = "https://appleid.apple.com"
	// DefaultTeamID — учётка Apple, от которой выпускается приложение (не секрет).
	DefaultTeamID = "HWS3L964NU"
	// maxTokenAge — ID-токен должен быть только что выдан.
	maxTokenAge = 15 * time.Minute
	clockSkew   = time.Minute
)

var (
	// ErrInvalidToken — токен не прошёл проверку (подпись, издатель, адресат, срок, nonce).
	ErrInvalidToken = errors.New("social: invalid token")
	// ErrUnavailable — не удалось получить ключи провайдера: виноват не человек.
	ErrUnavailable = errors.New("social: provider unavailable")
)

// Identity — кто вошёл, по проверенному токену.
type Identity struct {
	Provider string
	Subject  string
	Email    string // в нижнем регистре; может быть пустой
	// EmailTrusted — провайдер доказал владение почтой (см. trustedEmail).
	EmailTrusted bool
	Name         string
	ClientID     string // aud: через какой клиент вошли (нужен для отзыва Apple)
}

type provider struct {
	issuers   []string
	audiences []string
	keys      *jwks
}

// Service — включённые способы и их ключи.
type Service struct {
	GoogleIOSClientID string
	GoogleWebClientID string
	AppleBundleID     string
	AppleServicesID   string

	appleTeamID string
	appleKeyID  string
	appleKey    *ecdsa.PrivateKey
	tokenKey    []byte // шифрование refresh-токенов Apple
	appleBase   string
	http        *http.Client
	providers   map[string]*provider
}

// Options — откуда брать настройки; тесты подставляют свои адреса и ключи.
type Options struct {
	GoogleIOSClientID, GoogleWebClientID string
	AppleBundleID, AppleServicesID       string
	AppleTeamID, AppleKeyID              string
	ApplePrivateKeyPEM                   string
	GoogleJWKSURL, AppleBaseURL          string
	HTTP                                 *http.Client
}

// FromEnv — настройки из окружения.
func FromEnv() *Service {
	env := func(k string) string { return strings.TrimSpace(os.Getenv(k)) }
	return New(Options{
		GoogleIOSClientID: env("GOOGLE_CLIENT_ID_IOS"), GoogleWebClientID: env("GOOGLE_CLIENT_ID_WEB"),
		AppleBundleID: env("APPLE_BUNDLE_ID"), AppleServicesID: env("APPLE_SERVICES_ID"),
		AppleTeamID: env("APPLE_TEAM_ID"), AppleKeyID: env("APPLE_SIGNIN_KEY_ID"),
		ApplePrivateKeyPEM: os.Getenv("APPLE_SIGNIN_PRIVATE_KEY"),
	})
}

// New собирает сервис. Apple без ключа отзыва не включается: при удалении аккаунта мы обязаны отозвать доступ.
func New(o Options) *Service {
	s := &Service{appleBase: o.AppleBaseURL, http: o.HTTP, providers: map[string]*provider{}}
	if s.http == nil {
		s.http = &http.Client{Timeout: 8 * time.Second}
	}
	if s.appleBase == "" {
		s.appleBase = appleBase
	}
	if o.GoogleJWKSURL == "" {
		o.GoogleJWKSURL = googleJWKS
	}
	if auds := nonEmpty(o.GoogleIOSClientID, o.GoogleWebClientID); len(auds) > 0 {
		s.GoogleIOSClientID, s.GoogleWebClientID = o.GoogleIOSClientID, o.GoogleWebClientID
		s.providers[Google] = &provider{
			issuers:   []string{"https://accounts.google.com", "accounts.google.com"},
			audiences: auds,
			keys:      newJWKS(o.GoogleJWKSURL, s.http),
		}
	}
	auds := nonEmpty(o.AppleBundleID, o.AppleServicesID)
	if len(auds) == 0 {
		return s
	}
	key, raw, err := parseAppleKey(o.ApplePrivateKeyPEM)
	if err != nil || o.AppleKeyID == "" {
		log.Printf("social: вход через Apple выключен — нет ключа отзыва (APPLE_SIGNIN_KEY_ID, APPLE_SIGNIN_PRIVATE_KEY)")
		return s
	}
	s.AppleBundleID, s.AppleServicesID = o.AppleBundleID, o.AppleServicesID
	s.appleTeamID, s.appleKeyID, s.appleKey = o.AppleTeamID, o.AppleKeyID, key
	if s.appleTeamID == "" {
		s.appleTeamID = DefaultTeamID
	}
	s.tokenKey = deriveTokenKey(raw)
	s.providers[Apple] = &provider{issuers: []string{appleBase}, audiences: auds, keys: newJWKS(s.appleBase+"/auth/keys", s.http)}
	return s
}

func nonEmpty(v ...string) []string {
	var out []string
	for _, x := range v {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

// Enabled — включён ли способ.
func (s *Service) Enabled(name string) bool {
	if s == nil {
		return false
	}
	_, ok := s.providers[name]
	return ok
}

// HashNonce — что клиент передаёт провайдеру вместо самого nonce.
func HashNonce(nonce string) string {
	sum := sha256.Sum256([]byte(nonce))
	return hex.EncodeToString(sum[:])
}

type claims struct {
	jwt.RegisteredClaims
	Nonce         string   `json:"nonce"`
	Email         string   `json:"email"`
	EmailVerified flexBool `json:"email_verified"`
	HD            string   `json:"hd"`
	Name          string   `json:"name"`
}

// flexBool: Apple присылает email_verified то строкой, то bool.
type flexBool bool

func (b *flexBool) UnmarshalJSON(raw []byte) error {
	*b = strings.Trim(string(raw), `"`) == "true"
	return nil
}

// Verify проверяет ID-токен: подпись по ключам провайдера, издатель, адресат, сроки и nonce.
// Одноразовость nonce проверяет вызывающий (гасит его в базе).
func (s *Service) Verify(ctx context.Context, name, idToken, nonce string) (*Identity, error) {
	if !s.Enabled(name) {
		return nil, ErrInvalidToken
	}
	p := s.providers[name]
	if idToken == "" || len(idToken) > 8192 || nonce == "" {
		return nil, ErrInvalidToken
	}
	var keyErr error
	cl := &claims{}
	tok, err := jwt.ParseWithClaims(idToken, cl, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		key, err := p.keys.key(ctx, kid)
		keyErr = err
		return key, err
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithLeeway(clockSkew))
	if err != nil || !tok.Valid {
		if errors.Is(keyErr, ErrUnavailable) {
			return nil, ErrUnavailable
		}
		return nil, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if !contains(p.issuers, cl.Issuer) {
		return nil, fmt.Errorf("%w: issuer", ErrInvalidToken)
	}
	// Ровно один адресат — наш клиент.
	if len(cl.Audience) != 1 || !contains(p.audiences, cl.Audience[0]) {
		return nil, fmt.Errorf("%w: audience", ErrInvalidToken)
	}
	if cl.IssuedAt == nil || time.Since(cl.IssuedAt.Time) > maxTokenAge+clockSkew {
		return nil, fmt.Errorf("%w: too old", ErrInvalidToken)
	}
	if subtle.ConstantTimeCompare([]byte(cl.Nonce), []byte(HashNonce(nonce))) != 1 {
		return nil, fmt.Errorf("%w: nonce", ErrInvalidToken)
	}
	if cl.Subject == "" || len(cl.Subject) > 255 {
		return nil, fmt.Errorf("%w: subject", ErrInvalidToken)
	}
	email := strings.ToLower(strings.TrimSpace(cl.Email))
	return &Identity{
		Provider: name, Subject: cl.Subject, Email: email, Name: strings.TrimSpace(cl.Name), ClientID: cl.Audience[0],
		EmailTrusted: trustedEmail(name, email, bool(cl.EmailVerified), cl.HD),
	}, nil
}

// trustedEmail — можно ли по этому токену считать, что человек владеет почтой.
// Google «авторитетен» только для @gmail.com и доменов Workspace (hd): иначе ящик мог сменить хозяина.
func trustedEmail(provider, email string, verified bool, hd string) bool {
	if email == "" || !verified {
		return false
	}
	if provider == Google {
		return strings.HasSuffix(email, "@gmail.com") || hd != ""
	}
	return true
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
