package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/models"
)

const allRights = "tasks,kitchen,shopping,team"

// consent — экран согласия: что попросило приложение (scope) и что включил человек (nil — экран прежней версии).
func (e *env) consent(a acct, org uint, scope string, rights []string) (status int, access string, rightsShown []any) {
	e.t.Helper()
	return e.consentVia(claudeRedirect, a, org, scope, rights)
}

const (
	claudeRedirect  = "https://claude.ai/api/mcp/auth_callback"
	chatgptRedirect = "https://chatgpt.com/connector_platform_oauth_redirect"
	grokRedirect    = "https://grok.com/connectors-oauth-exchange-code/"
)

// consentVia — то же через другое приложение: одно приложение у человека в доме подключено один раз (MCP-57),
// второе одновременное подключение с другими правами — это другое приложение.
func (e *env) consentVia(redirect string, a acct, org uint, scope string, rights []string) (status int, access string, rightsShown []any) {
	e.t.Helper()
	c := e.registerClientVia(redirect)
	q := url.Values{"response_type": {"code"}, "client_id": {c.id}, "redirect_uri": {redirect},
		"code_challenge": {challenge(c.verifier)}, "code_challenge_method": {"S256"}, "state": {"st-1"}, "resource": {mcpURL}}
	if scope != "" {
		q.Set("scope", scope)
	}
	w := e.do(req{method: "GET", path: "/oauth/authorize?" + q.Encode()})
	e.expect("authorize", w, 302)
	loc, _ := url.Parse(w.Header().Get("Location"))
	id := loc.Query().Get("req")
	w = e.do(req{method: "GET", path: "/oauth/requests/" + id, token: a.Token})
	e.expect("запрос согласия", w, 200)
	rightsShown, _ = e.json(w)["rights"].([]any)
	body := map[string]any{"approve": true, "org_id": org}
	if rights != nil {
		body["rights"] = rights
	}
	w = e.do(req{method: "POST", path: "/oauth/requests/" + id + "/decision", token: a.Token, body: body})
	if w.Code != 200 {
		return w.Code, "", rightsShown
	}
	red, _ := url.Parse(e.json(w)["redirect"].(string))
	code, m := e.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {red.Query().Get("code")},
		"redirect_uri": {redirect}, "client_id": {c.id}, "code_verifier": {c.verifier}, "resource": {mcpURL}})
	if code != 200 {
		e.t.Fatalf("обмен кода: %d %v", code, m)
	}
	return 200, m["access_token"].(string), rightsShown
}

func (e *env) toolNames(token string) map[string]bool {
	e.t.Helper()
	out := map[string]bool{}
	_, m, _ := e.mcpCall(token, "tools/list", map[string]any{})
	res, _ := m["result"].(map[string]any)
	list, _ := res["tools"].([]any)
	for _, x := range list {
		out[x.(map[string]any)["name"].(string)] = true
	}
	return out
}

func (e *env) connections(a acct) []map[string]any {
	e.t.Helper()
	return e.jsonList(e.do(req{method: "GET", path: "/me/connections", token: a.Token}))
}

func code(text string) string {
	var x struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal([]byte(text), &x)
	return x.Code
}

