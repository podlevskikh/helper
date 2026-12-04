package server

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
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

// MCP-61 (M3): согласие принимает только браузер, где подключение начали. Чужой браузер получает 403 other_browser
// и запрос не забирает: тот, кто начал, по-прежнему может его открыть и решить.
func TestMCPConsentSameBrowser(t *testing.T) {
	e := newEnv(t, 1400)
	o := e.owner("mcpbrowser")
	victim := e.owner("mcpbrowserVictim")

	id := e.authorize(e.registerClient())
	if e.browser == "" {
		t.Fatalf("MCP-61: /oauth/authorize не поставил метку браузера")
	}
	for _, w := range []*httptest.ResponseRecorder{
		e.do(req{method: "GET", path: "/oauth/requests/" + id, token: victim.Token, otherBrowser: true}),
		e.do(req{method: "POST", path: "/oauth/requests/" + id + "/decision", token: victim.Token, otherBrowser: true,
			body: map[string]any{"approve": true, "org_id": victim.Org}}),
		e.do(req{method: "POST", path: "/oauth/requests/" + id + "/release", token: victim.Token, otherBrowser: true}),
		e.do(req{method: "GET", path: "/oauth/requests/" + id, token: victim.Token, headers: map[string]string{"Cookie": "hd_oauth_browser=" + strings.Repeat("x", 32)}}),
	} {
		if w.Code != 403 || code(w.Body.String()) != "other_browser" {
			t.Fatalf("MCP-61: чужой браузер: %d %s", w.Code, w.Body.String())
		}
	}
	// В своём браузере запрос открывается и решается — чужие попытки его не заняли.
	e.expect("MCP-61: свой браузер", e.do(req{method: "GET", path: "/oauth/requests/" + id, token: o.Token}), 200)
	e.expect("MCP-61: «Разрешить» в своём браузере", e.do(req{method: "POST", path: "/oauth/requests/" + id + "/decision", token: o.Token,
		body: map[string]any{"approve": true, "org_id": o.Org}}), 200)
	if n := len(e.connections(victim)); n != 0 {
		t.Fatalf("MCP-61: у того, кому прислали ссылку, появилось подключение: %d", n)
	}

	// Два подключения подряд в одном браузере: второе не перебивает первое.
	first := e.authorize(e.registerClient())
	second := e.authorize(e.registerClient())
	e.expect("MCP-61: первое из двух", e.do(req{method: "GET", path: "/oauth/requests/" + first, token: o.Token}), 200)
	e.expect("MCP-61: второе из двух", e.do(req{method: "GET", path: "/oauth/requests/" + second, token: o.Token}), 200)

	// Запрос без метки (создан до неё) открывается, как раньше.
	legacy := e.authorize(e.registerClient())
	e.db.Model(&models.OAuthRequest{}).Where("id = ?", legacy).Update("browser_hash", "")
	e.expect("MCP-61: запрос без метки", e.do(req{method: "GET", path: "/oauth/requests/" + legacy, token: o.Token, otherBrowser: true}), 200)
}

// MCP-62 (L5): владелица видит подключения ИИ других админов своего дома (кто подключил) и может их отключить;
// права чужого подключения не меняет. Админ чужих подключений не видит и не отключает.
func TestMCPOwnerSeesConnections(t *testing.T) {
	e := newEnv(t, 1400)
	o := e.owner("mcpowner")
	adm := e.member(o, "admin", "mcpowner")
	stranger := e.owner("mcpownerOther")

	admAccess, _ := e.connect(adm, o.Org)
	_, _ = e.connect(o, o.Org)
	strangerAccess, _ := e.connect(stranger, stranger.Org)

	list := e.connections(o)
	if len(list) != 2 {
		t.Fatalf("MCP-62: владелица видит %d подключений, ждали своё и админа: %v", len(list), list)
	}
	var admID, ownID float64
	for _, c := range list {
		if c["mine"] == true {
			ownID = c["id"].(float64)
		}
		if c["mine"] == false {
			admID = c["id"].(float64)
			if by, _ := c["by"].(string); by == "" {
				t.Fatalf("MCP-62: у чужого подключения нет «кто подключил»: %v", c)
			}
		} else if _, has := c["by"]; has {
			t.Fatalf("MCP-62: у своего подключения есть «by»: %v", c)
		}
	}
	if admID == 0 {
		t.Fatalf("MCP-62: подключения админа нет в списке владелицы: %v", list)
	}
	if l := e.connections(adm); len(l) != 1 || l[0]["mine"] != true {
		t.Fatalf("MCP-62: админ видит не только своё: %v", l)
	}

	path := fmt.Sprintf("/me/connections/%d", int(admID))
	e.expect("MCP-62: права чужого — не меняет", e.do(req{method: "PUT", path: path + "/rights", token: o.Token,
		body: map[string]any{"rights": []string{"recipes"}}}), 404)
	e.expect("MCP-62: чужой дом — не отключает", e.do(req{method: "DELETE", path: path, token: stranger.Token}), 404)
	e.expect("MCP-62: админ — не отключает подключение владелицы",
		e.do(req{method: "DELETE", path: fmt.Sprintf("/me/connections/%d", int(ownID)), token: adm.Token}), 404)
	e.expect("MCP-62: владелица отключает подключение админа", e.do(req{method: "DELETE", path: path, token: o.Token}), 200)
	if code, _, _ := e.mcpCall(admAccess, "tools/list", map[string]any{}); code == 200 {
		t.Fatalf("MCP-62: подключение админа работает после отключения владелицей")
	}
	if code, _, _ := e.mcpCall(strangerAccess, "tools/list", map[string]any{}); code != 200 {
		t.Fatalf("MCP-62: подключение в чужом доме задето")
	}
}
