package support

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// Обновления Telegram. Берём только то, что нужно; чужое — 200 без действий.

type tgUser struct {
	ID    int64 `json:"id"`
	IsBot bool  `json:"is_bot"`
}

type tgChat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type tgMessage struct {
	MessageID    int64   `json:"message_id"`
	ThreadID     int64   `json:"message_thread_id"`
	IsTopic      bool    `json:"is_topic_message"`
	From         *tgUser `json:"from"`
	SenderChat   *tgChat `json:"sender_chat"`
	Chat         tgChat  `json:"chat"`
	Text         string  `json:"text"`
	MediaGroupID string  `json:"media_group_id"`
	EditDate     int64   `json:"edit_date"`

	Photo     json.RawMessage `json:"photo"`
	Video     json.RawMessage `json:"video"`
	Voice     json.RawMessage `json:"voice"`
	VideoNote json.RawMessage `json:"video_note"`
	Audio     json.RawMessage `json:"audio"`
	Document  json.RawMessage `json:"document"`
	Sticker   json.RawMessage `json:"sticker"`
	Animation json.RawMessage `json:"animation"`

	TopicClosed   json.RawMessage `json:"forum_topic_closed"`
	TopicReopened json.RawMessage `json:"forum_topic_reopened"`
}

func (m tgMessage) media() bool {
	for _, r := range []json.RawMessage{m.Photo, m.Video, m.Voice, m.VideoNote, m.Audio, m.Document, m.Sticker, m.Animation} {
		if len(r) > 0 && string(r) != "null" {
			return true
		}
	}
	return false
}

// Update — одно обновление.
type Update struct {
	Message  *tgMessage `json:"message"`
	Edited   *tgMessage `json:"edited_message"`
	Callback *struct {
		ID      string     `json:"id"`
		From    tgUser     `json:"from"`
		Message *tgMessage `json:"message"`
		Data    string     `json:"data"`
	} `json:"callback_query"`
	Reaction *struct {
		Chat      tgChat            `json:"chat"`
		MessageID int64             `json:"message_id"`
		User      *tgUser           `json:"user"`
		New       []json.RawMessage `json:"new_reaction"`
	} `json:"message_reaction"`
}

// CheckSecrets — секрет в адресе и в заголовке, сравнение за постоянное время.
func (s *Service) CheckSecrets(path, header string) bool {
	a := subtle.ConstantTimeCompare([]byte(path), []byte(s.HookPath()))
	b := subtle.ConstantTimeCompare([]byte(header), []byte(s.HookHeader()))
	return s.Cfg.Token != "" && a&b == 1
}

const (
	strangerText = "Это служебный бот Helper's Day. Написать нам можно в приложении: Аккаунт → «Написать нам»"
	lateText     = "Уже доставлено. Напишите ещё одно сообщение"
)

// Handle — обработать обновление. Ответ не nil — метод Bot API прямо в теле ответа вебхуку (ответ на кнопку).
// Ошибка — база недоступна: Telegram пришлёт обновление ещё раз; повторы безопасны.
func (s *Service) Handle(u Update) (map[string]any, error) {
	defer s.Wake()
	out, err := s.handle(u)
	if errors.Is(err, errThreadGone) { // аккаунт удалили в эту секунду
		return nil, nil
	}
	return out, err
}

func (s *Service) handle(u Update) (map[string]any, error) {
	switch {
	case u.Callback != nil:
		if u.Callback.Message == nil || !s.group(u.Callback.Message.Chat.ID) {
			return nil, nil
		}
		text, err := s.onButton(u.Callback.From.ID, u.Callback.Data)
		if err != nil {
			return nil, err
		}
		return map[string]any{"method": "answerCallbackQuery", "callback_query_id": u.Callback.ID, "text": text}, nil
	case u.Reaction != nil:
		if !s.group(u.Reaction.Chat.ID) || u.Reaction.User == nil || len(u.Reaction.New) == 0 {
			return nil, nil
		}
		return nil, s.onReaction(u.Reaction.User.ID, u.Reaction.MessageID)
	case u.Edited != nil:
		if !s.group(u.Edited.Chat.ID) || u.Edited.From == nil {
			return nil, nil
		}
		return nil, s.onEdit(*u.Edited)
	case u.Message != nil:
		return nil, s.onMessage(*u.Message)
	}
	return nil, nil
}

