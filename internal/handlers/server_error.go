package handlers

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"podlevskikh/awesomeProject/internal/observability"
)

// serverErrorText — тело ответа 500. Приложение показывает свой текст по коду (errors.ts фронта), а текст
// внутренней ошибки (запрос к базе, имена таблиц) клиенту не нужен и не должен уходить.
const serverErrorText = "server error"

// serverError — ответ 500 без текста внутренней ошибки. Сама ошибка — в c.Errors: её печатает журнал запросов
// (observability.Logger) и кладёт в событие Sentry об этом 5xx (observability.Middleware). Без адресов почты
// и в одну строку — журнал не подделать переводом строки.
func serverError(c *gin.Context, err error) {
	if err != nil {
		_ = c.Error(errors.New(observability.OneLine(observability.ScrubText(err.Error()))))
	}
	c.JSON(http.StatusInternalServerError, gin.H{"error": serverErrorText})
}
