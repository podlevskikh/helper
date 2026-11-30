package server

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// connectorCORS — адреса, куда ИИ-приложения ходят сами: метаданные OAuth, регистрация, обмен кода и /mcp.
// Их открываем любому сайту без cookie: доступ даёт только Bearer-токен, а его чужой сайт не знает.
// Экран согласия и «Подключения» (/oauth/requests, /me/connections) сюда не входят — там обычный CORS приложения.
// true — запрос обработан (или пропущен дальше) здесь.
func connectorCORS(c *gin.Context) bool {
	p := c.Request.URL.Path
	if p != "/mcp" && p != "/oauth/register" && p != "/oauth/token" && !strings.HasPrefix(p, "/.well-known/oauth-") {
		return false
	}
	h := c.Writer.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	if c.Request.Method == http.MethodOptions {
		h.Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, Mcp-Protocol-Version, Mcp-Session-Id, Last-Event-ID")
		h.Set("Access-Control-Max-Age", "600")
		c.AbortWithStatus(http.StatusNoContent)
		return true
	}
	h.Set("Access-Control-Expose-Headers", "WWW-Authenticate, Mcp-Session-Id")
	c.Next()
	return true
}
