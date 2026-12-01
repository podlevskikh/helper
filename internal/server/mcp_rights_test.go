package server

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

const allRights = "tasks,kitchen,shopping,team"

// consent — экран согласия: что попросило приложение (scope) и что включил человек (nil — экран прежней версии).
func (e *env) consent(a acct, org uint, scope string, rights []string) (status int, access string, rightsShown []any) {
	e.t.Helper()
	c := e.registerClient()
	q := url.Values{"response_type": {"code"}, "client_id": {c.id}, "redirect_uri": {"https://claude.ai/api/mcp/auth_callback"},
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
		"redirect_uri": {"https://claude.ai/api/mcp/auth_callback"}, "client_id": {c.id}, "code_verifier": {c.verifier}, "resource": {mcpURL}})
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
	_, legacy, _ := e.consent(o, o.Org, "recipes offline_access", nil)
	if n := e.toolNames(legacy); len(n) != 8 || n["get_home"] {
		t.Fatalf("прежнее подключение: %v", n)
	}

	t.Setenv("MCP_RIGHTS", allRights)
	// Прежнее подключение само ничего не получило: те же восемь действий, о доме не знает.
	if n := e.toolNames(legacy); len(n) != 8 || n["get_home"] {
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
	if n := e.toolNames(old); len(n) != 8 {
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
	_, shop, _ := e.consent(o, o.Org, "", []string{"shopping"})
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
	var id, legacyID float64
	var recipesOnly []float64 // от новых к старым; самое первое — из проверки выключенных прав, legacy — второе
	for _, x := range cs {
		if fmt.Sprint(x["rights"]) == "[shopping]" && id == 0 {
			id = x["id"].(float64)
		}
		if fmt.Sprint(x["rights"]) == "[recipes]" {
			recipesOnly = append(recipesOnly, x["id"].(float64))
		}
	}
	legacyID = recipesOnly[len(recipesOnly)-2]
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
	_, tok2, _ := e.consent(o, o.Org, "", nil)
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
