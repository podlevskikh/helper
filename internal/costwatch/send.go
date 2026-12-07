package costwatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"

	"podlevskikh/awesomeProject/internal/mail"
)

// send — текст во все каналы: каждый чат Telegram и каждый адрес почты. Возвращает, сколько ушло и сколько нет.
// Каналы независимы: не настроен или упал один — другой всё равно отправляется.
func (w *Watcher) send(ctx context.Context, subject, text string) (sent, failed int) {
	if w.cfg.telegramOn() {
		for _, chat := range w.cfg.ChatIDs {
			if err := w.telegram(ctx, chat, text); err != nil {
				failed++
				log.Printf("costwatch: telegram: не отправлено (%s)", safeErr(err, w.cfg.TelegramToken))
			} else {
				sent++
			}
		}
	}
	for _, to := range w.cfg.EmailTo {
		if err := w.Mail(mail.Message{To: to, Subject: subject, Text: text}); err != nil {
			failed++
			log.Printf("costwatch: почта: не отправлено (%s)", mail.SafeError(err))
		} else {
			sent++
		}
	}
	return sent, failed
}

// telegram — Bot API sendMessage, обычный текст (без разметки: экранировать нечего).
func (w *Watcher) telegram(ctx context.Context, chat, text string) error {
	body, err := json.Marshal(map[string]any{"chat_id": chat, "text": text, "disable_web_page_preview": true})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.TelegramURL+"/bot"+w.cfg.TelegramToken+"/sendMessage", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := w.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	var ans struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	_ = json.Unmarshal(raw, &ans)
	if res.StatusCode != http.StatusOK || !ans.OK {
		return fmt.Errorf("HTTP %d: %s", res.StatusCode, ans.Description)
	}
	return nil
}
