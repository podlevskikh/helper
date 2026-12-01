// Package mail — отправка писем через SMTP (например, Gmail с паролем приложения) или, если SMTP_HOST —
// smtp.resend.com, через HTTPS API Resend (resend.go).
//
// Настройки — из окружения: SMTP_USER, SMTP_PASSWORD (обязательно), SMTP_HOST, SMTP_PORT,
// MAIL_FROM, MAIL_FROM_NAME, MAIL_REPLY_TO (необязательно). Если окружение задать нельзя, те же значения
// можно положить в secrets.sealed.json (см. scripts/seal-mail.sh) — их расшифровывает только сервер.
// Пока почта не настроена, письма не уходят, а в лог пишется, что было бы отправлено.
package mail

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	netmail "net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

var ErrNotConfigured = errors.New("mail: SMTP не настроен")

type Message struct {
	To      string
	Subject string
	Text    string
	HTML    string
	ReplyTo string // кому отвечать на это письмо; пусто — общий адрес (MAIL_REPLY_TO)

	id string // один на все попытки: почтовый сервис не отправит письмо дважды
}

type config struct {
	host, port, user, pass, from, fromName, replyTo string
}

func loadConfig() (config, bool) {
	c := config{
		host:     strings.TrimSpace(os.Getenv("SMTP_HOST")),
		port:     os.Getenv("SMTP_PORT"),
		user:     strings.TrimSpace(os.Getenv("SMTP_USER")),
		pass:     strings.ReplaceAll(os.Getenv("SMTP_PASSWORD"), " ", ""), // пароль приложения Gmail показывают с пробелами
		from:     os.Getenv("MAIL_FROM"),
		fromName: os.Getenv("MAIL_FROM_NAME"),
		replyTo:  strings.TrimSpace(os.Getenv("MAIL_REPLY_TO")),
	}
	if c.user == "" || c.pass == "" {
		return c, false
	}
	if c.host == "" {
		c.host = "smtp.gmail.com"
	}
	if c.port == "" {
		c.port = "587"
	}
	if c.from == "" {
		c.from = c.user
	}
	switch c.fromName {
	case "", "Helper", "Helper Day": // прежние названия, если остались в переменных
		c.fromName = "Helper's Day"
	}
	if c.replyTo == "" {
		c.replyTo = "support@helperday.app" // ответ на письмо приложения попадает в поддержку, а не в no-reply
	}
	return c, true
}

// Configured — настроена ли отправка.
func Configured() bool {
	_, ok := loadConfig()
	return ok
}

// Повторы отправки: сбой почтового сервиса на минуту не теряет письмо (сброс пароля, подтверждение почты).
var (
	retryDelays = []time.Duration{5 * time.Second, 30 * time.Second} // паузы перед 2-й и 3-й попыткой
	sendFunc    = Send                                               // подменяется в тестах
	// OnFailure — письмо не ушло после всех попыток (main отправляет в Sentry; без адреса получателя).
	OnFailure = func(subject string, err error) {}
	// TestHook — только для тестов: видеть письмо (код) до отправки.
	TestHook func(Message)
	inflight sync.WaitGroup
	// stopping закрывается в Wait: сервер останавливается — паузы между попытками не ждём.
	stopping     = make(chan struct{})
	stoppingOnce sync.Once
)

// SendAsync отправляет письмо в фоне: ответ API не ждёт почтовый сервер. До 3 попыток;
// постоянная ошибка (адрес отклонён, 5xx) — без повторов.
func SendAsync(m Message) {
	if f := TestHook; f != nil {
		f(m)
	}
	inflight.Add(1)
	go func() {
		defer inflight.Done()
		err := sendWithRetry(m)
		if err == nil {
			return
		}
		if errors.Is(err, ErrNotConfigured) {
			log.Printf("mail: почта не настроена — письмо «%s» для %s не отправлено", m.Subject, MaskEmail(m.To))
			if os.Getenv("MAIL_DEV_LOG") == "1" { // только для локальной разработки: ссылки из писем в лог
				log.Printf("mail (dev):\n%s", m.Text)
			}
			return
		}
		log.Printf("mail: не удалось отправить «%s» для %s: %s", m.Subject, MaskEmail(m.To), SafeError(err))
		OnFailure(m.Subject, err)
	}()
}

// ErrTimeout — почтовый сервис не ответил за отведённое время (письмо, возможно, ещё уйдёт).
var ErrTimeout = errors.New("mail: почтовый сервис не ответил вовремя")

// SendWithin — одна попытка с ответом: письмо принято почтовым сервисом или нет. Для случаев, когда человеку
// нельзя сказать «отправлено», пока это не так. MAIL_DEV_LOG=1 — письмо в лог, как в SendAsync.
func SendWithin(m Message, limit time.Duration) error {
	if f := TestHook; f != nil {
		f(m)
	}
	if !Configured() && os.Getenv("MAIL_DEV_LOG") == "1" {
		log.Printf("mail (dev):\n%s", m.Text)
		return nil
	}
	m.id = randomHex(16)
	done := make(chan error, 1)
	inflight.Add(1)
	go func() {
		defer inflight.Done()
		done <- sendFunc(m)
	}()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, ErrNotConfigured) {
			OnFailure(m.Subject, err)
		}
		return err
	case <-time.After(limit):
		inflight.Add(1)
		go func() { // чем кончилось — в журнал: человеку уже сказали «не удалось»
			defer inflight.Done()
			if err := <-done; err != nil {
				log.Printf("mail: «%s» не ушло и после ожидания: %s", m.Subject, SafeError(err))
				OnFailure(m.Subject, err)
			} else {
				log.Printf("mail: «%s» ушло с задержкой", m.Subject)
			}
		}()
		return ErrTimeout
	}
}

