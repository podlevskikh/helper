package support

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/photostore"
)

const (
	tick        = 5 * time.Second
	jobTimeout  = 90 * time.Second
	mailAfter   = 3 // столько неудач подряд — сообщение человека уходит ещё и письмом
	mailOlder   = 5 * time.Minute
	mailEvery   = 15 * time.Minute
	refuseAfter = 5               // столько отказов именно этому сообщению — дальше не пробуем
	noButtons   = 5 * time.Minute // столько ответ ждёт, если подтверждение с кнопкой не отправилось
	// maxTranslateDay — сообщений одного человека за сутки, которые переводим.
	maxTranslateDay = 60
	maxTGText       = 4000
	keepDoneFor     = 48 * time.Hour
)

// Run — очередь и доставка, на ведущем сервере, пока жив ctx.
func (s *Service) Run(ctx context.Context) {
	if s == nil {
		return
	}
	// Доставка — отдельно: медленный перевод или Telegram не должны задерживать созревшие ответы.
	// Журнал базы не подменяем: у него значения параметров скрыты, а здесь в них тексты людей.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		every(ctx, tick, func() { safe("доставка", s.deliver) })
	}()
	defer wg.Wait()
	t, slow := time.NewTicker(tick), time.NewTicker(time.Minute)
	defer t.Stop()
	defer slow.Stop()
	hooked, nextHook, nextSweep := false, time.Time{}, time.Now().Add(time.Hour) // уборка — не сразу: базу могли ещё не восстановить
	upkeep := func() {
		now := time.Now()
		if !hooked || now.After(nextHook) { // не подключился — ещё раз через минуту
			safe("вебхук", func() { hooked = s.setWebhook(ctx) })
			nextHook = now.Add(time.Hour)
		}
		if now.After(nextSweep) {
			safe("уборка", func() { s.sweep(ctx) })
			nextSweep = now.Add(time.Hour)
		}
		safe("запасные письма", s.mailWaiting)
	}
	upkeep()
	for {
		select {
		case <-ctx.Done():
			return
		case <-slow.C:
			upkeep()
		case <-t.C:
			s.work(ctx)
		case <-s.wake:
			s.work(ctx)
		}
	}
}

func every(ctx context.Context, d time.Duration, f func()) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f()
		}
	}
}

func safe(what string, f func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("support: %s: паника: %v", what, r)
		}
	}()
	f()
}

// HookBase — адрес сервера для вебхука (ставит cmd/server); пусто — вебхук не подключаем.
var HookBase string

func (s *Service) setWebhook(ctx context.Context) bool {
	if s.Cfg.Token == "" || !s.Cfg.Hook || HookBase == "" {
		return true
	}
	err := s.tg.call(ctx, "setWebhook", map[string]any{"url": HookBase + "/telegram/support/" + s.HookPath(), "secret_token": s.HookHeader(),
		"allowed_updates": []string{"message", "edited_message", "callback_query", "message_reaction"}, "max_connections": 5}, nil)
	if err != nil {
		log.Printf("support: вебхук не подключён: %v", err)
	}
	return err == nil
}

// Tick — доставить созревшие ответы и сделать дела очереди.
func (s *Service) Tick(ctx context.Context) {
	s.deliver()
	s.work(ctx)
}

// work — дела очереди, пока не кончатся.
func (s *Service) work(ctx context.Context) {
	if time.Now().Before(s.pausedUntil) {
		return
	}
	kinds := []string{jobPost, jobAnswer, jobConfirm, jobCard, jobNote, jobClose, jobDrop, jobFiles}
	switch { // чат выключили или ещё настраивают: остальные дела ждут
	case s.Cfg.Token == "":
		kinds = []string{jobFiles}
	case s.Cfg.ChatID == 0:
		kinds = []string{jobNote, jobFiles}
	}
	for ctx.Err() == nil {
		var jobs []models.SupportJob
		// Дела одной переписки — по порядку: пока не сделано раннее, поздние ждут. Только ответ не ждёт сообщений человека,
		// которые Telegram не принимает: они могут повторяться часами.
		if err := s.DB.Raw(`SELECT * FROM support_jobs j WHERE done_at IS NULL AND run_at <= ? AND kind IN ? AND (thread_id = 0 OR NOT EXISTS (
			SELECT 1 FROM support_jobs e WHERE e.thread_id = j.thread_id AND e.done_at IS NULL AND e.id < j.id
			AND (e.kind <> 'post' OR j.kind = 'post'))) ORDER BY id LIMIT 20`,
			time.Now(), kinds).Scan(&jobs).Error; err != nil {
			log.Printf("support: очередь: %v", err)
			return
		}
		if len(jobs) == 0 {
			return
		}
		for _, j := range jobs {
			if ctx.Err() != nil {
				return
			}
			if !s.runJob(ctx, j) {
				return
			}
		}
	}
}