func (s *Service) group(id int64) bool { return s.Cfg.ChatID != 0 && id == s.Cfg.ChatID }

// agent — включённый отвечающий с этим номером Telegram; nil — посторонний.
func (s *Service) agent(tg int64) (*models.SupportAgent, error) {
	var a models.SupportAgent
	err := s.DB.Where("telegram_id = ? AND active", tg).First(&a).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &a, err
}

func (s *Service) note(db *gorm.DB, chat, topic int64, threadID uint, text, key string) error {
	j := models.SupportJob{ThreadID: threadID, Kind: jobNote, ChatID: chat, TopicID: topic, Text: text}
	if key != "" {
		j.Key = &key
	}
	return enqueue(db, j)
}

func (s *Service) onMessage(m tgMessage) error {
	if m.From == nil || m.From.IsBot && m.SenderChat == nil {
		return nil
	}
	word, _, _ := strings.Cut(strings.TrimSpace(m.Text), " ")
	word, _, _ = strings.Cut(word, "@")
	// Номера группы и человека — для настройки: пока группа не задана — в любой группе, потом — только в своей.
	if word == "/id" && m.Chat.Type != "private" && (s.Cfg.ChatID == 0 || s.group(m.Chat.ID)) {
		return s.note(s.DB, m.Chat.ID, m.ThreadID, 0, fmt.Sprintf("Группа: %d\nВы: %d", m.Chat.ID, m.From.ID), fmt.Sprintf("id:%d:%d", m.Chat.ID, m.MessageID))
	}
	if m.Chat.Type == "private" {
		if word != "/start" {
			return nil
		}
		return s.note(s.DB, m.Chat.ID, 0, 0, strangerText, fmt.Sprintf("start:%d:%s", m.Chat.ID, time.Now().UTC().Format("20060102")))
	}
	if !s.group(m.Chat.ID) || m.ThreadID == 0 {
		return nil // чужая группа или общая тема
	}
	var t models.SupportThread
	err := s.DB.Where("topic_id = ? AND topic_chat = ?", m.ThreadID, s.Cfg.ChatID).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if m.SenderChat != nil { // анонимный администратор: кто это — не узнать
		if m.SenderChat.ID != s.Cfg.ChatID {
			return nil
		}
		return s.note(s.DB, s.Cfg.ChatID, t.TopicID, t.ID, "Не отправлено: вы пишете анонимно. Выключите «Анонимность» в правах администратора группы",
			fmt.Sprintf("anon:%d", m.MessageID))
	}
	a, err := s.agent(m.From.ID)
	if err != nil || a == nil {
		return err
	}
	switch {
	case len(m.TopicClosed) > 0:
		return s.DB.Model(&t).Updates(map[string]any{"status": models.SupportResolved, "topic_closed": true}).Error
	case len(m.TopicReopened) > 0:
		return s.DB.Model(&t).Updates(map[string]any{"status": models.SupportOpen, "topic_closed": false}).Error
	case m.media():
		key := fmt.Sprintf("media:%d", m.MessageID)
		if m.MediaGroupID != "" { // альбом приходит по одному фото: отвечаем один раз
			key = "album:" + oneLine(m.MediaGroupID, 60)
		}
		return s.note(s.DB, s.Cfg.ChatID, t.TopicID, t.ID, "Фото пока не отправляю, только текст", key)
	}
	text := PlainText(m.Text)
	if text == "" || strings.HasPrefix(text, "//") { // служебное сообщение Telegram или заметка для своих
		return nil
	}
	if utf8.RuneCountInString(text) > MaxText {
		return s.note(s.DB, s.Cfg.ChatID, t.TopicID, t.ID, "Не отправлено: длиннее 2000 знаков. Разделите на два сообщения", fmt.Sprintf("long:%d:%d", m.MessageID, m.EditDate))
	}
	known := false
	err = s.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockThread(tx, t.ID); err != nil {
			return err
		}
		msg := models.SupportMessage{ThreadID: t.ID, Author: models.SupportByAgent, AgentID: &a.ID, Text: text, Lang: "ru",
			State: models.SupportTranslating, TGMessageID: m.MessageID, TGEditDate: m.EditDate}
		if err := tx.Create(&msg).Error; err != nil {
			return err
		}
		fresh, err := addRef(tx, s.Cfg.ChatID, m.MessageID, t.ID, msg.ID)
		if err != nil {
			return err
		}
		if !fresh { // Telegram прислал то же сообщение ещё раз
			known = true
			return tx.Delete(&msg).Error
		}
		if err := tx.Model(&t).Update("answer_agent_id", a.ID).Error; err != nil {
			return err
		}
		// Прочитано всё, что уже пришло в тему.
		var last uint
		if err := tx.Model(&models.SupportMessage{}).Where("thread_id = ? AND author = ? AND tg_message_id <> 0", t.ID, models.SupportByUser).
			Select("COALESCE(max(id), 0)").Scan(&last).Error; err != nil {
			return err
		}
		if err := markRead(tx, t.ID, last, a.ID); err != nil {
			return err
		}
		if err := enqueue(tx, models.SupportJob{ThreadID: t.ID, Kind: jobAnswer, MessageID: msg.ID}); err != nil {
			return err
		}
		return enqueue(tx, models.SupportJob{ThreadID: t.ID, Kind: jobCard})
	})
	if err == nil && known && m.EditDate > 0 { // правка пришла одновременно с самим сообщением
		return s.onEdit(m)
	}
	return err
}