// MCP-21, MCP-22, MCP-23: права подключения — согласие, прежние подключения, смена прав в «Подключениях».
func TestMCPRights(t *testing.T) {
	e := newEnv(t, 1400)
	o, other := e.owner("rights"), e.owner("rightsOther")
	mod := e.member(o, "manager", "rights")
	e.recipe(o, "Борщ", e.dishType(o, "Обед"))

	// Новые права на сервере выключены: один переключатель «Рецепты», всё остальное — отказ.
	t.Setenv("MCP_RIGHTS", "")
	if _, _, shown := e.consent(o, o.Org, "", nil); fmt.Sprint(shown) != "[map[key:recipes on:true]]" {
		t.Fatalf("права, пока новых нет: %v", shown)
	}
	for _, r := range [][]string{{"tasks"}, {"recipes", "team"}, {"kitchen"}, {}, {"admin"}} {
		if s, _, _ := e.consent(o, o.Org, "", r); s != 400 {
			t.Fatalf("согласие на %v: %d", r, s)
		}
	}
	_, legacy, _ := e.consentVia(grokRedirect, o, o.Org, "recipes offline_access", nil)
	if n := e.toolNames(legacy); len(n) != 10 || n["get_home"] {
		t.Fatalf("прежнее подключение: %v", n)
	}

	t.Setenv("MCP_RIGHTS", allRights)
	// Прежнее подключение само ничего не получило: те же девять действий с рецептами и get_guide (в нём о доме ничего), о доме не знает.
	if n := e.toolNames(legacy); len(n) != 10 || n["get_home"] {
		t.Fatalf("прежнее подключение после включения прав: %v", n)
	}
	if txt, isErr := e.tool(legacy, "get_home", nil); !isErr || code(txt) != "no_access" || strings.Contains(txt, "Дом") {
		t.Fatalf("о доме без права: %s", txt)
	}
	// Имена людей — только если включил сам: tasks и team выключены, даже когда приложение их просит.
	for _, scope := range []string{"", "recipes", "tasks kitchen shopping team offline_access"} {
		_, _, shown := e.consent(o, o.Org, scope, []string{"shopping"})
		want := "[map[key:tasks on:false] map[key:kitchen on:true] map[key:shopping on:%v] map[key:team on:false]]"
		if fmt.Sprint(shown) != fmt.Sprintf(want, scope != "recipes") {
			t.Fatalf("переключатели для scope %q: %v", scope, shown)
		}
	}
	// Экран прежней версии (без списка прав) — только рецепты, что бы ни попросило приложение.
	_, old, _ := e.consent(o, o.Org, "tasks kitchen shopping team", nil)
	if n := e.toolNames(old); len(n) != 10 {
		t.Fatalf("согласие без списка прав дало больше рецептов: %v", n)
	}
	// Без единого права, с чужим или прежним правом — нельзя.
	for _, r := range [][]string{{}, {"recipes"}, {"tasks", "own_home"}, {"offline_access"}, {"tasks "}} {
		if s, _, _ := e.consent(o, o.Org, "", r); s != 400 {
			t.Fatalf("согласие на %q: %d", r, s)
		}
	}
	if s, _, _ := e.consent(mod, o.Org, "", []string{"tasks"}); s != 403 {
		t.Fatalf("модератор подключил приложение: %d", s)
	}
	if s, _, _ := e.consent(o, other.Org, "", []string{"tasks"}); s != 403 {
		t.Fatalf("чужой дом: %d", s)
	}

	// Только покупки: рецептов нет, о доме — есть; спросили рецепт — понятный отказ.
	_, shop, _ := e.consentVia(chatgptRedirect, o, o.Org, "", []string{"shopping"})
	if n := e.toolNames(shop); n["find_recipes"] || !n["get_home"] {
		t.Fatalf("только покупки: %v", n)
	}
	if txt, isErr := e.tool(shop, "find_recipes", nil); !isErr || code(txt) != "no_access" || strings.Contains(txt, "Борщ") {
		t.Fatalf("рецепты без права: %s", txt)
	}
	if _, isErr := e.tool(shop, "no_such_tool", nil); !isErr {
		t.Fatal("незнакомый инструмент")
	}
	txt, isErr := e.tool(shop, "get_home", nil)
	if isErr || !strings.Contains(txt, `"my_role": "owner"`) || !strings.Contains(txt, `"not_allowed"`) || strings.Contains(txt, o.Email) {
		t.Fatalf("get_home: %s", txt)
	}

	// «Подключения»: включить и выключить, действует сразу, без нового токена.
	cs := e.connections(o)
	// Одно приложение — одно подключение (MCP-57): прежнее — Grok, только покупки — ChatGPT, остальное — последний Claude.
	var id, legacyID float64
	for _, x := range cs {
		switch x["client_name"] {
		case "ChatGPT":
			id = x["id"].(float64)
		case "Grok":
			legacyID = x["id"].(float64)
		}
	}
	if id == 0 || legacyID == 0 || len(cs) != 3 {
		t.Fatalf("подключения: %v", cs)
	}
	put := func(a acct, id float64, rights any) int {
		return e.do(req{method: "PUT", path: fmt.Sprintf("/me/connections/%.0f/rights", id), token: a.Token, body: map[string]any{"rights": rights}}).Code
	}
	if s := put(o, id, []string{"kitchen", "recipes"}); s != 400 {
		t.Fatalf("прежнее право новому подключению: %d", s)
	}
	if s := put(o, id, []string{"kitchen", "tasks"}); s != 200 {
		t.Fatalf("сменить права: %d", s)
	}
	if n := e.toolNames(shop); !n["find_recipes"] {
		t.Fatalf("право включили — инструментов нет: %v", n)
	}
	for _, x := range e.connections(o) {
		if x["id"] == id && fmt.Sprint(x["rights"]) != "[tasks kitchen]" {
			t.Fatalf("права в «Подключениях»: %v", x["rights"])
		}
	}
	put(o, id, []string{"team"})
	if txt, isErr := e.tool(shop, "find_recipes", nil); !isErr || code(txt) != "no_access" {
		t.Fatalf("право выключили, а рецепты читаются: %s", txt)
	}
	for _, bad := range []any{[]string{}, []string{"own_home"}, "tasks", nil} {
		if s := put(o, id, bad); s != 400 {
			t.Fatalf("права %v: %d", bad, s)
		}
	}
	for _, a := range []acct{mod, other} {
		if s := put(a, id, []string{"tasks"}); s != 404 {
			t.Fatalf("чужое подключение: %d", s)
		}
	}
	// Прежнее подключение: рецепты остаются, включили остальное — есть; «Рецепты и меню» заменяют прежние рецепты.
	if s := put(o, legacyID, []string{"recipes", "shopping"}); s != 200 {
		t.Fatalf("прежнее + покупки: %d", s)
	}
	if n := e.toolNames(legacy); !n["find_recipes"] || !n["get_home"] {
		t.Fatalf("прежнее + покупки: %v", n)
	}
	put(o, legacyID, []string{"kitchen"})
	if s := put(o, legacyID, []string{"recipes"}); s != 400 {
		t.Fatalf("вернуться к прежнему праву нельзя: %d", s)
	}

	// Право выключили на сервере — не работает и у тех, кто его дал.
	t.Setenv("MCP_RIGHTS", "shopping")
	if txt, isErr := e.tool(legacy, "find_recipes", nil); !isErr || code(txt) != "no_access" {
		t.Fatalf("выключенное на сервере право работает: %s", txt)
	}
	t.Setenv("MCP_RIGHTS", allRights)

	// Отключили — сменить права нельзя.
	e.expect("отключить", e.do(req{method: "DELETE", path: fmt.Sprintf("/me/connections/%.0f", id), token: o.Token}), 200)
	if s := put(o, id, []string{"tasks"}); s != 404 {
		t.Fatalf("права отключённого: %d", s)
	}
	var g models.OAuthGrant
	e.db.First(&g, uint(id))
	if g.Scope != "team" || g.RevokedAt == nil {
		t.Fatalf("отключённое подключение изменилось: %+v", g)
	}
}

