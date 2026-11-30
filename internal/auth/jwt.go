package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// AccessTokenClaims — payload access-токена.
type AccessTokenClaims struct {
	UserID uint `json:"user_id"`
	// TokenVersion — версия пользователя: смена/сброс пароля и удаление аккаунта сразу гасят старые токены.
	TokenVersion int `json:"tv"`
	// SessionID — вход, которому принадлежит токен (models.RefreshToken.SessionID); у токенов прежней версии пусто.
	SessionID string `json:"sid,omitempty"`
	jwt.RegisteredClaims
}

const accessTokenDuration = 15 * time.Minute
const refreshTokenDuration = 30 * 24 * time.Hour

var processSecret = func() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}()

// jwtSecret: JWT_SECRET (на проде его кладёт database.EnsureJWTSecret из базы). Если не задан —
// случайный секрет процесса (тесты), а не известная строка из кода.
func jwtSecret() []byte {
	if s := os.Getenv("JWT_SECRET"); s != "" {
		return []byte(s)
	}
	return []byte(processSecret)
}

// GenerateAccessToken выпускает JWT access-токен (HS256, ~15м).
func GenerateAccessToken(userID uint, tokenVersion int, sessionID string) (string, error) {
	claims := AccessTokenClaims{
		UserID:       userID,
		TokenVersion: tokenVersion,
		SessionID:    sessionID,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(accessTokenDuration)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(jwtSecret())
}

// ValidateAccessToken валидирует JWT и возвращает claims.
func ValidateAccessToken(tokenString string) (*AccessTokenClaims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &AccessTokenClaims{}, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return jwtSecret(), nil
	})
	if err != nil {
		return nil, err
	}
	claims, ok := token.Claims.(*AccessTokenClaims)
	if !ok || !token.Valid {
		return nil, fmt.Errorf("invalid token")
	}
	return claims, nil
}

// GenerateRefreshToken генерирует случайный refresh-токен.
// Возвращает: raw (для клиента), hash (для БД), expiresAt.
func GenerateRefreshToken() (raw, hash string, expiresAt time.Time, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return
	}
	raw = hex.EncodeToString(b)
	hash = HashToken(raw)
	expiresAt = time.Now().Add(refreshTokenDuration)
	return
}

// NewSessionID — номер нового входа.
func NewSessionID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// MAC — HMAC-SHA256 на секрете сервера: короткие коды нельзя подобрать по дампу базы.
func MAC(parts ...string) string {
	m := hmac.New(sha256.New, jwtSecret())
	for _, p := range parts {
		fmt.Fprintf(m, "%d:%s|", len(p), p)
	}
	return hex.EncodeToString(m.Sum(nil))
}

// HashToken возвращает SHA-256 хэш токена в hex.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
