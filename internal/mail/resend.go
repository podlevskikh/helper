package mail

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	netmail "net/mail"
	"time"
)

// Отправка через HTTPS API Resend. На тарифах Railway ниже Pro исходящий SMTP закрыт (порты не отвечают),
// поэтому при SMTP_HOST=smtp.resend.com письма идут по HTTPS тем же ключом (SMTP_PASSWORD — это API-ключ Resend).
const resendHost = "smtp.resend.com"

var (
	resendURL    = "https://api.resend.com/emails" // подменяется в тестах
	resendClient = &http.Client{
		Timeout: 30 * time.Second,
		// Ключ — только по адресу Resend: за переадресацией не идём.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

// apiError — ответ почтового API не 2xx.
type apiError struct {
	code int
	body string
}

func (e *apiError) Error() string { return fmt.Sprintf("resend: %d %s", e.code, e.body) }

// permanent — повтор не поможет: ошибка в запросе, ключе или домене. 408, 409 (запрос ещё выполняется), 429 и 5xx — временные.
func (e *apiError) permanent() bool {
	switch e.code {
	case http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests:
		return false
	}
	return e.code >= 400 && e.code < 500
}

func sendResend(c config, m Message) error {
	fields := map[string]any{
		"from":     (&netmail.Address{Name: c.fromName, Address: c.from}).String(),
		"to":       []string{m.To},
		"reply_to": replyTo(c, m),
		"subject":  m.Subject,
		"text":     m.Text,
	}
	if m.HTML != "" {
		fields["html"] = m.HTML
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, resendURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.pass)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "helpersday-server")
	if m.id != "" { // повтор после обрыва связи не отправит письмо второй раз
		req.Header.Set("Idempotency-Key", m.id)
	}
	res, err := resendClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(res.Body, 500))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return &apiError{code: res.StatusCode, body: string(answer)}
	}
	return nil
}
