package mcpserver

import (
	"encoding/json"
	"regexp"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"
)

// Аналитика MCP (решение владелицы 12.12.2026, ANL-34): сколько вызовов инструментов делают ИИ-приложения
// и сколько из них не получается. Вызовы частые — копим счётчики в памяти и раз в час пишем по событию
// mcp_summary на человека и дом (при выкатке теряется не больше часа). Неудача — отдельным mcp_tool_failed
// (инструмент и код отказа, без текста и аргументов), не больше usageMaxFails одинаковых в день.

// TrackEvent — событие аналитики от имени человека в доме (ставит internal/handlers); nil — не пишем.
var TrackEvent func(db *gorm.DB, user, org uint, name string, props map[string]any)

const (
	usageFlushEvery = time.Hour
	usageMaxFails   = 10
)

var codeRe = regexp.MustCompile(`^[a-z0-9_]{1,24}$`)

// toolUsage — счётчики процесса (один на сервер, сколько бы раз ни собирали Handler).
var toolUsage usage

type usageKey struct{ user, org uint }

type usageCount struct{ calls, writes, failed int }

type usage struct {
	mu      sync.Mutex
	n       map[usageKey]*usageCount
	failDay string
	fails   map[string]int
	start   sync.Once
}

// failCode — код отказа из ответа инструмента (errResult); не разобрали — unknown.
func failCode(res *mcp.CallToolResult) string {
	if res == nil || len(res.Content) == 0 {
		return "unknown"
	}
	t, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		return "unknown"
	}
	var e struct {
		Code string `json:"code"`
	}
	if json.Unmarshal([]byte(t.Text), &e) != nil || !codeRe.MatchString(e.Code) {
		return "unknown"
	}
	return e.Code
}

// record — вызов инструмента tool человеком w; res — ответ (IsError — не получилось).
func (u *usage) record(db *gorm.DB, w *who, tool string, write bool, res *mcp.CallToolResult, now time.Time) {
	if w == nil || TrackEvent == nil {
		return
	}
	failed := res == nil || res.IsError
	u.mu.Lock()
	if u.n == nil {
		u.n = map[usageKey]*usageCount{}
	}
	k := usageKey{w.userID, w.orgID}
	cnt := u.n[k]
	if cnt == nil {
		cnt = &usageCount{}
		u.n[k] = cnt
	}
	cnt.calls++
	if write {
		cnt.writes++
	}
	report, code := false, ""
	if failed {
		cnt.failed++
		code = failCode(res)
		if d := now.UTC().Format("2006-01-02"); d != u.failDay || u.fails == nil {
			u.failDay, u.fails = d, map[string]int{}
		}
		fk := keyOf(w.userID, w.orgID, tool, code)
		if u.fails[fk] < usageMaxFails {
			u.fails[fk]++
			report = true
		}
	}
	u.mu.Unlock()
	if report {
		TrackEvent(db, w.userID, w.orgID, "mcp_tool_failed", map[string]any{"tool": shortKey(tool), "code": code})
	}
}

// flush — записать накопленное и начать заново.
func (u *usage) flush(db *gorm.DB) {
	u.mu.Lock()
	n := u.n
	u.n = nil
	u.mu.Unlock()
	if TrackEvent == nil {
		return
	}
	for k, c := range n {
		TrackEvent(db, k.user, k.org, "mcp_summary", map[string]any{"calls": c.calls, "writes": c.writes, "failed": c.failed})
	}
}

// FlushUsage — записать накопленные счётчики сейчас (остановка сервера).
func FlushUsage(db *gorm.DB) { toolUsage.flush(db) }

// loop — раз в час flush; запускается один раз на процесс.
func (u *usage) loop(db *gorm.DB) {
	u.start.Do(func() {
		go func() {
			t := time.NewTicker(usageFlushEvery)
			defer t.Stop()
			for range t.C {
				u.flush(db)
			}
		}()
	})
}

func keyOf(user, org uint, tool, code string) string {
	b, _ := json.Marshal([]any{user, org, tool, code})
	return string(b)
}

// shortKey — имя инструмента как ключ события: до 24 символов.
func shortKey(s string) string {
	if len(s) > 24 {
		return s[:24]
	}
	return s
}
