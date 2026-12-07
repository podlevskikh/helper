package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// OBS-05: ответ 500 — общий текст; внутренняя ошибка (база, таблицы, почта) клиенту не уходит,
// а остаётся в c.Errors для журнала и Sentry — без почты и в одну строку.
func TestServerErrorHidesInternalText(t *testing.T) {
	gin.SetMode(gin.TestMode)
	internal := `ERROR: relation "routine_day_decisions" does not exist (SQLSTATE 42P01)` + "\n" + `for anna.k@example.com`
	for name, respond := range map[string]func(*gin.Context){
		"serverError": func(c *gin.Context) { serverError(c, errors.New(internal)) },
		// Обработчик с разбором ошибок: незнакомая ошибка — тоже общий 500.
		"batchError": func(c *gin.Context) { batchError(c, fmt.Errorf("batches: %w", errors.New(internal))) },
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/", nil)
		respond(c)
		if w.Code != http.StatusInternalServerError {
			t.Errorf("%s: код %d", name, w.Code)
		}
		if body := w.Body.String(); body != `{"error":"server error"}` {
			t.Errorf("%s: тело %s", name, body)
		}
		logged := c.Errors.String()
		if !strings.Contains(logged, "routine_day_decisions") {
			t.Errorf("%s: в журнале нет ошибки: %q", name, logged)
		}
		if strings.Contains(logged, "anna.k@example.com") || strings.Contains(strings.TrimSpace(logged), "\n") {
			t.Errorf("%s: в журнале почта или перевод строки: %q", name, logged)
		}
	}
}