// runJob — одно дело. false — Telegram просит подождать: остальные дела тоже ждут.
func (s *Service) runJob(ctx context.Context, j models.SupportJob) bool {
	jctx, cancel := context.WithTimeout(ctx, jobTimeout)
	defer cancel()
	err := errors.New("паника") // дело с паникой откладывается, как любой сбой
	safe("дело "+j.Kind, func() { err = s.do(jctx, j) })
	if err == nil || errors.Is(err, gorm.ErrRecordNotFound) { // переписки уже нет — делать нечего
		s.DB.Model(&models.SupportJob{}).Where("id = ?", j.ID).Updates(map[string]any{"done_at": time.Now(), "text": ""})
		return true
	}
	if ctx.Err() != nil {
		return false // сервер останавливается: дело останется
	}
	var te *tgError
	if errors.As(err, &te) && te.Code == 429 {
		wait := max(te.RetryAfter, time.Second) + time.Second
		s.pausedUntil = time.Now().Add(wait)
		s.DB.Model(&models.SupportJob{}).Where("id = ?", j.ID).Update("run_at", s.pausedUntil)
		return false
	}
	tries := j.Tries + 1
	log.Printf("support: дело %s, попытка %d: %v", j.Kind, tries, err)
	if j.Kind == jobPost && tries >= mailAfter {
		s.DB.Model(&models.SupportJob{}).Where("id = ?", j.ID).Update("tries", tries)
		s.mailWaiting()
	}
	if j.Kind == jobPost && tries >= refuseAfter && refused(err) && s.mailed(j.MessageID) {
		// Telegram отказал именно этому сообщению: оно уже в почте, следующие ждать не должны.
		if t, terr := s.thread(j.ThreadID); terr == nil && t.TopicID != 0 {
			if e := s.note(s.DB, s.Cfg.ChatID, t.TopicID, t.ID, "Одно сообщение не прошло в Telegram. Оно в почте "+mail.SupportAddress(), fmt.Sprintf("refused:%d", j.MessageID)); e != nil {
				log.Printf("support: %v", e)
			}
		}
		s.DB.Model(&models.SupportJob{}).Where("id = ?", j.ID).Updates(map[string]any{"done_at": time.Now(), "tries": tries})
		return true
	}
	// Сообщения людей ждут Telegram сколько нужно, удаление данных — тоже; служебное, которое не вышло 20 раз,
	// не должно держать очередь.
	if tries >= 20 && (j.Kind == jobConfirm || j.Kind == jobCard || j.Kind == jobNote || j.Kind == jobClose) {
		s.DB.Model(&models.SupportJob{}).Where("id = ?", j.ID).Updates(map[string]any{"done_at": time.Now(), "tries": tries, "text": ""})
		return true
	}
	wait := min(time.Hour, 10*time.Second<<min(tries-1, 10))
	if tries >= 20 && (j.Kind == jobDrop || j.Kind == jobFiles) {
		wait = 6 * time.Hour
	}
	s.DB.Model(&models.SupportJob{}).Where("id = ?", j.ID).Updates(map[string]any{"tries": tries, "run_at": time.Now().Add(wait)})
	return true
}

func (s *Service) do(ctx context.Context, j models.SupportJob) error {
	switch j.Kind {
	case jobPost:
		return s.post(ctx, j.MessageID)
	case jobAnswer:
		return s.answer(ctx, j.MessageID)
	case jobConfirm:
		return s.confirm(ctx, j.MessageID)
	case jobCard:
		t, err := s.thread(j.ThreadID)
		if err != nil || t.TopicID == 0 {
			return err
		}
		return s.card(ctx, &t)
	case jobNote:
		_, err := s.tg.send(ctx, j.ChatID, j.TopicID, j.Text, nil)
		if topicGone(err) {
			return nil
		}
		return err
	case jobClose:
		t, err := s.thread(j.ThreadID)
		if err != nil || t.TopicID == 0 || t.Status != models.SupportResolved {
			return err
		}
		if err := s.topic(ctx, "closeForumTopic", t.TopicID); err != nil {
			return err
		}
		return s.DB.Model(&t).Update("topic_closed", true).Error
	case jobDrop:
		if j.ChatID != s.Cfg.ChatID {
			err := s.tg.call(ctx, "deleteForumTopic", map[string]any{"chat_id": j.ChatID, "message_thread_id": j.TopicID}, nil)
			var te *tgError
			if errors.As(err, &te) && (te.Code == 400 || te.Code == 403) { // прежняя группа: темы или бота там уже нет
				log.Printf("support: тема в прежней группе не удалена: %v", err)
				return nil
			}
			return err
		}
		return s.topic(ctx, "deleteForumTopic", j.TopicID)
	case jobFiles:
		return s.dropFiles(ctx, j.Text)
	}
	return nil
}