func sendWithRetry(m Message) error {
	if m.id == "" {
		m.id = randomHex(16)
	}
	var err error
	for attempt := 0; ; attempt++ {
		if err = sendFunc(m); err == nil || errors.Is(err, ErrNotConfigured) || permanent(err) || attempt >= len(retryDelays) {
			return err
		}
		log.Printf("mail: «%s» — попытка %d не удалась (%s), повтор через %s", m.Subject, attempt+1, SafeError(err), retryDelays[attempt])
		select {
		case <-time.After(retryDelays[attempt]):
		case <-stopping:
		}
	}
}

var emailLike = regexp.MustCompile(`[^\s<>"'@]+@[^\s<>"'@]+`)

// SafeError — текст ошибки без адресов почты (ответы SMTP вида «550 <x@y>: rejected» их содержат).
func SafeError(err error) string {
	if err == nil {
		return ""
	}
	return emailLike.ReplaceAllString(err.Error(), "<email>")
}

// SMTPCode — код ответа SMTP (550, 421…) или почтового API (401, 422…), либо 0, если ошибка не от сервера (сеть, TLS).
func SMTPCode(err error) int {
	var te *textproto.Error
	if errors.As(err, &te) {
		return te.Code
	}
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.code
	}
	return 0
}

// permanent — ответ SMTP 5xx (адрес не существует, письмо отклонено) или отказ почтового API: повтор не поможет.
func permanent(err error) bool {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.permanent()
	}
	var te *textproto.Error
	return errors.As(err, &te) && te.Code >= 500
}

// Wait ждёт письма, которые ещё отправляются (перед остановкой сервера), но не дольше timeout.
func Wait(timeout time.Duration) bool {
	stoppingOnce.Do(func() { close(stopping) })
	done := make(chan struct{})
	go func() { inflight.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// Send отправляет письмо. Весь разговор с SMTP-сервером ограничен по времени: зависшее соединение
// не держит горутину вечно.
func Send(m Message) error {
	c, ok := loadConfig()
	if !ok {
		return ErrNotConfigured
	}
	if strings.EqualFold(c.host, resendHost) {
		return sendResend(c, m)
	}
	msg := build(c, m)
	addr := net.JoinHostPort(c.host, c.port)
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	var err error
	if c.port == "465" { // TLS сразу
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: c.host})
	} else { // 587: STARTTLS
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
	cl, err := smtp.NewClient(conn, c.host)
	if err != nil {
		conn.Close()
		return err
	}
	defer cl.Close()
	if c.port != "465" {
		// Без шифрования письмо (ссылка сброса пароля) не отправляем: подменённый ответ сервера
		// без STARTTLS — ошибка, а не тихая отправка открытым текстом.
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			return errors.New("mail: сервер не предлагает STARTTLS")
		}
		if err := cl.StartTLS(&tls.Config{ServerName: c.host}); err != nil {
			return err
		}
	}
	if ok, _ := cl.Extension("AUTH"); !ok {
		return errors.New("mail: сервер не предлагает AUTH")
	}
	if err := cl.Auth(smtp.PlainAuth("", c.user, c.pass, c.host)); err != nil {
		return err
	}
	if err := cl.Mail(c.from); err != nil {
		return err
	}
	if err := cl.Rcpt(m.To); err != nil {
		return err
	}
	w, err := cl.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return cl.Quit()
}

func build(c config, m Message) []byte {
	var b bytes.Buffer
	boundary := randomHex(12)
	fmt.Fprintf(&b, "From: %s <%s>\r\n", mime.QEncoding.Encode("utf-8", c.fromName), c.from)
	fmt.Fprintf(&b, "Reply-To: %s\r\n", replyTo(c, m))
	fmt.Fprintf(&b, "To: %s\r\n", m.To)
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", m.Subject))
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(&b, "Message-ID: <%s@%s>\r\n", randomHex(16), domainOf(c.from))
	b.WriteString("MIME-Version: 1.0\r\n")
	fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=%q\r\n\r\n", boundary)
	fmt.Fprintf(&b, "--%s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n%s\r\n", boundary, crlf(m.Text))
	if m.HTML != "" {
		fmt.Fprintf(&b, "--%s\r\nContent-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n%s\r\n", boundary, crlf(m.HTML))
	}
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return b.Bytes()
}

// replyTo — адрес ответа; недопустимый (в том числе с переводом строки: подделка заголовков) заменяет общий.
func replyTo(c config, m Message) string {
	a, err := netmail.ParseAddress(m.ReplyTo)
	if m.ReplyTo == "" || err != nil || a.Address != m.ReplyTo || strings.ContainsAny(m.ReplyTo, "\r\n") {
		return c.replyTo
	}
	return a.Address
}

func crlf(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
}

func domainOf(email string) string {
	if i := strings.LastIndex(email, "@"); i >= 0 {
		return email[i+1:]
	}
	return "localhost"
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