// MCP-24, SEC-43: роль меньше права — работает только то, что позволяет роль; понизили — подключения нет.
func TestMCPRightsFollowRole(t *testing.T) {
	e := newEnv(t, 1400)
	t.Setenv("MCP_RIGHTS", allRights)
	o := e.owner("rightsRole")
	adm := e.member(o, "admin", "rightsRole")
	_, tok, _ := e.consent(adm, o.Org, "", []string{"tasks", "kitchen", "shopping", "team"})
	if !e.toolNames(tok)["find_recipes"] {
		t.Fatal("админ: все права")
	}
	id := e.connections(adm)[0]["id"].(float64)
	// Роль поменяли в обход отзыва (например, напрямую в базе): токен всё равно не даёт того, чего роль не может.
	e.db.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ?", adm.UserID, o.Org).Update("role", "manager")
	if c, _, _ := e.mcpCall(tok, "tools/list", map[string]any{}); c != 401 {
		t.Fatalf("модератор с токеном админа: %d", c)
	}
	if s := e.do(req{method: "PUT", path: fmt.Sprintf("/me/connections/%.0f/rights", id), token: adm.Token, body: map[string]any{"rights": []string{"team"}}}).Code; s != 404 {
		t.Fatalf("модератор меняет права: %d", s)
	}
}

// MCP-31: лимит изменений и общий лимит обращений.
func TestMCPLimits(t *testing.T) {
	e := newEnv(t, 1)
	o := e.owner("mcpLimits")
	_, tok, _ := e.consent(o, o.Org, "", nil)
	var last string
	for i := 0; i < 31; i++ {
		last, _ = e.tool(tok, "undo_recipe_import", map[string]any{"import_id": 999999})
	}
	if code(last) != "rate_limited" || !strings.Contains(last, "retry_after_seconds") {
		t.Fatalf("31-е изменение: %s", last)
	}
	if _, isErr := e.tool(tok, "find_recipes", nil); isErr {
		t.Fatal("чтение при исчерпанных изменениях")
	}
	_, tok2, _ := e.consentVia(chatgptRedirect, o, o.Org, "", nil)
	if txt, _ := e.tool(tok2, "undo_recipe_import", map[string]any{"import_id": 999999}); code(txt) == "rate_limited" {
		t.Fatal("у другого подключения свой счёт")
	}
	got := 0
	for i := 0; i < 260; i++ {
		if got, _, _ = e.mcpCall(tok, "tools/list", map[string]any{}); got == 429 {
			break
		}
	}
	if got != 429 {
		t.Fatalf("общий лимит обращений: %d", got)
	}
}

