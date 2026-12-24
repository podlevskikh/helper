package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/support"
)

// Чат поддержки: находки независимой проверки 24.12.2026.

func (e *supportEnv) again() {
	e.t.Helper()
	e.db.Exec("UPDATE support_jobs SET run_at = now() WHERE done_at IS NULL")
	e.tick()
}

func (e *supportEnv) reply(topic int64, text string) int64 {
	e.t.Helper()
	id, u := e.tg.Say(e.agent, topic, text)
	e.hook(u)
	e.tick()
	return id
}

func (e *supportEnv) texts(a acct) (out []string) {
	for _, m := range e.thread(a) {
		out = append(out, m["text"].(string))
	}
	return out
}

func TestSupportTwoRepliesInARow(t *testing.T) {
	e := newSupport(t)
	var hours []int
	e.chat.OnDelivered = func(_, _ uint, h int, _ bool) { hours = append(hours, h) }
	o := e.owner("two")
	e.send(o, map[string]any{"text": "Привет"}, 201)
	e.tick()
	e.db.Exec("UPDATE support_messages SET created_at = now() - interval '5 hours 10 minutes' WHERE thread_id = ?", e.row(o).ID)
	topics, _ := e.tg.State()
	for _, x := range []string{"Ответ 1", "Ответ 2", "Ответ 3"} {
		e.reply(topics[0].ID, x)
		e.ripe(o)
		e.tick()
	}
	if got := fmt.Sprint(e.texts(o)); got != "[Привет Ответ 1 Ответ 2 Ответ 3]" {
		t.Errorf("дошло: %s", got)
	}
	if fmt.Sprint(hours) != "[5 0 0]" {
		t.Errorf("часы ожидания: %v", hours)
	}
}

// Одно сообщение Telegram не принимает: уходит письмом, следующие и ответы не ждут.
func TestSupportRefusedMessageDoesNotBlock(t *testing.T) {
	e := newSupport(t)
	t.Setenv("MAIL_DEV_LOG", "1")
	var mu sync.Mutex
	var sent []string
	mail.TestHook = func(m mail.Message) { mu.Lock(); sent = append(sent, m.Text); mu.Unlock() }
	t.Cleanup(func() { mail.TestHook = nil })
	o := e.owner("refused")
	sent = nil
	e.send(o, map[string]any{"text": "\u200b\u2800 \u3164"}, 400) // одни невидимые знаки
	e.send(o, map[string]any{"text": "Первое"}, 201)
	e.tick()
	topics, _ := e.tg.State()
	for i := 0; i < 5; i++ {
		e.tg.Fail("sendMessage", 400, "Bad Request: message text is empty", 0)
	}
	e.send(o, map[string]any{"text": "Второе"}, 201)
	e.send(o, map[string]any{"text": "Третье"}, 201)
	e.tick()
	for i := 0; i < 5; i++ {
		e.again()
	}
	if len(sent) != 1 || !strings.Contains(sent[0], "Второе") {
		t.Errorf("письма: %v", sent)
	}
	_, ms := e.tg.State()
	if all := fmt.Sprint(ms); !strings.Contains(all, "Третье") || !strings.Contains(all, "Одно сообщение не прошло") {
		t.Errorf("тема: %v", all)
	}
	// Отказ боту (нет прав): сообщение ждёт, а ответ отвечающего доходит.
	e.tg.Fail("sendMessage", 400, "Bad Request: not enough rights", 0)
	e.send(o, map[string]any{"text": "Четвёртое"}, 201)
	e.tick()
	e.reply(topics[0].ID, "Ответ")
	e.ripe(o)
	e.tick()
	if got := e.texts(o); got[len(got)-1] != "Ответ" {
		t.Errorf("ответ ждёт чужого сбоя: %v", got)
	}
	e.again()
	if _, ms := e.tg.State(); !strings.Contains(fmt.Sprint(ms), "Четвёртое") {
		t.Error("сообщение потеряно после отказа по правам")
	}
}

// Длинное сообщение с переводом уходит кусками: сбой посередине не теряет и не повторяет.
func TestSupportLongMessageResumes(t *testing.T) {
	e := newSupport(t)
	ru := strings.Repeat("я", 3000)
	support.Ask = func(context.Context, string, string, string) (support.Translated, int64, int64, error) {
		return support.Translated{Lang: "en", Text: ru}, 1, 1, nil
	}
	o := e.owner("long")
	e.send(o, map[string]any{"text": "Hi"}, 201)
	e.tick()
	n := e.tg.Count("sendMessage")
	e.send(o, map[string]any{"text": strings.Repeat("a", 2000)}, 201)
	// Первый кусок уже в теме, на втором — 429.
	e.db.Exec("UPDATE support_messages SET tg_parts = 1, tg_message_id = 1, lang = 'en', translated = ? WHERE thread_id = ? AND text LIKE 'aaa%'", ru, e.row(o).ID)
	e.tg.Fail("sendMessage", 429, "Too Many Requests", 1)
	e.tick()
	time.Sleep(2100 * time.Millisecond)
	e.again()
	if x := e.last().Text; !strings.HasPrefix(x, "Перевод: я") || e.tg.Count("sendMessage") != n+2 {
		t.Errorf("второй кусок: %.40q, отправок %d", x, e.tg.Count("sendMessage")-n)
	}
}