func lockThread(tx *gorm.DB, id uint) error {
	var got uint
	if err := tx.Raw("SELECT id FROM support_threads WHERE id = ? FOR UPDATE", id).Scan(&got).Error; err != nil {
		return err
	}
	if got == 0 {
		return errThreadGone
	}
	return nil
}

var errThreadGone = errors.New("переписку удалили")

func markRead(tx *gorm.DB, threadID, upTo, agentID uint) error {
	return tx.Model(&models.SupportThread{}).Where("id = ? AND seen_message_id < ?", threadID, upTo).
		Updates(map[string]any{"seen_message_id": upTo, "seen_agent_id": agentID}).Error
}

func (s *Service) byRef(tg int64) (*models.SupportMessage, error) {
	var m models.SupportMessage
	err := s.DB.Where("id = (?)", s.DB.Model(&models.SupportRef{}).Select("message_id").Where("chat_id = ? AND tg_message_id = ?", s.Cfg.ChatID, tg)).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &m, err
}

// onReaction — любая реакция отвечающего на сообщение человека: «Таня прочитала» всё до него.
func (s *Service) onReaction(from, tg int64) error {
	a, err := s.agent(from)
	if err != nil || a == nil {
		return err
	}
	m, err := s.byRef(tg)
	if err != nil || m == nil || m.Author != models.SupportByUser {
		return err
	}
	return markRead(s.DB, m.ThreadID, m.ID, a.ID)
}

