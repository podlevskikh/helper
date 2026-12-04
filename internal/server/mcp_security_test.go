package server

import (
	"net/url"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/auth"
	"podlevskikh/awesomeProject/internal/models"
)

// Подключения ИИ-приложений: всё, что должно закрыть доступ, закрывает его (проверка безопасности 04.12.2026).
func TestMCPAccessEnds(t *testing.T) {
	e := newEnv(t, 1400)
	works := func(access string) bool {
		code, _, _ := e.mcpCall(access, "tools/list", map[string]any{})
		return code == 200
	}
	refreshes := func(refresh string) bool {
		code, _ := e.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "resource": {mcpURL}})
		return code == 200
	}
	connections := func(a acct) int {
		return len(e.jsonList(e.do(req{method: "GET", path: "/me/connections", token: a.Token})))
	}

	// MCP-57: то же приложение подключили заново (новая регистрация, новый client_id) — прежнее подключение закрыто.
	o := e.owner("mcpsec")
	oldAccess, oldRefresh := e.connect(o, o.Org)
	newAccess, _ := e.connect(o, o.Org)
	if works(oldAccess) || refreshes(oldRefresh) {
		t.Fatalf("MCP-57: прежнее подключение Claude работает после нового")
	}
	if !works(newAccess) || connections(o) != 1 {
		t.Fatalf("MCP-57: новое подключение не работает или их %d", connections(o))
	}

	// MCP-59: повтор токена обновления в пределах 30 секунд — цепочка одна: первая пара закрыта.
	_, r0 := e.connect(o, o.Org)
	code, m1 := e.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {r0}, "resource": {mcpURL}})
	if code != 200 {
		t.Fatalf("MCP-59: обмен: %d %v", code, m1)
	}
	code, m2 := e.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {r0}, "resource": {mcpURL}})
	if code != 200 {
		t.Fatalf("MCP-59: повтор в пределах 30 с: %d %v", code, m2)
	}
	if works(m1["access_token"].(string)) || !works(m2["access_token"].(string)) {
		t.Fatalf("MCP-59: после повтора живы две цепочки или нет ни одной")
	}
	// Пару первого обмена всё же предъявили — значит, повторял не тот: подключение закрыто, укравший не остаётся один.
	if refreshes(m1["refresh_token"].(string)) || works(m2["access_token"].(string)) {
		t.Fatalf("MCP-59: закрытая пара первого обмена не закрыла подключение")
	}
	// Одновременные обмены одного токена: после них живёт не больше одной цепочки.
	for round := 0; round < 10; round++ {
		_, r := e.connect(o, o.Org)
		var wg sync.WaitGroup
		got := make([]map[string]any, 2)
		for i := range got {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				if code, m := e.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {r}, "resource": {mcpURL}}); code == 200 {
					got[i] = m
				}
			}(i)
		}
		wg.Wait()
		live := 0
		for _, m := range got {
			if m != nil && works(m["access_token"].(string)) {
				live++
			}
		}
		if live > 1 {
			t.Fatalf("MCP-59: одновременные обмены оставили %d цепочки", live)
		}
	}
	// Повтор с чужим client_id — отказ и подключение закрыто.
	_, r1 := e.connect(o, o.Org)
	e.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {r1}, "resource": {mcpURL}})
	if code, _ := e.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {r1}, "resource": {mcpURL},
		"client_id": {"someone-else"}}); code == 200 {
		t.Fatalf("MCP-59: повтор с чужим client_id выдал токены")
	}

	// MCP-56: отзыв — только живым токеном; чужой client_id — отказ.
	live, liveRefresh := e.connect(o, o.Org)
	_, rotated := e.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {liveRefresh}, "resource": {mcpURL}})
	live = rotated["access_token"].(string)
	e.form("/oauth/revoke", url.Values{"token": {liveRefresh}}) // старый, уже обменянный токен
	if !works(live) {
		t.Fatalf("MCP-56: обменянный токен обновления закрыл живое подключение")
	}
	if code, _ := e.form("/oauth/revoke", url.Values{"token": {rotated["refresh_token"].(string)}, "client_id": {"someone-else"}}); code == 200 {
		t.Fatalf("MCP-56: отзыв с чужим client_id принят")
	}
	if !works(live) {
		t.Fatalf("MCP-56: чужой client_id закрыл подключение")
	}

	// MCP-58: смена пароля закрывает подключения ИИ-приложений во всех домах.
	a, _ := e.connect(o, o.Org)
	newPw := "new-pass-" + uniq()
	e.expect("смена пароля", e.do(req{method: "POST", path: "/auth/password", token: o.Token,
		body: map[string]string{"current_password": o.Password, "new_password": newPw}}), 200)
	if works(a) {
		t.Fatalf("MCP-58: после смены пароля ИИ-приложение работает")
	}

	// MCP-58: сброс пароля по ссылке — тоже, и при уже подтверждённой почте.
	p := e.owner("mcpsecreset")
	e.db.Model(&models.User{}).Where("id = ?", p.UserID).Update("email_verified_at", time.Now())
	b, br := e.connect(p, p.Org)
	raw := "reset-" + uniq()
	e.db.Create(&models.PasswordReset{UserID: p.UserID, TokenHash: auth.HashToken(raw), ExpiresAt: time.Now().Add(time.Hour)})
	e.expect("сброс пароля", e.do(req{method: "POST", path: "/auth/password/reset", body: map[string]string{"token": raw, "password": "reset-pass-" + uniq()}}), 200)
	if works(b) || refreshes(br) {
		t.Fatalf("MCP-58: после сброса пароля ИИ-приложение работает")
	}
}
