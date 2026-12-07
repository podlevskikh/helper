package handlers

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"podlevskikh/awesomeProject/internal/observability"
)

// OBS-05: ответ 500 — общий текст; внутренняя ошибка (база, таблицы) клиенту не уходит, а пишется в журнал
// запросов (и оттуда же — в событие Sentry об этом 5xx) — без почты и в одну строку.
func TestServerErrorHidesInternalText(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const table = "routine_day_decisions"
	internal := `ERROR: relation "` + table + `" does not exist (SQLSTATE 42P01)` + "\n" + `for anna.k@example.com`

	// Журнал запросов — как на сервере (observability.Logger пишет в gin.DefaultWriter).
	var logged bytes.Buffer
	prev := gin.DefaultWriter
	gin.DefaultWriter = &logged
	t.Cleanup(func() { gin.DefaultWriter = prev })
	r := gin.New()
	r.Use(observability.Logger())
	r.GET("/server", func(c *gin.Context) { serverError(c, errors.New(internal)) })
	// Обработчик с разбором ошибок: незнакомая ошибка — тоже общий 500.
	r.GET("/batch", func(c *gin.Context) { batchError(c, fmt.Errorf("batches: %w", errors.New(internal))) })

	for _, path := range []string{"/server", "/batch"} {
		logged.Reset()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusInternalServerError {
			t.Errorf("%s: код %d", path, w.Code)
		}
		if body := w.Body.String(); body != `{"error":"server error"}` || strings.Contains(body, table) {
			t.Errorf("%s: тело %s", path, body)
		}
		log := logged.String()
		if !strings.Contains(log, `relation "`+table+`" does not exist`) {
			t.Errorf("%s: в журнале нет ошибки: %q", path, log)
		}
		if strings.Contains(log, "anna.k@example.com") || strings.Contains(log, "\nfor ") {
			t.Errorf("%s: в журнале почта или перевод строки из ошибки: %q", path, log)
		}
	}
}
