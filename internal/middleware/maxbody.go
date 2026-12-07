package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// MaxBody — тело запроса не больше n байт: длиннее — чтение обрывается, разбор JSON отвечает 400.
// Без этого один запрос мог записать в базу десятки мегабайт текста (рецепт, комментарий).
func MaxBody(n int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, n)
		}
		c.Next()
	}
}