func (s *Service) thread(id uint) (models.SupportThread, error) {
	var t models.SupportThread
	err := s.DB.First(&t, id).Error
	if t.TopicChat != s.Cfg.ChatID { // группу сменили: в новой темы ещё нет
		t.TopicID, t.CardID, t.CardText, t.TopicClosed = 0, 0, "", false
	}
	return t, err
}

// topic — действие с темой; темы уже нет или она в этом состоянии — не ошибка.
func (s *Service) topic(ctx context.Context, method string, topic int64) error {
	err := s.tg.call(ctx, method, map[string]any{"chat_id": s.Cfg.ChatID, "message_thread_id": topic}, nil)
	if topicGone(err) || harmless(err) {
		return nil
	}
	return err
}

func (s *Service) dropFiles(ctx context.Context, prefix string) error {
	if !strings.HasPrefix(prefix, "support/") || len(prefix) < len("support/")+10 {
		return nil
	}
	if s.Photos == nil { // хранилище выключили: удалим, когда вернётся
		return errors.New("хранилище фото выключено, удаление ждёт")
	}
	objs, err := s.Photos.List(ctx, prefix)
	if err != nil {
		return err
	}
	for _, o := range objs {
		if err := s.Photos.Delete(ctx, o.Key); err != nil {
			return err
		}
	}
	return nil
}

// ── Сообщение человека → тема ───────────────────────────────────────────────

func (s *Service) post(ctx context.Context, id uint) error {
	var m models.SupportMessage
	if err := s.DB.First(&m, id).Error; err != nil {
		return err
	}
	t, err := s.thread(m.ThreadID)
	if err != nil {
		return err
	}
	var u models.User
	if err := s.DB.First(&u, t.UserID).Error; err != nil {
		return err
	}
	if err := s.ensureTopic(ctx, &t, u, m); err != nil {
		return err
	}
	if m.TGParts == 0 { // начали отправлять — перевод уже не меняем
		if err := s.translateIncoming(ctx, &m, &t, u); err != nil {
			return err
		}
	}
	if err = s.sendIncoming(ctx, t, &m); err == nil {
		err = s.postPhotos(ctx, t, m)
	}
	if topicGone(err) { // тему удалили: следующая попытка начнёт сообщение в новой
		s.DB.Model(&t).Updates(map[string]any{"topic_id": 0, "card_id": 0, "card_text": "", "topic_closed": false})
		s.DB.Model(&m).Updates(map[string]any{"tg_message_id": 0, "tg_parts": 0})
	}
	return err
}

func (s *Service) ensureTopic(ctx context.Context, t *models.SupportThread, u models.User, m models.SupportMessage) error {
	if t.TopicID == 0 {
		var old models.SupportThread
		if err := s.DB.First(&old, t.ID).Error; err != nil {
			return err
		}
		var out struct {
			ID int64 `json:"message_thread_id"`
		}
		if err := s.tg.call(ctx, "createForumTopic", map[string]any{"chat_id": s.Cfg.ChatID, "name": topicName(u, m.Role)}, &out); err != nil {
			return err
		}
		res := s.DB.Model(&models.SupportThread{}).Where("id = ?", t.ID).Updates(map[string]any{"topic_id": out.ID, "topic_chat": s.Cfg.ChatID, "topic_closed": false, "card_id": 0, "card_text": ""})
		if res.Error != nil || res.RowsAffected == 0 { // аккаунт удалили, пока создавали тему
			if e := enqueue(s.DB, models.SupportJob{Kind: jobDrop, ChatID: s.Cfg.ChatID, TopicID: out.ID}); e != nil {
				log.Printf("support: лишняя тема: %v", e)
			}
			if res.Error != nil {
				return res.Error
			}
			return gorm.ErrRecordNotFound
		}
		if old.TopicID != 0 && old.TopicChat != s.Cfg.ChatID { // группу сменили: в прежней имя человека не оставляем
			if err := enqueue(s.DB, models.SupportJob{Kind: jobDrop, ChatID: old.TopicChat, TopicID: old.TopicID}); err != nil {
				return err
			}
		}
		t.TopicID, t.TopicClosed, t.CardID, t.CardText = out.ID, false, 0, ""
	}
	if t.TopicClosed {
		if err := s.topic(ctx, "reopenForumTopic", t.TopicID); err != nil {
			return err
		}
		if err := s.DB.Model(t).Update("topic_closed", false).Error; err != nil {
			return err
		}
	}
	if t.CardID == 0 {
		err := s.card(ctx, t)
		if topicGone(err) {
			s.DB.Model(t).Updates(map[string]any{"topic_id": 0, "card_id": 0, "card_text": ""})
		}
		return err
	}
	return nil
}