// SEC-43: находки независимой проверки 01.12.2026.
func TestMCPRightsSecurity(t *testing.T) {
	e := newEnv(t, 1400)
	t.Setenv("MCP_RIGHTS", allRights)
	o := e.owner("rightsSec")
	e.recipe(o, "Борщ", e.dishType(o, "Обед"))

	// Подключили то же приложение ещё раз и выбрали меньше — прежнее, широкое, закрыто.
	c := e.registerClient()
	again := func(rights []string) (string, string, string) {
		id := e.authorize(c)
		w := e.do(req{method: "POST", path: "/oauth/requests/" + id + "/decision", token: o.Token, body: map[string]any{"approve": true, "org_id": o.Org, "rights": rights}})
		e.expect("разрешить", w, 200)
		red, _ := url.Parse(e.json(w)["redirect"].(string))
		_, m := e.form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {red.Query().Get("code")},
			"redirect_uri": {"https://claude.ai/api/mcp/auth_callback"}, "client_id": {c.id}, "code_verifier": {c.verifier}, "resource": {mcpURL}})
		return m["access_token"].(string), m["refresh_token"].(string), m["scope"].(string)
	}
	wide, wideRefresh, scope := again([]string{"kitchen", "tasks", "team"})
	if scope != "tasks kitchen team offline_access" {
		t.Fatalf("scope в ответе: %q", scope)
	}
	narrow, narrowRefresh, _ := again([]string{"shopping"})
	if st, _, _ := e.mcpCall(wide, "tools/list", map[string]any{}); st != 401 {
		t.Fatalf("прежнее широкое подключение работает: %d", st)
	}
	if st, _ := e.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {wideRefresh}}); st != 400 {
		t.Fatalf("прежнее подключение обновилось: %d", st)
	}
	if n := e.toolNames(narrow); n["find_recipes"] || len(e.connections(o)) != 1 {
		t.Fatalf("осталось новое: %v, подключений %d", n, len(e.connections(o)))
	}

	// Пачка запросов в одном теле — отказ.
	for _, body := range []string{`[{"jsonrpc":"2.0","id":1,"method":"tools/list"}]`, "  \n\t[]"} {
		hr := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
		hr.Header.Set("Content-Type", "application/json")
		hr.Header.Set("Accept", "application/json, text/event-stream")
		hr.Header.Set("Authorization", "Bearer "+narrow)
		w := httptest.NewRecorder()
		e.r.ServeHTTP(w, hr)
		if w.Code != 400 {
			t.Fatalf("пачка: %d", w.Code)
		}
	}
	if _, m, _ := e.mcpCall(narrow, "subscriptions/listen", map[string]any{}); m["error"] == nil {
		t.Fatalf("поток уведомлений открыт: %v", m)
	}
	_, m, _ := e.mcpCall(narrow, "tools/list", map[string]any{})
	if b, _ := json.Marshal(m); strings.Contains(string(b), `"cacheScope":"public"`) {
		t.Fatalf("список инструментов можно отдать другому: %s", b)
	}

	// Не те параметры — в том же виде, что и остальные ошибки.
	k := e.connections(o)[0]["id"].(float64)
	put := func(body map[string]any) int {
		return e.do(req{method: "PUT", path: fmt.Sprintf("/me/connections/%.0f/rights", k), token: o.Token, body: body}).Code
	}
	if st := put(map[string]any{"rights": []string{"kitchen"}, "was": []string{"shopping"}}); st != 200 {
		t.Fatalf("сменить: %d", st)
	}
	if txt, isErr := e.tool(narrow, "get_recipe", map[string]any{"id": "x"}); !isErr || code(txt) != "bad_input" {
		t.Fatalf("не те параметры: %s", txt)
	}
	// Устаревшая вкладка не возвращает выключенное; слишком большое тело и список — отказ.
	if st := put(map[string]any{"rights": []string{"shopping", "tasks"}, "was": []string{"shopping"}}); st != 409 {
		t.Fatalf("устаревшая вкладка: %d", st)
	}
	if st := put(map[string]any{"rights": strings.Split(strings.Repeat("tasks,", 20000), ",")}); st != 400 {
		t.Fatalf("огромный список: %d", st)
	}
	// Право выключили на сервере: обновление токена не обещает того, чего нет; не советуем включить то, чего нет.
	t.Setenv("MCP_RIGHTS", "shopping")
	if st, m := e.form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {narrowRefresh}}); st != 200 || m["scope"] != "offline_access" {
		t.Fatalf("scope после выключения: %d %v", st, m["scope"])
	}
	// Всё попрошенное выключено — invalid_scope, а не рецепты.
	q := url.Values{"response_type": {"code"}, "client_id": {c.id}, "redirect_uri": {"https://claude.ai/api/mcp/auth_callback"},
		"code_challenge": {challenge(c.verifier)}, "code_challenge_method": {"S256"}, "state": {"s"}, "scope": {"tasks team offline_access"}}
	if w := e.do(req{method: "GET", path: "/oauth/authorize?" + q.Encode()}); !strings.Contains(w.Header().Get("Location"), "error=invalid_scope") {
		t.Fatalf("выключенные права: %s", w.Header().Get("Location"))
	}
	// rights: null — ошибка экрана, а не «прежний экран».
	id := e.authorize(c)
	e.expect("rights null", e.do(req{method: "POST", path: "/oauth/requests/" + id + "/decision", token: o.Token,
		body: map[string]any{"approve": true, "org_id": o.Org, "rights": nil}}), 400)
}

