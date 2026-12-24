package support

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/photostore"
)

const (
	MaxPhotoBytes = 5 * 1024 * 1024
	maxPhotoSide  = 1700 // приложение уменьшает до 1600
	maxPending    = 12   // начатых загрузок у человека за час
	maxPhotosDay  = 60   // фото от человека за сутки
	putTTL        = 5 * time.Minute
	getTTL        = time.Hour
	headBytes     = 256 * 1024
	pageSize      = 50
)

// Отказы, которые маршрут превращает в ответ 4xx.
var (
	ErrText     = errors.New("invalid_text")
	ErrPhoto    = errors.New("photo_missing") // загрузки нет, она истекла или уже использована
	ErrBadPhoto = errors.New("photo_bad")     // не JPEG или слишком большое
	ErrPending  = errors.New("too_many_pending")
	ErrNoPhotos = errors.New("photos_off")
	ErrGone     = errors.New("account_gone")
)

// Incoming — сообщение человека; контекст уже проверен маршрутом.
type Incoming struct {
	ClientID, Text, Kind, Role        string
	Photos                            []string // токены загрузок
	Screens, Platform, OS, AppVersion string
}

// ensureThread — переписка человека под замком аккаунта: удаление аккаунта и первое сообщение не разминутся.
func ensureThread(tx *gorm.DB, userID uint) (models.SupportThread, error) {
	var t models.SupportThread
	var uid uint
	if err := tx.Raw("SELECT id FROM users WHERE id = ? FOR NO KEY UPDATE", userID).Scan(&uid).Error; err != nil {
		return t, err
	}
	if uid == 0 {
		return t, ErrGone
	}
	err := tx.Where("user_id = ?", userID).Clauses(clause.Locking{Strength: "UPDATE"}).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		t = models.SupportThread{UserID: userID, Folder: photostore.NewToken(), Status: models.SupportOpen, LastMessageAt: time.Now()}
		err = tx.Create(&t).Error
	}
	return t, err
}

// Send — сообщение человека. Повтор с тем же ClientID возвращает уже сохранённое (created=false).
func (s *Service) Send(ctx context.Context, userID uint, in Incoming) (m models.SupportMessage, created bool, err error) {
	in.Text = PlainText(in.Text)
	if utf8.RuneCountInString(in.Text) > MaxText || in.Text == "" && len(in.Photos) == 0 {
		return m, false, ErrText
	}
	if len(in.Photos) > MaxPhotos {
		return m, false, ErrPhoto
	}
	if m, ok, err := s.byClientID(userID, in.ClientID); err != nil || ok {
		return m, false, err
	}
	photos, err := s.takePhotos(ctx, userID, in.Photos)
	if errors.Is(err, ErrPhoto) { // загрузку мог забрать первый такой же запрос
		if m, ok, e := s.byClientID(userID, in.ClientID); e == nil && ok {
			return m, false, nil
		}
	}
	if err != nil {
		return m, false, err
	}
	err = s.DB.Transaction(func(tx *gorm.DB) error {
		t, err := ensureThread(tx, userID)
		if err != nil {
			return err
		}
		now := time.Now()
		m = models.SupportMessage{ThreadID: t.ID, ClientID: in.ClientID, Author: models.SupportByUser, Kind: in.Kind, Text: in.Text,
			Role: in.Role, Screens: in.Screens, Platform: in.Platform, OS: in.OS, AppVersion: in.AppVersion,
			State: models.SupportSent, VisibleAt: &now, CreatedAt: now}
		if in.ClientID != "" {
			var n int64
			if err := tx.Model(&models.SupportMessage{}).Where("thread_id = ? AND client_id = ?", t.ID, in.ClientID).Count(&n).Error; err != nil {
				return err
			}
			if n > 0 { // тот же запрос пришёл дважды сразу
				return errTwin
			}
		}
		if err := tx.Create(&m).Error; err != nil {
			return err
		}
		for i, p := range photos {
			res := tx.Model(&models.SupportPhoto{}).Where("id = ? AND thread_id = ? AND message_id IS NULL", p.ID, t.ID).
				Updates(map[string]any{"message_id": m.ID, "key": p.Key, "bytes": p.Bytes, "width": p.Width, "height": p.Height, "position": i})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return ErrPhoto
			}
		}
		if err := tx.Model(&t).Updates(map[string]any{"status": models.SupportOpen, "last_message_at": now}).Error; err != nil {
			return err
		}
		return enqueue(tx, models.SupportJob{ThreadID: t.ID, Kind: jobPost, MessageID: m.ID})
	})
	if err != nil {
		s.dropCopies(photos)
		if errors.Is(err, errTwin) || errors.Is(err, ErrPhoto) {
			if twin, ok, e := s.byClientID(userID, in.ClientID); e == nil && ok {
				return twin, false, nil
			}
		}
		return m, false, err
	}
	s.dropOriginals(photos)
	s.Wake()
	return m, true, nil
}