func roleName(role string) string {
	switch models.Role(role) {
	case models.RoleOwner, models.RoleAdmin:
		return "ведёт дом"
	case models.RoleManager:
		return "член семьи"
	case models.RoleHelper:
		return "помощник"
	}
	return "без дома"
}

func personName(u models.User) string { // почты в Telegram нет: без имени — так и пишем
	prefix, _, _ := strings.Cut(u.Email, "@") // при регистрации без имени оно берётся из почты
	if n := oneLine(u.Name, 60); n != "" && !strings.Contains(n, "@") && !strings.EqualFold(n, prefix) {
		return n
	}
	return "Без имени"
}

func topicName(u models.User, role string) string { return personName(u) + " · " + roleName(role) }

// card — закреплённая карточка: без почты и названия дома.
func (s *Service) card(ctx context.Context, t *models.SupportThread) error {
	var u models.User
	if err := s.DB.First(&u, t.UserID).Error; err != nil {
		return err
	}
	var m models.SupportMessage
	if err := s.DB.Where("thread_id = ? AND author = ?", t.ID, models.SupportByUser).Order("id DESC").First(&m).Error; err != nil {
		return err
	}
	lang := t.Lang
	if lang == "" {
		lang = u.Locale
	}
	parts := []string{upper(roleName(m.Role)), "пишет " + langName(lang), device(m), "версия " + orDash(m.AppVersion),
		fmt.Sprintf("аккаунт %d", u.ID), "с " + u.CreatedAt.Format("02.01.2006")}
	text := strings.Join(parts, " · ")
	if t.AnswerAgentID != nil {
		text += "\nОтвечает " + s.agentName(*t.AnswerAgentID)
	}
	if t.CardID != 0 {
		if text == t.CardText {
			return nil
		}
		if err := s.tg.edit(ctx, s.Cfg.ChatID, t.CardID, text, nil); err != nil && !harmless(err) {
			return err
		}
		return s.DB.Model(t).Update("card_text", text).Error
	}
	id, err := s.tg.send(ctx, s.Cfg.ChatID, t.TopicID, text, nil)
	if err != nil {
		return err
	}
	if err := s.DB.Model(t).Updates(map[string]any{"card_id": id, "card_text": text}).Error; err != nil {
		return err
	}
	t.CardID, t.CardText = id, text
	if err := s.tg.call(ctx, "pinChatMessage", map[string]any{"chat_id": s.Cfg.ChatID, "message_id": id, "disable_notification": true}, nil); err != nil {
		log.Printf("support: карточка не закреплена: %v", err) // нет права закреплять — переписке не мешает
	}
	return nil
}

func (s *Service) agentName(id uint) string {
	var a models.SupportAgent
	s.DB.First(&a, id)
	return a.DisplayName
}

func device(m models.SupportMessage) string {
	p := map[string]string{"ios": "iPhone", "android": "Android", "web": "сайт"}[m.Platform]
	if p == "" {
		p = "устройство неизвестно"
	}
	if m.OS != "" && m.OS != "?" {
		p += " (" + m.OS + ")"
	}
	return p
}

func orDash(s string) string {
	if s == "" || s == "?" {
		return "—"
	}
	return s
}

func upper(s string) string {
	r := []rune(s)
	return strings.ToUpper(string(r[:1])) + string(r[1:])
}

// translateIncoming — язык сообщения и перевод на русский. Не вышел — язык остаётся пустым.
func (s *Service) translateIncoming(ctx context.Context, m *models.SupportMessage, t *models.SupportThread, u models.User) error {
	if !hasLetters(m.Text) || m.Translated != "" || m.Lang == "ru" {
		return nil
	}
	lang, text := "", ""
	if surelyRussian(m.Text, u.Locale) {
		lang = "ru"
	} else {
		var today int64
		if err := s.DB.Model(&models.SupportMessage{}).Where("thread_id = ? AND author = ? AND created_at > ?", m.ThreadID, models.SupportByUser, time.Now().Add(-24*time.Hour)).
			Count(&today).Error; err != nil {
			return err
		}
		out, terr := Translated{}, error(errNoTranslation)
		if today <= maxTranslateDay { // один человек не должен выбрать общий лимит месяца
			out, terr = translate(ctx, s.DB, m.Text, "ru")
		}
		if terr != nil {
			log.Printf("support: перевод сообщения: %v", terr)
		} else if lang = normLang(out.Lang); lang != "ru" && out.Text != m.Text {
			text = out.Text
		}
	}
	m.Lang, m.Translated = lang, text
	if err := s.DB.Model(m).Updates(map[string]any{"lang": lang, "translated": text}).Error; err != nil {
		return err
	}
	if lang != t.Lang && lang != "" {
		if err := s.DB.Model(t).Update("lang", lang).Error; err != nil {
			return err
		}
		if err := s.card(ctx, t); err != nil {
			log.Printf("support: карточка: %v", err)
		}
	}
	return nil
}