// MCP-43: о подключении и о новом праве — письмо самому человеку, основному админу — пуш, если подключил другой.
func TestMCPConnectedNotice(t *testing.T) {
	e := newEnv(t, 1400)
	t.Setenv("MCP_RIGHTS", allRights)
	o := e.owner("notice")
	adm := e.member(o, "admin", "notice")
	var mu sync.Mutex
	var sent []mail.Message
	mail.TestHook = func(m mail.Message) { mu.Lock(); sent = append(sent, m); mu.Unlock() }
	t.Cleanup(func() { mail.TestHook = nil })
	letters := func(to string) (out []string) {
		mu.Lock()
		defer mu.Unlock()
		for _, m := range sent {
			if m.To == to && strings.Contains(m.Text, "Claude") {
				out = append(out, m.Text)
			}
		}
		return out
	}
	pushes := func(u uint) (n int64) {
		e.db.Model(&models.Notification{}).Where("user_id = ? AND kind = 'app_connected'", u).Count(&n)
		return n
	}
	e.consent(adm, o.Org, "", []string{"shopping"})
	if l := letters(adm.Email); len(l) != 1 || !strings.Contains(l[0], "Дом notice") || pushes(o.UserID) != 1 || pushes(adm.UserID) != 0 {
		t.Fatalf("подключил админ: писем %d, пушей %d", len(letters(adm.Email)), pushes(o.UserID))
	}
	id := e.connections(adm)[0]["id"].(float64)
	put := func(r []string) {
		e.expect("права", e.do(req{method: "PUT", path: fmt.Sprintf("/me/connections/%.0f/rights", id), token: adm.Token, body: map[string]any{"rights": r}}), 200)
	}
	put([]string{"shopping", "tasks"})
	put([]string{"tasks"}) // убавили — писать не о чем
	if l := letters(adm.Email); len(l) != 2 {
		t.Fatalf("новое право: писем %d", len(l))
	}
	if pushes(o.UserID) != 2 {
		t.Fatalf("о новом праве основной админ не узнал: %d", pushes(o.UserID))
	}
	for i := 0; i < 10; i++ { // туда-обратно почту не засыпает
		put([]string{"shopping"})
		put([]string{"tasks"})
	}
	n := len(letters(adm.Email))
	if n > 4 {
		t.Fatalf("писем о правах: %d", n)
	}
	before := pushes(o.UserID)
	put([]string{"tasks", "team"}) // новый набор — объявляем и после переключений
	if len(letters(adm.Email)) != n+1 || pushes(o.UserID) != before+1 {
		t.Fatalf("расширили молча: писем %d, пушей %d", len(letters(adm.Email)), pushes(o.UserID))
	}
	p := pushes(o.UserID)
	e.consent(o, o.Org, "", []string{"shopping"})
	if len(letters(o.Email)) != 1 || pushes(o.UserID) != p {
		t.Fatalf("подключил основной админ: писем %d, пушей %d", len(letters(o.Email)), pushes(o.UserID))
	}
}
