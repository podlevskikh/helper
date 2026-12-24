package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipelog"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Изменения идут через обработчики приложения: тот же маршрут, та же проверка роли, те же пуши, покупки и сверки.
// Своих копий правил здесь нет — только проверки строже экранных (прошедший день, выходной, версия).

// reply — буфер ответа внутреннего запроса.
type reply struct {
	h    http.Header
	code int
	body bytes.Buffer
}

func (r *reply) Header() http.Header { return r.h }
func (r *reply) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
}
func (r *reply) Write(b []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	return r.body.Write(b)
}

// call — запрос к приложению от имени человека w в его доме. out — куда разобрать успешный ответ (nil — не нужен).
// Адрес собирают только из номеров и проверенных дат.
func (s *srv) call(w *who, method, path string, body, out any) *toolError {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	req, err := http.NewRequestWithContext(middleware.WithInternalActor(context.Background(), w.userID), method, path, bytes.NewReader(raw))
	if err != nil {
		return &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Org-Id", strconv.FormatUint(uint64(w.orgID), 10))
	res := &reply{h: http.Header{}}
	s.api.ServeHTTP(res, req)
	if res.code >= 200 && res.code < 300 {
		if out == nil {
			return nil
		}
		if json.Unmarshal(res.body.Bytes(), out) == nil {
			return nil
		}
		return &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
	}
	var e struct {
		Error string `json:"error"`
		Code  string `json:"code"`
		// Что подсказывает следующий шаг: где править (409 in_day у плана) и какая версия сейчас (409 version_conflict).
		TaskID  uint `json:"task_id"`
		Version int  `json:"version"`
		// Что не так с вводом (field) и почему день закрыт для готовки впрок (409 day_closed).
		Field  string `json:"field"`
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(res.body.Bytes(), &e)
	var details map[string]any
	add := func(set bool, key string, v any) {
		if !set {
			return
		}
		if details == nil {
			details = map[string]any{}
		}
		details[key] = v
	}
	add(e.TaskID != 0, "task_id", e.TaskID)
	add(e.Version != 0, "version", e.Version)
	add(e.Field != "", "field", e.Field)
	add(e.Reason != "", "reason", e.Reason)
	switch {
	case res.code == http.StatusForbidden:
		return &toolError{Code: "no_permission", Message: "The user's role in this home doesn't allow this."}
	case res.code == http.StatusNotFound:
		code := e.Code
		if code == "" {
			code = "not_found"
		}
		return &toolError{Code: code, Message: "Not found in this home."}
	case res.code >= 400 && res.code < 500 && res.code != http.StatusTooManyRequests:
		code := e.Code
		if code == "" || code == "bad_json" || code == "bad_reference" {
			code = "bad_input"
		}
		return &toolError{Code: code, Message: e.Error, Details: details}
	}
	// Текст сбоя (в нём бывает база) наружу не отдаём.
	return &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
}

// ── Повтор запроса ──────────────────────────────────────────────────────────

// once делает fn один раз на request_id: повтор возвращает прежний ответ с пометкой repeated.
// Отказ (IsError) и «нужно подтверждение» не запоминаем: их можно повторить.
func (s *srv) once(w *who, requestID, tool string, args any, fn func() *mcp.CallToolResult) *mcp.CallToolResult {
	id := opID(w, requestID, tool, args)
	now := clock.Now()
	s.db.Where("created_at < ?", now.Add(-48*time.Hour)).Delete(&models.MCPOp{})
	op := models.MCPOp{OrganizationID: w.orgID, UserID: w.userID, OpID: id, CreatedAt: now}
	res := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&op)
	if res.Error != nil {
		return dbError()
	}
	if res.RowsAffected == 0 {
		var old models.MCPOp
		if s.db.Where("op_id = ?", id).First(&old).Error != nil {
			return dbError()
		}
		if old.Result == "" {
			return errResult(toolError{Code: "in_progress", Message: "This request is being done or was interrupted. Check what is in the home before repeating it with a new request_id."})
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(old.Result), &m)
		m["repeated"] = true
		return jsonResult(m)
	}
	out := fn()
	if out.IsError {
		s.db.Delete(&models.MCPOp{}, op.ID)
		return out
	}
	s.db.Model(&op).Update("result", out.Content[0].(*mcp.TextContent).Text)
	return out
}

// done — этот запрос уже сделан: вернуть прежний ответ до проверок (второй раз код подтверждения не подойдёт).
func (s *srv) done(w *who, requestID, tool string, args any) (*mcp.CallToolResult, bool) {
	var old models.MCPOp
	if s.db.Where("op_id = ? AND result <> ''", opID(w, requestID, tool, args)).First(&old).Error != nil {
		return nil, false
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(old.Result), &m)
	m["repeated"] = true
	return jsonResult(m), true
}

// ── Дни и люди ──────────────────────────────────────────────────────────────

const (
	dateFmt  = "2006-01-02"
	maxAhead = 60 // дней вперёд
	maxBack  = 92 // дней назад, только смотреть
)

func (s *srv) today(w *who) time.Time { return clock.OrgToday(s.db, w.orgID) }

// day — день из параметра; past — можно ли прошедший.
func (s *srv) day(w *who, raw string, past bool) (time.Time, *toolError) {
	d, err := time.Parse(dateFmt, strings.TrimSpace(raw))
	if err != nil {
		return d, &toolError{Code: "bad_input", Message: "date: YYYY-MM-DD"}
	}
	d = clock.Day(d)
	today := s.today(w)
	if d.Before(today) && !past {
		return d, &toolError{Code: "past_date", Message: "This day has passed, it can't be changed. Today in the home is " + today.Format(dateFmt) + "."}
	}
	if d.After(today.AddDate(0, 0, maxAhead)) || d.Before(today.AddDate(0, 0, -maxBack)) {
		return d, &toolError{Code: "too_far", Message: "The date is too far: up to 60 days ahead, up to 92 days back."}
	}
	return d, nil
}

type person struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

// member — активный человек этого дома.
func (s *srv) member(w *who, id uint) (*models.Membership, *toolError) {
	var m models.Membership
	res := s.db.Where("organization_id = ? AND user_id = ? AND status = ?", w.orgID, id, models.MembershipActive).Limit(1).Find(&m)
	if res.Error != nil {
		return nil, &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
	}
	if res.RowsAffected == 0 {
		return nil, &toolError{Code: "not_in_home", Message: "There is no such person in the home. See list_people."}
	}
	return &m, nil
}

func (s *srv) members(w *who) []models.Membership {
	var ms []models.Membership
	s.db.Where("organization_id = ? AND status = ?", w.orgID, models.MembershipActive).Order("id").Find(&ms)
	return ms
}

// person — имя в команде, иначе из аккаунта. Имени нет — номер: начало почты, как делает приложение, сюда не отдаём.
func (s *srv) person(w *who, id uint) person {
	var m models.Membership
	if s.db.Select("display_name").Where("user_id = ? AND organization_id = ?", id, w.orgID).Limit(1).Find(&m); strings.TrimSpace(m.DisplayName) != "" {
		return person{ID: id, Name: strings.TrimSpace(m.DisplayName)}
	}
	var u models.User
	s.db.Select("name").Where("id = ?", id).Limit(1).Find(&u)
	if n := strings.TrimSpace(u.Name); n != "" {
		return person{ID: id, Name: n}
	}
	return person{ID: id, Name: fmt.Sprintf("#%d", id)}
}

// renamePeople — в готовом ответе приложения имена заменить на те, что отдаёт person.
func (s *srv) renamePeople(w *who, v any) {
	switch x := v.(type) {
	case []any:
		for _, y := range x {
			s.renamePeople(w, y)
		}
	case map[string]any:
		for _, y := range x {
			s.renamePeople(w, y)
		}
		for idKey, nameKey := range map[string]string{"assignee_id": "assignee", "owner_id": "owner", "from_user_id": "from_name"} {
			id, ok := x[idKey].(float64)
			if _, has := x[nameKey].(string); ok && has {
				x[nameKey] = s.person(w, uint(id)).Name
			}
		}
		if id, ok := x["id"].(float64); ok && len(x) == 2 {
			if _, has := x["name"].(string); has {
				x["name"] = s.person(w, uint(id)).Name
			}
		}
	}
}

func ref(e *toolError) *mcp.CallToolResult { return errResult(*e) }

func bad(format string) *mcp.CallToolResult {
	return errResult(toolError{Code: "bad_input", Message: format})
}

// rdb — база от имени человека w через ИИ-приложение: журнал рецептов подпишет изменения «mcp».
func (s *srv) rdb(w *who, cause string) *gorm.DB {
	return recipelog.DB(s.db, recipelog.Actor{Kind: recipelog.ActorMCP, UserID: w.userID, Cause: cause})
}