// sendIncoming — текст в тему. Длинный уходит кусками; сбой посередине — повтор продолжит со следующего (TGParts).
func (s *Service) sendIncoming(ctx context.Context, t models.SupportThread, m *models.SupportMessage) error {
	head := map[string]string{"week7": "На вопрос «Чего не хватило?»:\n", "crash": "С экрана сбоя:\n"}[m.Kind]
	text := m.Text
	if text == "" {
		text = "Фото без текста"
	}
	parts, newScreen := []string{head + text}, ""
	if m.Translated != "" {
		parts = append(parts, "Перевод: "+m.Translated)
	} else if m.Lang == "" && hasLetters(m.Text) {
		parts = append(parts, "Перевод не получился")
	}
	if sc := screenName(m.Screens); sc != "" && sc != t.LastScreen {
		parts = append(parts, "экран: "+sc)
		newScreen = sc
	}
	texts := []string{strings.Join(parts, "\n\n")}
	if utf16Len(texts[0]) > maxTGText {
		texts = nil
		for _, p := range parts {
			texts = append(texts, chunks(p, maxTGText)...)
		}
	}
	if m.TGParts >= len(texts) {
		return nil
	}
	for _, x := range texts[m.TGParts:] {
		id, err := s.tg.send(ctx, s.Cfg.ChatID, t.TopicID, x, nil)
		if err != nil {
			return err
		}
		if m.TGMessageID == 0 {
			m.TGMessageID = id
		}
		m.TGParts++
		if err := s.DB.Model(m).Updates(map[string]any{"tg_message_id": m.TGMessageID, "tg_parts": m.TGParts}).Error; err != nil {
			return err
		}
		s.ref(t.ID, m.ID, id)
	}
	if newScreen != "" {
		s.DB.Model(&models.SupportThread{}).Where("id = ?", t.ID).Update("last_screen", newScreen)
	}
	return nil
}

// postPhotos — фото байтами из бакета. Редкий случай: Telegram принял, а ответ потерялся — повтор пришлёт их ещё раз.
func (s *Service) postPhotos(ctx context.Context, t models.SupportThread, m models.SupportMessage) error {
	var ps []models.SupportPhoto
	if err := s.DB.Where("message_id = ?", m.ID).Order("position").Find(&ps).Error; err != nil || len(ps) == 0 {
		return err
	}
	if s.Photos == nil {
		_, err := s.tg.send(ctx, s.Cfg.ChatID, t.TopicID, "Фото есть, но хранилище сейчас выключено", nil)
		return err
	}
	var files [][]byte
	for _, p := range ps {
		b, err := s.Photos.ReadPrefix(ctx, p.Key, MaxPhotoBytes)
		if err != nil {
			return errors.New("фото из хранилища не прочитано")
		}
		files = append(files, b)
	}
	ids, err := s.tg.photos(ctx, s.Cfg.ChatID, t.TopicID, files)
	if err != nil {
		var te *tgError
		if errors.As(err, &te) && te.Code == 400 && !topicGone(err) { // Telegram не принял файл: повтор не поможет
			log.Printf("support: фото не приняты: %v", err)
			_, err = s.tg.send(ctx, s.Cfg.ChatID, t.TopicID, "Фото не прошло в Telegram", nil)
		}
		return err
	}
	for _, id := range ids {
		s.ref(t.ID, m.ID, id)
	}
	return nil
}

func (s *Service) ref(threadID, messageID uint, tg int64) {
	if _, err := addRef(s.DB, s.Cfg.ChatID, tg, threadID, messageID); err != nil {
		log.Printf("support: связь с Telegram: %v", err)
	}
}