// onEdit — правка ответа: до доставки меняет текст, после — подсказка.
func (s *Service) onEdit(e tgMessage) error {
	a, err := s.agent(e.From.ID)
	if err != nil || a == nil {
		return err
	}
	m, err := s.byRef(e.MessageID)
	if err != nil {
		return err
	}
	if m == nil { // раньше не приняли (длинное, заметка) или само сообщение ещё не пришло: это новый ответ
		return s.onMessage(e)
	}
	if m.Author != models.SupportByAgent || e.EditDate < m.TGEditDate {
		return nil
	}
	text := PlainText(e.Text)
	if text == "" || text == m.Text { // Telegram шлёт «правку» и без смены текста
		return nil
	}
	key := fmt.Sprintf("late:%d:%d", m.ID, e.EditDate)
	say := func(tx *gorm.DB, x string) error { return s.note(tx, s.Cfg.ChatID, e.ThreadID, m.ThreadID, x, key) }
	if m.State == models.SupportCanceled {
		return say(s.DB, "Не отправлено: это сообщение отменено. Напишите ответ новым сообщением")
	}
	up := map[string]any{"text": text, "translated": "", "lang": "ru", "state": models.SupportTranslating, "deliver_at": nil,
		"edited": true, "tg_edit_date": e.EditDate, "show_text": false, "rev": gorm.Expr("rev + 1")}
	kind := jobAnswer
	tooLong := utf8.RuneCountInString(text) > MaxText
	if strings.HasPrefix(text, "//") || tooLong { // стало заметкой или не влезает: прежний текст человеку не уйдёт
		up, kind = map[string]any{"state": models.SupportCanceled, "deliver_at": nil, "rev": gorm.Expr("rev + 1")}, jobConfirm
	}
	return s.DB.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&models.SupportMessage{}).Where("id = ? AND tg_edit_date <= ? AND state IN ?", m.ID, e.EditDate,
			[]string{models.SupportTranslating, models.SupportPending, models.SupportFailed}).Updates(up)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return say(tx, lateText)
		}
		if tooLong {
			if err := say(tx, "Не отправлено: длиннее 2000 знаков. Разделите на два сообщения"); err != nil {
				return err
			}
		}
		return enqueue(tx, models.SupportJob{ThreadID: m.ThreadID, Kind: kind, MessageID: m.ID})
	})
}

// onButton — кнопки под подтверждением: «действие:сообщение:rev». Возвращает подсказку для отвечающего.
func (s *Service) onButton(from int64, data string) (string, error) {
	a, err := s.agent(from)
	if err != nil {
		return "", err
	}
	if a == nil {
		return "Отвечать могут только люди из списка", nil
	}
	p := strings.Split(data, ":")
	if len(p) != 3 {
		return "", nil
	}
	id, e1 := strconv.ParseUint(p[1], 10, 32)
	rev, e2 := strconv.Atoi(p[2])
	if e1 != nil || e2 != nil {
		return "", nil
	}
	var m models.SupportMessage
	err = s.DB.Where("author = ?", models.SupportByAgent).First(&m, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "Этой переписки уже нет", nil
	}
	if err != nil {
		return "", err
	}
	change := func(where string, args []any, up map[string]any, ok, late string) (string, error) {
		said := late
		err := s.DB.Transaction(func(tx *gorm.DB) error {
			res := tx.Model(&models.SupportMessage{}).Where("id = ? AND rev = ?", m.ID, rev).Where(where, args...).Updates(up)
			if res.Error != nil || res.RowsAffected == 0 {
				return res.Error
			}
			said = ok
			return enqueue(tx, models.SupportJob{ThreadID: m.ThreadID, Kind: jobConfirm, MessageID: m.ID})
		})
		return said, err
	}
	switch p[0] {
	case "cancel":
		late := "Уже доставлено"
		if m.State == models.SupportCanceled {
			late = "Уже отменено"
		} else if m.Rev != rev {
			late = "Текст уже исправлен: нажмите ещё раз"
		}
		return change("state IN ?", []any{[]string{models.SupportPending, models.SupportFailed}},
			map[string]any{"state": models.SupportCanceled, "deliver_at": nil}, "Отменено", late)
	case "asis":
		return change("state = ?", []any{models.SupportFailed}, map[string]any{"state": models.SupportPending, "translated": "", "lang": "ru",
			"deliver_at": time.Now().Add(undoFor)}, "Отправлю как есть через минуту", "Уже решено")
	case "show":
		return change("translated <> ''", nil, map[string]any{"show_text": true}, "", "")
	case "done":
		err := s.DB.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&models.SupportThread{}).Where("id = ?", m.ThreadID).Update("status", models.SupportResolved).Error; err != nil {
				return err
			}
			return enqueue(tx, models.SupportJob{ThreadID: m.ThreadID, Kind: jobClose})
		})
		return "Тема закрыта. Новое сообщение откроет её снова", err
	}
	return "", nil
}
