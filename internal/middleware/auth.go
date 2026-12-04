package middleware

import (
	"net/http"
	"strings"

	"podlevskikh/awesomeProject/internal/auth"

	"github.com/gin-gonic/gin"
)

const (
	ContextKeyUserID    = "user_id"
	ContextKeySessionID = "session_id"
	// ContextKeyTokenVersion — версия токенов, с которой пришёл вход: решения, которые переживут запрос
	// (согласие на подключение ИИ-приложения), сверяют её ещё раз под замком пользователя.
	ContextKeyTokenVersion = "token_version"
)

// TokenVersionLookup — текущая версия токенов пользователя (ok=false — пользователя нет).
// Ставит server.NewRouter; без неё проверка версии пропускается.
var TokenVersionLookup func(userID uint) (version int, ok bool)

// Auth проверяет Bearer-токен и кладёт user_id (uint) в контекст.
// Возвращает 401 если токен отсутствует, невалиден или истёк.
func Auth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if id, ok := internalActorFrom(c.Request.Context()); ok { // внутренний вызов, см. internal.go
			c.Set(ContextKeyUserID, id)
			c.Next()
			return
		}
		header := c.GetHeader("Authorization")
		if !strings.HasPrefix(header, "Bearer ") {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing or invalid Authorization header"})
			return
		}
		tokenStr := strings.TrimPrefix(header, "Bearer ")
		claims, err := auth.ValidateAccessToken(tokenStr)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired token"})
			return
		}
		if TokenVersionLookup != nil {
			if v, ok := TokenVersionLookup(claims.UserID); !ok || v != claims.TokenVersion {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired token"})
				return
			}
		}
		c.Set(ContextKeyUserID, claims.UserID)
		c.Set(ContextKeySessionID, claims.SessionID)
		c.Set(ContextKeyTokenVersion, claims.TokenVersion)
		c.Next()
	}
}