// mailWaiting — запасной путь: сообщения, которые не попадают в тему дольше 5 минут или после трёх неудач, — одним
// письмом на все, не чаще раза в 15 минут (почта общая с кодами входа). Дела остаются в очереди.
func (s *Service) mailWaiting() {
	if time.Since(s.mailedAt) < mailEvery {
		return
	}
	var ms []struct {
		ID, UserID uint
		Text       string
		Photos     int
	}
	if err := s.DB.Raw(`SELECT m.id, t.user_id, m.text, (SELECT count(*) FROM support_photos p WHERE p.message_id = m.id) AS photos
		FROM support_messages m JOIN support_threads t ON t.id = m.thread_id
		JOIN support_jobs j ON j.message_id = m.id AND j.kind = 'post' AND j.done_at IS NULL
		WHERE m.author = 'user' AND m.tg_parts = 0 AND m.mailed_at IS NULL AND (m.created_at < ? OR j.tries >= ?) ORDER BY m.id LIMIT 50`,
		time.Now().Add(-mailOlder), mailAfter).Scan(&ms).Error; err != nil {
		log.Printf("support: запасное письмо: %v", err)
		return
	}
	if len(ms) == 0 {
		return
	}
	s.mailedAt = time.Now()
	ids := make([]uint, 0, len(ms))
	text := "Telegram не принимает сообщения из чата поддержки. Они придут и в темы, когда он ответит. Отвечать лучше там: ответ попадёт человеку в приложение.\n"
	for _, m := range ms {
		ids = append(ids, m.ID)
		text += fmt.Sprintf("\nАккаунт: %d\nФото: %d\nСо слов человека:\n%s\n", m.UserID, m.Photos, m.Text)
	}
	if err := mail.SendWithin(mail.Message{To: mail.SupportAddress(), Subject: "Чат поддержки: Telegram не принял сообщения", Text: text}, 10*time.Second); err != nil {
		log.Printf("support: запасное письмо не ушло: %s", mail.SafeError(err))
		return
	}
	if err := s.DB.Model(&models.SupportMessage{}).Where("id IN ?", ids).Update("mailed_at", time.Now()).Error; err != nil {
		log.Printf("support: запасное письмо: %v", err)
	}
}

// refused — Telegram отказал самому тексту: повтор не поможет. Остальные отказы — про группу или бота, их ждём.
func refused(err error) bool {
	var e *tgError
	if !errors.As(err, &e) || e.Code != 400 {
		return false
	}
	t := strings.ToLower(e.Text)
	return strings.Contains(t, "text is empty") || strings.Contains(t, "text must be non-empty") || strings.Contains(t, "message is too long")
}

func (s *Service) mailed(id uint) bool {
	var n int64
	return s.DB.Model(&models.SupportMessage{}).Where("id = ? AND mailed_at IS NOT NULL", id).Count(&n).Error == nil && n > 0
}

// ── Ответ → перевод → подтверждение → доставка ──────────────────────────────

func (s *Service) answer(ctx context.Context, id uint) error {
	var m models.SupportMessage
	if err := s.DB.First(&m, id).Error; err != nil {
		return err
	}
	if m.State == models.SupportTranslating {
		t, err := s.thread(m.ThreadID)
		if err != nil {
			return err
		}
		lang := t.Lang
		if lang == "" {
			s.DB.Model(&models.User{}).Select("locale").Where("id = ?", t.UserID).Scan(&lang)
		}
		up := map[string]any{"state": models.SupportPending, "lang": "ru", "translated": ""}
		if lang != "ru" && lang != "" && hasLetters(m.Text) {
			out, terr := translate(ctx, s.DB, m.Text, lang)
			switch {
			case terr != nil:
				log.Printf("support: перевод ответа: %v", terr)
				up["state"], up["lang"] = models.SupportFailed, lang
			case out.Text != m.Text:
				up["lang"], up["translated"] = lang, out.Text
			default: // уже на языке человека
				up["lang"] = lang
			}
		}
		if up["state"] == models.SupportPending {
			up["deliver_at"] = time.Now().Add(noButtons)
		}
		// Правка, пока переводили, увеличила rev: этот перевод устарел, для нового есть своё дело.
		if err := s.DB.Model(&models.SupportMessage{}).Where("id = ? AND rev = ? AND state = ?", id, m.Rev, models.SupportTranslating).
			Updates(up).Error; err != nil {
			return err
		}
		if err := s.DB.First(&m, id).Error; err != nil {
			return err
		}
	}
	if err := s.confirm(ctx, id); err != nil {
		return err
	}
	// Минута на отмену — с момента, когда кнопка появилась. Не появилась — ответ уйдёт сам через noButtons.
	return s.DB.Model(&models.SupportMessage{}).Where("id = ? AND rev = ? AND state = ?", id, m.Rev, models.SupportPending).
		Update("deliver_at", time.Now().Add(undoFor)).Error
}