// Правки: старая не заменяет новую; слишком длинное и заметка, исправленные в ответ, — уходят.
func TestSupportEditOrder(t *testing.T) {
	e := newSupport(t)
	o := e.owner("edits")
	e.send(o, map[string]any{"text": "Привет"}, 201)
	e.tick()
	topics, _ := e.tg.State()
	topic := topics[0].ID
	id := e.reply(topic, "Версия 0")
	v1, v2 := e.tg.Edit(e.agent, topic, id, "Версия 1"), e.tg.Edit(e.agent, topic, id, "Версия 2")
	e.hook(v2)
	e.hook(v1)
	long := e.reply(topic, strings.Repeat("я", 2001))
	if !strings.Contains(e.last().Text, "длиннее 2000") {
		t.Errorf("длинный ответ: %.60q", e.last().Text)
	}
	e.hook(e.tg.Edit(e.agent, topic, long, "Короче"))
	note := e.reply(topic, "// подумать")
	e.hook(e.tg.Edit(e.agent, topic, note, "Подумали"))
	e.tick()
	e.ripe(o)
	e.tick()
	if got := fmt.Sprint(e.texts(o)); got != "[Привет Версия 2 Короче Подумали]" {
		t.Errorf("дошло: %s", got)
	}
}

func TestSupportSweeps(t *testing.T) {
	e := newSupport(t)
	a, b := e.owner("sw-a"), e.owner("sw-b")
	e.send(a, map[string]any{"text": "старое"}, 201)
	e.send(b, map[string]any{"text": "без аккаунта"}, 201)
	e.tick()
	ta, tb := e.row(a), e.row(b)
	e.db.Exec("UPDATE support_threads SET last_message_at = ? WHERE id IN ?", time.Now().AddDate(0, -13, 0), []uint{ta.ID, tb.ID})
	support.Sweep(e.db, time.Now())
	e.row(a) // открытую не трогаем
	e.db.Exec("UPDATE support_threads SET status = 'resolved' WHERE id = ?", ta.ID)
	e.db.Exec("UPDATE support_threads SET user_id = 4000000000 + id WHERE id = ?", tb.ID) // аккаунт удалила версия без чата
	support.Sweep(e.db, time.Now())
	var n int64
	e.db.Model(&models.SupportThread{}).Where("id IN ?", []uint{ta.ID, tb.ID}).Count(&n)
	if n != 0 {
		t.Errorf("осталось переписок: %d", n)
	}
	// В базе нет ни одного файла из хранилища — база не та: не трогаем ничего.
	e.photos.PutAt("support/lostlostlost/old.jpg", 10, "image/jpeg", time.Now().Add(-25*time.Hour))
	support.SweepFiles(context.Background(), e.db, e.photos, time.Now())
	if !e.photos.Has("support/lostlostlost/old.jpg") {
		t.Error("удалили файлы при чужой базе")
	}
	c := e.owner("sw-c")
	e.send(c, map[string]any{"text": "есть фото"}, 201)
	e.photos.Put("support/known/a.jpg", 10, "image/jpeg")
	e.db.Create(&models.SupportPhoto{ThreadID: e.row(c).ID, Token: fmt.Sprint("known", e.agent), Key: "support/known/a.jpg"})
	// Файлы без строки: старше суток — убрать, свежий — оставить.
	e.photos.Put("support/lostlostlost/new.jpg", 10, "image/jpeg")
	support.SweepFiles(context.Background(), e.db, e.photos, time.Now())
	if k := fmt.Sprint(e.photos.Keys()); strings.Contains(k, "old.jpg") || !strings.Contains(k, "new.jpg") {
		t.Errorf("файлы: %s", k)
	}
	// Хранилище выключено: удаление ждёт, а не считается сделанным.
	store := e.chat.Photos
	e.chat.Photos = nil
	e.db.Create(&models.SupportJob{Kind: "files", Text: "support/lostlostlost/", RunAt: time.Now()})
	e.tick()
	e.chat.Photos = store
	e.again()
	if k := fmt.Sprint(e.photos.Keys()); strings.Contains(k, "lostlostlost") {
		t.Errorf("файлы не удалены после возврата хранилища: %s", k)
	}
}

// Telegram отказал тексту, а почта не работает: сообщение остаётся в очереди и не объявляется отправленным.
func TestSupportRefusedKeepsUntilMailed(t *testing.T) {
	e := newSupport(t)
	o := e.owner("nomail")
	t.Setenv("MAIL_DEV_LOG", "")
	e.send(o, map[string]any{"text": "Первое"}, 201)
	e.tick()
	for i := 0; i < 7; i++ {
		e.tg.Fail("sendMessage", 400, "Bad Request: message text is empty", 0)
	}
	e.send(o, map[string]any{"text": "Второе"}, 201)
	e.tick()
	for i := 0; i < 6; i++ {
		e.again()
	}
	if _, ms := e.tg.State(); strings.Contains(fmt.Sprint(ms), "не прошло в Telegram") {
		t.Error("пометка есть, а письма нет")
	}
	e.again()
	if e.last().Text != "Второе" {
		t.Errorf("сообщение потеряно: %q", e.last().Text)
	}
}