var errTwin = errors.New("twin request")

func (s *Service) byClientID(userID uint, id string) (m models.SupportMessage, ok bool, err error) {
	if id == "" {
		return m, false, nil
	}
	err = s.DB.Where("client_id = ? AND thread_id IN (?)", id, s.DB.Model(&models.SupportThread{}).Select("id").Where("user_id = ?", userID)).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return m, false, nil
	}
	return m, err == nil, err
}

// takenPhoto — проверенная копия загруженного фото под ключом, на который нет ссылки на запись.
type takenPhoto struct {
	models.SupportPhoto
	old string
}

func (s *Service) takePhotos(ctx context.Context, userID uint, tokens []string) (out []takenPhoto, err error) {
	if len(tokens) == 0 {
		return nil, nil
	}
	if s.Photos == nil {
		return nil, ErrNoPhotos
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	defer func() {
		if err != nil {
			s.dropCopies(out)
			out = nil
		}
	}()
	seen := map[string]bool{}
	for _, tok := range tokens {
		var p models.SupportPhoto
		var folder string
		if seen[tok] || tok == "" {
			return out, ErrPhoto
		}
		seen[tok] = true
		e := s.DB.Where("token = ? AND message_id IS NULL AND created_at > ? AND thread_id IN (?)", tok, time.Now().Add(-UploadTTL),
			s.DB.Model(&models.SupportThread{}).Select("id").Where("user_id = ?", userID)).First(&p).Error
		if errors.Is(e, gorm.ErrRecordNotFound) {
			return out, ErrPhoto
		}
		if e != nil {
			return out, e
		}
		if e := s.DB.Model(&models.SupportThread{}).Select("folder").Where("id = ?", p.ThreadID).Scan(&folder).Error; e != nil {
			return out, e
		}
		if _, ok, e := s.Photos.Head(ctx, p.Key); e != nil {
			return out, e
		} else if !ok {
			return out, ErrPhoto
		}
		tp := takenPhoto{SupportPhoto: p, old: p.Key}
		tp.Key = photoKey(folder)
		if e := s.Photos.Copy(ctx, tp.old, tp.Key); e != nil {
			return out, e
		}
		out = append(out, tp)
		o, ok, e := s.Photos.Head(ctx, tp.Key)
		if e != nil {
			return out, e
		}
		if !ok || o.Size < 1 || o.Size > MaxPhotoBytes || photostore.BaseType(o.ContentType) != photostore.JPEG {
			return out, ErrBadPhoto
		}
		head, e := s.Photos.ReadPrefix(ctx, tp.Key, headBytes)
		if e != nil {
			return out, e
		}
		w, h, ok := photostore.JPEGSize(head)
		if !ok || w > maxPhotoSide || h > maxPhotoSide {
			return out, ErrBadPhoto
		}
		l := &out[len(out)-1]
		l.Bytes, l.Width, l.Height = o.Size, w, h
	}
	return out, nil
}

func (s *Service) dropCopies(ps []takenPhoto) {
	for _, p := range ps {
		s.dropFile(p.Key)
	}
}

func (s *Service) dropOriginals(ps []takenPhoto) {
	for _, p := range ps {
		s.dropFile(p.old)
	}
}

func (s *Service) dropFile(key string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.Photos.Delete(ctx, key); err != nil {
		log.Printf("support: удаление файла: %v", err)
	}
}

func photoKey(folder string) string {
	return "support/" + folder + "/" + photostore.NewToken() + ".jpg"
}

// StartUpload — ссылка на запись одного фото (5 минут): подписаны тип и точный размер.
func (s *Service) StartUpload(ctx context.Context, userID uint, bytes int64) (token, url string, err error) {
	if s.Photos == nil {
		return "", "", ErrNoPhotos
	}
	if bytes < 1 || bytes > MaxPhotoBytes {
		return "", "", ErrBadPhoto
	}
	err = s.DB.Transaction(func(tx *gorm.DB) error {
		t, err := ensureThread(tx, userID)
		if err != nil {
			return err
		}
		var n int64
		if err := tx.Model(&models.SupportPhoto{}).Where("thread_id = ? AND message_id IS NULL AND created_at > ?", t.ID, time.Now().Add(-UploadTTL)).Count(&n).Error; err != nil {
			return err
		}
		if n >= maxPending {
			return ErrPending
		}
		if err := tx.Model(&models.SupportPhoto{}).Where("thread_id = ? AND created_at > ?", t.ID, time.Now().Add(-24*time.Hour)).Count(&n).Error; err != nil {
			return err
		}
		if n >= maxPhotosDay {
			return ErrPending
		}
		p := models.SupportPhoto{ThreadID: t.ID, Token: photostore.NewToken(), Key: photoKey(t.Folder), Bytes: bytes}
		if url, err = s.Photos.PresignPut(ctx, p.Key, photostore.JPEG, bytes, putTTL); err != nil {
			return err
		}
		token = p.Token
		return tx.Create(&p).Error
	})
	return token, url, err
}

// ── Что видит приложение ────────────────────────────────────────────────────

type PhotoView struct {
	ID     uint   `json:"id"`
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type AgentView struct {
	Name     string `json:"name"`
	PhotoURL string `json:"photo_url,omitempty"`
}

type MessageView struct {
	ID       uint   `json:"id"`
	ClientID string `json:"client_id,omitempty"`
	Author   string `json:"author"`
	Text     string `json:"text"`
	// Original — ответ до перевода; OriginalLang — его язык. Только у переведённых ответов.
	Original     string      `json:"original,omitempty"`
	OriginalLang string      `json:"original_lang,omitempty"`
	Photos       []PhotoView `json:"photos"`
	At           time.Time   `json:"at"`
	Read         bool        `json:"read"` // сообщение человека прочитал отвечающий
	Agent        *AgentView  `json:"agent,omitempty"`
}

type ThreadView struct {
	Messages []MessageView `json:"messages"` // старые первыми
	More     bool          `json:"more"`     // есть ещё старше: before = id первого
	Unread   int64         `json:"unread"`
	ReadBy   string        `json:"read_by,omitempty"` // кто прочитал
}

func unreadQuery(db *gorm.DB, userID uint) *gorm.DB {
	return db.Model(&models.SupportMessage{}).Where("author = ? AND state = ? AND seen_at IS NULL AND thread_id IN (?)", models.SupportByAgent,
		models.SupportDelivered, db.Model(&models.SupportThread{}).Select("id").Where("user_id = ?", userID))
}

// Unread — сколько ответов человек ещё не видел.
func (s *Service) Unread(userID uint) (n int64, err error) {
	err = unreadQuery(s.DB, userID).Count(&n).Error
	return n, err
}

// Thread — страница переписки человека: before = 0 — последняя. Черновиков ответов и отменённых тут нет.
func (s *Service) Thread(ctx context.Context, userID, before uint) (ThreadView, error) {
	out := ThreadView{Messages: []MessageView{}}
	var t models.SupportThread
	err := s.DB.Where("user_id = ?", userID).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	q := s.DB.Where("thread_id = ? AND visible_at IS NOT NULL", t.ID)
	if before != 0 {
		q = q.Where("(visible_at, id) < (SELECT visible_at, id FROM support_messages WHERE id = ? AND thread_id = ?)", before, t.ID)
	}
	var ms []models.SupportMessage
	if err := q.Order("visible_at DESC, id DESC").Limit(pageSize + 1).Find(&ms).Error; err != nil {
		return out, err
	}
	if len(ms) > pageSize {
		out.More, ms = true, ms[:pageSize]
	}
	photos := map[uint][]PhotoView{}
	ids := make([]uint, 0, len(ms))
	for _, m := range ms {
		ids = append(ids, m.ID)
	}
	if s.Photos != nil && len(ids) > 0 {
		var ps []models.SupportPhoto
		if err := s.DB.Where("thread_id = ? AND message_id IN ?", t.ID, ids).Order("message_id, position").Find(&ps).Error; err != nil {
			return out, err
		}
		for _, p := range ps {
			u, err := s.Photos.PresignGet(ctx, p.Key, getTTL)
			if err != nil {
				return out, fmt.Errorf("ссылка на фото: %w", err)
			}
			photos[*p.MessageID] = append(photos[*p.MessageID], PhotoView{ID: p.ID, URL: u, Width: p.Width, Height: p.Height})
		}
	}
	var as []models.SupportAgent
	if err := s.DB.Find(&as).Error; err != nil {
		return out, err
	}
	agents := map[uint]AgentView{}
	for _, a := range as {
		agents[a.ID] = AgentView{Name: a.DisplayName, PhotoURL: a.PhotoURL}
	}
	if t.SeenAgentID != nil {
		out.ReadBy = agents[*t.SeenAgentID].Name
	}
	for i := len(ms) - 1; i >= 0; i-- {
		out.Messages = append(out.Messages, view(ms[i], t, photos[ms[i].ID], agents))
	}
	out.Unread, err = s.Unread(userID)
	return out, err
}

func view(m models.SupportMessage, t models.SupportThread, ps []PhotoView, agents map[uint]AgentView) MessageView {
	v := MessageView{ID: m.ID, ClientID: m.ClientID, Author: m.Author, Text: shown(m), Photos: ps, At: *m.VisibleAt}
	if v.Photos == nil {
		v.Photos = []PhotoView{}
	}
	if m.Author == models.SupportByUser {
		v.Read = m.ID <= t.SeenMessageID
		return v
	}
	if m.Translated != "" {
		v.Original, v.OriginalLang = m.Text, "ru"
	}
	if m.AgentID != nil {
		if a, ok := agents[*m.AgentID]; ok {
			v.Agent = &a
		}
	}
	return v
}

// OneView — только что отправленное сообщение для ответа приложению.
func (s *Service) OneView(ctx context.Context, userID uint, m models.SupportMessage) (MessageView, error) {
	var t models.SupportThread
	if err := s.DB.Where("id = ? AND user_id = ?", m.ThreadID, userID).First(&t).Error; err != nil {
		return MessageView{}, err
	}
	var ps []models.SupportPhoto
	if err := s.DB.Where("message_id = ?", m.ID).Order("position").Find(&ps).Error; err != nil {
		return MessageView{}, err
	}
	var pv []PhotoView
	for _, p := range ps {
		if s.Photos == nil {
			break
		}
		u, err := s.Photos.PresignGet(ctx, p.Key, getTTL)
		if err != nil {
			return MessageView{}, err
		}
		pv = append(pv, PhotoView{ID: p.ID, URL: u, Width: p.Width, Height: p.Height})
	}
	return view(m, t, pv, nil), nil
}

// Seen — человек видит ответы до lastID включительно. Возвращает, сколько стало прочитанными.
func (s *Service) Seen(userID, lastID uint) (int64, error) {
	res := unreadQuery(s.DB, userID).
		Where("(visible_at, id) <= (SELECT x.visible_at, x.id FROM support_messages x JOIN support_threads t ON t.id = x.thread_id WHERE x.id = ? AND t.user_id = ?)", lastID, userID).
		Update("seen_at", time.Now())
	return res.RowsAffected, res.Error
}

func addRef(tx *gorm.DB, chat, tg int64, threadID, messageID uint) (fresh bool, err error) {
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&models.SupportRef{ChatID: chat, TGMessageID: tg, ThreadID: threadID, MessageID: messageID})
	return res.RowsAffected > 0, res.Error
}
