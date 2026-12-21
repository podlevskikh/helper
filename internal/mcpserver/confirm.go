package mcpserver

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"
)

// Два шага: опасное сначала только описывается словами, а делается вторым вызовом с кодом. Код годится 10 минут, один раз,
// тому же подключению и ровно тем же параметрам (вместе с версиями записей). Он не доказывает, что «да» сказал человек, —
// он не даёт сделать не то и не столько.
// Коды в памяти (один экземпляр сервера): перезапуск их гасит, приложение посмотрит ещё раз.
const (
	confirmTTL  = 10 * time.Minute
	confirmsMax = 20 // открытых на подключение
)

type confirmation struct {
	grant uint
	what  string
	scope string // hashOf(tool, Scope) для scoped: что можно проверить, не тратя код
	at    time.Time
}

// scoped — параметры, где Scope — то, что прислал ИИ (дни), а Seen — отпечаток показанного человеку.
// Код с другим Scope — истёк (не те параметры); с тем же Scope, но другим Seen — показанное устарело.
type scoped struct {
	Scope any
	Seen  string
}

type confirms struct {
	mu sync.Mutex
	m  map[string]confirmation
}

func newConfirms() *confirms { return &confirms{m: map[string]confirmation{}} }

func hashOf(parts ...any) string {
	b, _ := json.Marshal(parts)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// issue — новый код на действие tool с параметрами args (без самого кода).
func (c *confirms) issue(grant uint, tool string, args any, now time.Time) string {
	raw := make([]byte, 18)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	code := base64.RawURLEncoding.EncodeToString(raw)
	c.mu.Lock()
	defer c.mu.Unlock()
	mine, oldest := 0, ""
	for k, x := range c.m {
		if now.Sub(x.at) > confirmTTL {
			delete(c.m, k)
			continue
		}
		if x.grant == grant {
			mine++
			if oldest == "" || x.at.Before(c.m[oldest].at) {
				oldest = k
			}
		}
	}
	if mine >= confirmsMax {
		delete(c.m, oldest)
	}
	x := confirmation{grant: grant, what: hashOf(tool, args), at: now}
	if a, ok := args.(scoped); ok {
		x.scope = hashOf(tool, a.Scope)
	}
	c.m[code] = x
	return code
}

// valid — код живой, этого подключения и выдан на tool с тем же scope (см. scoped); код не тратится.
func (c *confirms) valid(code string, grant uint, tool string, scope any, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	x, ok := c.m[code]
	return ok && x.grant == grant && now.Sub(x.at) <= confirmTTL && x.scope != "" && x.scope == hashOf(tool, scope)
}

// take — код подошёл; второй раз он уже не подойдёт.
func (c *confirms) take(code string, grant uint, tool string, args any, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	x, ok := c.m[code]
	if !ok || x.grant != grant || now.Sub(x.at) > confirmTTL {
		return false
	}
	delete(c.m, code)
	return x.what == hashOf(tool, args)
}