// confirm — сообщение бота под ответом: что с ним и кнопки. Нет ещё — отправить, есть — поправить.
func (s *Service) confirm(ctx context.Context, id uint) error {
	var m models.SupportMessage
	if err := s.DB.First(&m, id).Error; err != nil {
		return err
	}
	t, err := s.thread(m.ThreadID)
	if err != nil {
		return err
	}
	if m.State == models.SupportTranslating || t.TopicID == 0 {
		return nil
	}
	var u models.User
	if err := s.DB.First(&u, t.UserID).Error; err != nil {
		return err
	}
	texts, kb := confirmation(m, personName(u))
	if m.ConfirmID != 0 {
		if err := s.tg.edit(ctx, s.Cfg.ChatID, m.ConfirmID, texts, kb); err != nil && !harmless(err) && !topicGone(err) {
			return err
		}
		return nil
	}
	cid, err := s.tg.send(ctx, s.Cfg.ChatID, t.TopicID, texts, kb)
	if topicGone(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.DB.Model(&m).Update("confirm_id", cid).Error
}

func confirmation(m models.SupportMessage, name string) (string, [][]button) {
	data := func(act string) string { return fmt.Sprintf("%s:%d:%d", act, m.ID, m.Rev) }
	who := name
	if m.Lang != "" && m.Lang != "ru" {
		who += ", " + langName(m.Lang)
	}
	done := []button{{"Решено — закрыть тему", data("done")}}
	var row []button
	if m.Translated != "" && !m.ShowText {
		row = append(row, button{"Показать перевод", data("show")})
	}
	switch m.State {
	case models.SupportCanceled:
		return "Отменено. " + name + " это сообщение не увидит", nil
	case models.SupportFailed:
		return "Перевод не получился. " + name + " пишет " + langName(m.Lang),
			[][]button{{{"Отправить как есть", data("asis")}, {"Не отправлять", data("cancel")}}}
	case models.SupportDelivered:
		text := "✓ Доставлено: " + who
		if m.ShowText {
			text += "\n" + m.Translated
		}
		if len(row) > 0 {
			return clipTG(text), [][]button{row, done}
		}
		return clipTG(text), [][]button{done}
	}
	text := "✓ Отправлено: "
	if m.Edited {
		text = "✓ Исправлено: "
	}
	text += who + "\n"
	if m.ShowText {
		text += m.Translated
	} else {
		text += "Доставлю через минуту"
	}
	return clipTG(text), [][]button{append(row, button{"Отменить · 1 мин", data("cancel")}), done}
}

func clipTG(s string) string {
	if c := chunks(s, maxTGText); len(c) > 1 {
		return c[0] + "…"
	}
	return s
}

// deliver — ответы, у которых прошла минута: появляются у человека и уходят пушем.
func (s *Service) deliver() {
	if !s.On() { // чат выключили: ответы подождут, иначе push позовёт в чат, которого нет
		return
	}
	var due []models.SupportMessage
	if err := s.DB.Where("state = ? AND deliver_at <= ?", models.SupportPending, time.Now()).Order("deliver_at, id").Limit(100).Find(&due).Error; err != nil {
		log.Printf("support: доставка: %v", err)
		return
	}
	for _, m := range due {
		if err := s.deliverOne(m); err != nil {
			log.Printf("support: доставка: %v", err)
			// Не вышло — через минуту, чтобы одна строка не заняла место остальных.
			s.DB.Model(&models.SupportMessage{}).Where("id = ? AND state = ?", m.ID, models.SupportPending).Update("deliver_at", time.Now().Add(time.Minute))
		}
	}
}

func (s *Service) deliverOne(m models.SupportMessage) error {
	now := time.Now()
	var t models.SupportThread
	var org uint
	sent := false
	err := s.DB.Transaction(func(tx *gorm.DB) error {
		// Сначала переписка, потом сообщение — в том же порядке, что удаление аккаунта.
		if err := lockThread(tx, m.ThreadID); err != nil {
			return err
		}
		// Условие повторяет отбор: отмена или правка в эту секунду побеждает, и сообщение не уйдёт.
		res := tx.Model(&models.SupportMessage{}).Where("id = ? AND state = ? AND rev = ? AND deliver_at <= ?", m.ID, models.SupportPending, m.Rev, now).
			Updates(map[string]any{"state": models.SupportDelivered, "visible_at": now})
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		if err := tx.First(&t, m.ThreadID).Error; err != nil {
			return err
		}
		if err := tx.Model(&t).Update("last_message_at", now).Error; err != nil {
			return err
		}
		if err := tx.Raw(`SELECT organization_id FROM memberships WHERE user_id = ? AND status = ? ORDER BY id LIMIT 1`, t.UserID, models.MembershipActive).Scan(&org).Error; err != nil {
			return err
		}
		name := "Таня"
		if m.AgentID != nil {
			var a models.SupportAgent
			if err := tx.First(&a, *m.AgentID).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if a.DisplayName != "" {
				name = a.DisplayName
			}
		}
		sent = true
		notify.SupportReply(tx, t.UserID, org, m.ID, name, shown(m))
		return enqueue(tx, models.SupportJob{ThreadID: t.ID, Kind: jobConfirm, MessageID: m.ID})
	})
	if errors.Is(err, errThreadGone) {
		return nil
	}
	if err == nil && sent && s.OnDelivered != nil {
		s.OnDelivered(t.UserID, org, s.waited(t.ID, m.ID, now), m.Translated != "")
	}
	return err
}

// waited — сколько часов человек ждал: от первого сообщения после прошлого ответа. Второй ответ подряд — 0.
func (s *Service) waited(threadID, messageID uint, now time.Time) int {
	var asked sql.NullTime
	if err := s.DB.Raw(`SELECT min(created_at) FROM support_messages WHERE thread_id = ? AND author = 'user' AND created_at > COALESCE(
		(SELECT max(visible_at) FROM support_messages WHERE thread_id = ? AND author = 'agent' AND id <> ?), 'epoch')`, threadID, threadID, messageID).
		Row().Scan(&asked); err != nil {
		log.Printf("support: время ответа: %v", err)
	}
	if !asked.Valid {
		return 0
	}
	return max(0, min(int(now.Sub(asked.Time).Hours()), 1000))
}

// shown — что видит человек: перевод, если он есть.
func shown(m models.SupportMessage) string {
	if m.Translated != "" && m.Author == models.SupportByAgent {
		return m.Translated
	}
	return m.Text
}

// ── Уборка ──────────────────────────────────────────────────────────────────

// sweep — раз в час: брошенные загрузки, сделанные дела, старые закрытые переписки.
func (s *Service) sweep(ctx context.Context) {
	Sweep(s.DB, time.Now())
	SweepFiles(ctx, s.DB, s.Photos, time.Now())
}

// SweepFiles — файлы support/ старше суток, на которые не осталось ссылки: сбой между базой и хранилищем.
func SweepFiles(ctx context.Context, db *gorm.DB, store photostore.Store, now time.Time) {
	if store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// Список файлов — до списка строк: загруженное между запросами моложе суток и не тронуто.
	objs, err := store.List(ctx, "support/")
	if err != nil {
		log.Printf("support: уборка файлов: %v", err)
		return
	}
	var keys []string
	if err := db.Model(&models.SupportPhoto{}).Pluck("key", &keys).Error; err != nil {
		log.Printf("support: уборка файлов: %v", err)
		return
	}
	known := map[string]bool{}
	for _, k := range keys {
		known[k] = true
	}
	found := 0
	for _, o := range objs {
		if known[o.Key] {
			found++
		}
	}
	// Базе не знакомо большинство файлов — похоже, она не та или ещё не восстановлена. Чужое не удаляем.
	if len(objs)-found > max(found, 20) || found == 0 && len(objs) > 0 {
		log.Printf("support: уборка файлов пропущена: в хранилище %d, в базе из них %d", len(objs), found)
		return
	}
	for _, o := range objs {
		if known[o.Key] || o.Modified.IsZero() || o.Modified.After(now.Add(-24*time.Hour)) {
			continue
		}
		if err := store.Delete(ctx, o.Key); err != nil {
			log.Printf("support: уборка файлов: %v", err)
			return
		}
	}
}

func Sweep(db *gorm.DB, now time.Time) {
	var ps []models.SupportPhoto
	db.Where("message_id IS NULL AND created_at < ?", now.Add(-UploadTTL)).Limit(500).Find(&ps)
	for _, p := range ps {
		err := db.Transaction(func(tx *gorm.DB) error {
			res := tx.Where("id = ? AND message_id IS NULL", p.ID).Delete(&models.SupportPhoto{})
			if res.Error != nil || res.RowsAffected == 0 {
				return res.Error
			}
			return enqueue(tx, models.SupportJob{Kind: jobFiles, Text: p.Key})
		})
		if err != nil {
			log.Printf("support: уборка фото: %v", err)
		}
	}
	db.Where("done_at < ?", now.Add(-keepDoneFor)).Delete(&models.SupportJob{})
	var ts []models.SupportThread
	// Старые закрытые и те, чей аккаунт удалила версия сервера без чата (выкатка, откат).
	const stale = "(status = ? AND last_message_at < ?) OR NOT EXISTS (SELECT 1 FROM users u WHERE u.id = support_threads.user_id)"
	args := []any{models.SupportResolved, now.AddDate(0, -keepResolvedMonths, 0)}
	db.Where(stale, args...).Limit(200).Find(&ts)
	for _, t := range ts {
		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := lockThread(tx, t.ID); err != nil {
				return err
			}
			var n int64 // под замком ещё раз: человек мог только что написать
			if err := tx.Model(&models.SupportThread{}).Where("id = ?", t.ID).Where(stale, args...).Count(&n).Error; err != nil || n == 0 {
				return err
			}
			return deleteThread(tx, t)
		}); err != nil && !errors.Is(err, errThreadGone) {
			log.Printf("support: уборка переписки: %v", err)
		}
	}
}
