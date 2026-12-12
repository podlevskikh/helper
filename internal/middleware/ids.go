package middleware

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
)

// idParams — части адреса, которые бывают только номером строки. Новое имя номера — добавить сюда
// (проверяет TestIDParamsAreNumbers).
var idParams = map[string]bool{"id": true, "itemId": true, "recipe_id": true, "zone_id": true, "userId": true, "orgId": true, "photo_id": true}

// textIDs — маршруты, где :id не номер, а случайная строка.
var textIDs = map[string]bool{"/oauth/requests/:id": true, "/oauth/requests/:id/decision": true, "/oauth/requests/:id/release": true,
	"/auth/qr/:id": true}

// NumericIDs пропускает в обработчики только номера: gorm понимает нечисловую строку на месте номера как условие запроса.
// Не номер — такой строки нет, 404.
func NumericIDs() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !textIDs[c.FullPath()] {
			for _, p := range c.Params {
				if idParams[p.Key] && ParseID(p.Value) == 0 {
					c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "not found"})
					return
				}
			}
		}
		c.Next()
	}
}

// ParseID — номер строки из текста; не номер — 0 (такой строки не бывает).
func ParseID(s string) uint {
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
	}
	n, err := strconv.ParseUint(s, 10, 63)
	if err != nil {
		return 0
	}
	return uint(n)
}

// ID — номер из адреса. Обработчики берут номер только так, а не строкой.
func ID(c *gin.Context, name string) uint { return ParseID(c.Param(name)) }
