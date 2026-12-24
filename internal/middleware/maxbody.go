package middleware

import (
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

const rawBodyKey = "raw_body"

// MaxBody — тело запроса не больше n байт: длиннее — чтение обрывается, разбор JSON отвечает 400.
// Без этого один запрос мог записать в базу десятки мегабайт текста (рецепт, комментарий).
func MaxBody(n int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body != nil {
			if _, ok := c.Get(rawBodyKey); !ok {
				c.Set(rawBodyKey, c.Request.Body)
			}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, n)
		}
		c.Next()
	}
}

// RaiseMaxBody — свой, больший предел для одного маршрута вместо общих. Ставить последним: после входа, прав и
// лимитов, чтобы большое тело мог прислать только тот, кому маршрут открыт.
func RaiseMaxBody(n int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		body := c.Request.Body
		if raw, ok := c.Get(rawBodyKey); ok {
			body = raw.(io.ReadCloser)
		}
		if body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, body, n)
		}
		c.Next()
	}
}
