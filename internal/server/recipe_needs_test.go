package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipestore"
)

// recipeHome — дом для проверок «Что нужно», партии и основы: короткие запросы к рецептам от имени владельца.
type recipeHome struct {
	*env
	o acct
}

func (h recipeHome) as(a acct, method string, id float64, body map[string]any) *httptest.ResponseRecorder {
	path := "/admin/api/recipes"
	if id != 0 {
		path += fmt.Sprintf("/%.0f", id)
	}
	return h.do(req{method: method, path: path, token: a.Token, org: a.Org, body: body})
}

func (h recipeHome) add(body map[string]any) float64 {
	h.t.Helper()
	body["servings"] = 1
	w := h.as(h.o, "POST", 0, body)
	h.expect("создать "+fmt.Sprint(body["name"]), w, 201)
	id, _ := h.json(w)["id"].(float64)
	return id
}

func (h recipeHome) card(id float64) map[string]any { return h.json(h.as(h.o, "GET", id, nil)) }

// stored — три поля как лежат в базе, байт в байт.
func (h recipeHome) stored(id float64) (s struct{ Needs, Batch, MadeFrom *string }) {
	h.db.Raw("SELECT needs, batch, made_from FROM recipes WHERE id = ?", uint(id)).Scan(&s)
	return s
}

func (h recipeHome) kitchen(raw string) {
	h.t.Helper()
	eq, err := kitchen.Equipment{}.Apply([]byte(raw))
	if err != nil {
		h.t.Fatal(err)
	}
	now := time.Now()
	if err := h.db.Save(&models.KitchenEquipment{OrganizationID: h.o.Org, Data: eq, FilledAt: &now}).Error; err != nil {
		h.t.Fatal(err)
	}
}

func txt(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func raw(s string) json.RawMessage { return json.RawMessage(s) }

const (
	sauceBatch = `{"v":1,"kind":"base","default":12,"min":8,"max":12,"pack_servings":2,"vessels":[{"code":"pot","count":1,"l_per_serving":0.45,"swap":"сотейник"}],"prep_min":25,"cook_min":80,"total_min":147,"active_min":70,"cooling_min":42,"weight_g":[4500,5000],"pack_g":[750,830],"packing":{"weigh":"весь соус","cool":"слоем 2 см"},"label_note":"соус","reheat":"до кипения","sources":{"active_min":"расчёт"}}`
	meatIngr   = "Beef shoulder — 150 g\nCanned tomatoes — 200 g\nPasta — 80 g"
)

func pastaFrom(base float64) string {
	return fmt.Sprintf(`{"base_recipe_id":%.0f,"servings":1,"replaces":["beef shoulder","Canned tomatoes"],"active_min":15,"total_min":25,"steps":"Сварить пасту","reheat":"до кипения","needs":[]}`, base)
}

// KIT-14 (P17-AC10, AC11, AC14; P15-AC1…AC3): три состояния меток, старое приложение и помощник ничего не стирают.
func TestRecipeNeeds(t *testing.T) {
	e := newEnv(t, 1500)
	h := recipeHome{e, e.owner("needs")}
	helper := e.member(h.o, "helper", "needs")

	groups := `[["waffle_maker"],["hand_blender","food_processor"]]`
	id := h.add(map[string]any{"name": "Вафли", "needs": raw(groups)})
	none := h.add(map[string]any{"name": "Каша", "needs": raw(`[]`)})
	unchecked := h.add(map[string]any{"name": "Суп"})
	for want, rid := range map[string]float64{groups: id, `[]`: none, `null`: unchecked} {
		if got := h.card(rid); txt(got["needs"]) != want || txt(got["missing"]) != `[]` || txt(got["used_in"]) != `[]` || got["base_recipe"] != nil {
			t.Errorf("рецепт %s: %v", want, got)
		}
	}

	// Кухня без вафельницы: missing в списке и карточке, у помощника тоже; метки и рецепт прежние (AC9).
	h.kitchen(`{"pots":1,"max_pot_l":5,"items":["scale","food_processor"]}`)
	for _, a := range []acct{h.o, helper} {
		if got := e.json(h.as(a, "GET", id, nil)); txt(got["missing"]) != `[["waffle_maker"]]` || got["is_active"] != true {
			t.Errorf("карточка: %v", got)
		}
		for _, r := range e.jsonList(h.as(a, "GET", 0, nil)) {
			want := `[]`
			if r["id"] == id {
				want = `[["waffle_maker"]]`
			}
			if txt(r["missing"]) != want {
				t.Errorf("список, %v: missing %s", r["name"], txt(r["missing"]))
			}
		}
	}

	// Партия и основа — рядом с метками; старое приложение шлёт форму без них.
	batch := strings.Replace(sauceBatch, `"base"`, `"ready"`, 1)
	e.expect("партия", h.as(h.o, "PUT", id, map[string]any{"name": "Вафли", "servings": 1, "batch": raw(batch)}), 200)
	if got := h.stored(id); got.Batch == nil || *got.Batch != batch || *got.Needs != groups {
		t.Fatalf("партия записана не как пришла:\n%s\n%s", txt(got.Batch), batch)
	}
	before := h.stored(id)
	e.expect("старое приложение", h.as(h.o, "PUT", id, map[string]any{"name": "Вафли тыквенные", "servings": 1, "is_active": true}), 200)
	e.expect("помощник", h.as(helper, "PUT", id, map[string]any{"name": "Вафли", "servings": 1, "instructions": "1. Печь.",
		"needs": raw(`[]`), "batch": raw(`null`), "made_from": raw(`{"bad":1}`)}), 200)
	e.expect("убрать", e.do(req{method: "POST", path: fmt.Sprintf("/admin/api/recipes/%.0f/remove", id), token: h.o.Token, org: h.o.Org}), 200)
	e.expect("вернуть", e.do(req{method: "POST", path: fmt.Sprintf("/admin/api/recipes/%.0f/restore", id), token: h.o.Token, org: h.o.Org}), 200)
	if after := h.stored(id); txt(after) != txt(before) {
		t.Fatalf("поля изменились:\n%s\n%s", txt(before), txt(after))
	}
	if got := h.card(id); got["instructions"] != "1. Печь." {
		t.Errorf("текст помощника не сохранён: %v", got["instructions"])
	}

	// Плохие метки — 400, рецепт прежний целиком; null и [] различаются.
	for _, bad := range []string{`[[]]`, `[["sous_vide"]]`, `"oven"`, `[` + strings.Repeat(`["oven"],`, 12) + `["oven"]]`,
		`[["oven","tray","pot","pan","whisk","grater","mixer"]]`} {
		w := h.as(h.o, "PUT", id, map[string]any{"name": "Другое", "servings": 1, "needs": raw(bad)})
		if e.expect("метки "+bad, w, 400); e.json(w)["code"] != "bad_needs" {
			t.Errorf("%s: %v", bad, e.json(w))
		}
	}
	if got := h.card(id); got["name"] != "Вафли" || txt(got["needs"]) != groups {
		t.Errorf("после ошибки рецепт изменился: %v", got)
	}
	w := h.as(h.o, "PUT", id, map[string]any{"name": "Вафли", "servings": 1, "batch": raw(`{"kind":"ready","default":1,"x":1}`)})
	if e.expect("плохая партия", w, 400); e.json(w)["code"] != "bad_batch" || e.json(w)["field"] != "x" {
		t.Errorf("плохая партия: %v", e.json(w))
	}
	e.expect("ничего особенного", h.as(h.o, "PUT", id, map[string]any{"name": "Вафли", "servings": 1, "needs": raw(`[]`)}), 200)
	if s := h.stored(id); s.Needs == nil || *s.Needs != `[]` {
		t.Errorf("[] в базе: %s", txt(s))
	}
	e.expect("не проверен", h.as(h.o, "PUT", id, map[string]any{"name": "Вафли", "servings": 1, "needs": raw(`null`), "batch": raw(`null`)}), 200)
	if s := h.stored(id); s.Needs != nil || s.Batch != nil {
		t.Errorf("null в базе: %s", txt(s))
	}

	// В журнале правка меток видна как needs и не считается исправлением текста.
	var fields []string
	e.db.Model(&models.RecipeChange{}).Where("organization_id = ? AND new_recipe_id = ? AND action = 'recipe_edited'", h.o.Org, uint(id)).
		Order("id DESC").Limit(1).Pluck("fields", &fields)
	if len(fields) != 1 || fields[0] != "needs" {
		t.Errorf("журнал: %v", fields)
	}
	stranger := e.owner("needs-other")
	e.expect("чужой дом", h.as(acct{Token: stranger.Token, Org: stranger.Org}, "PUT", id, map[string]any{"name": "X", "needs": raw(`[]`)}), 404)
}

// PB-16 (P15-AC4): связь блюда с основой — проверки, ответ, основу убрали.
func TestRecipeMadeFrom(t *testing.T) {
	e := newEnv(t, 1500)
	h := recipeHome{e, e.owner("base")}
	other := recipeHome{e, e.owner("base-other")}
	sauce := h.add(map[string]any{"name": "Соус", "ingredients": "Beef shoulder — 150 g", "batch": raw(sauceBatch)})
	foreign := other.add(map[string]any{"name": "Соус", "ingredients": "Beef shoulder — 150 g", "batch": raw(sauceBatch)})
	plain := h.add(map[string]any{"name": "Рис"})
	pasta := h.add(map[string]any{"name": "Паста", "ingredients": meatIngr})

	put := func(id float64, field, v string) *httptest.ResponseRecorder {
		c := h.card(id)
		return h.as(h.o, "PUT", id, map[string]any{"name": c["name"], "servings": 1, "ingredients": c["ingredients"], field: raw(v)})
	}
	good := pastaFrom(sauce)
	for _, x := range []struct{ name, body, field string }{
		{"на себя", pastaFrom(pasta), "base_recipe_id"},
		{"не основа", pastaFrom(plain), "base_recipe_id"},
		{"чужой дом", pastaFrom(foreign), "base_recipe_id"},
		{"нет такого", pastaFrom(999999999), "base_recipe_id"},
		{"продукта нет в составе", strings.Replace(good, "Canned tomatoes", "Cream", 1), "replaces[1]"},
		{"без шагов", strings.Replace(good, `"steps":"Сварить пасту",`, "", 1), "steps"},
	} {
		w := put(pasta, "made_from", x.body)
		if e.expect(x.name, w, 400); e.json(w)["code"] != "bad_made_from" || e.json(w)["field"] != x.field {
			t.Errorf("%s: %v", x.name, e.json(w))
		}
	}
	if h.stored(pasta).MadeFrom != nil {
		t.Fatal("после ошибок связь записана")
	}
	w := put(pasta, "made_from", good)
	e.expect("связь", w, 200)
	if got := e.json(w); txt(got["base_recipe"]) != fmt.Sprintf(`{"id":%.0f,"name":"Соус"}`, sauce) || txt(got["made_from"].(map[string]any)["needs"]) != `[]` {
		t.Errorf("ответ: %v", got)
	}
	usedIn := fmt.Sprintf(`[{"id":%.0f,"name":"Паста"}]`, pasta)
	if got := txt(h.card(sauce)["used_in"]); got != usedIn {
		t.Errorf("карточка основы: %s", got)
	}
	inList := func() (base, used string) {
		for _, r := range e.jsonList(h.as(h.o, "GET", 0, nil)) {
			switch r["id"] {
			case pasta:
				base = txt(r["base_recipe"])
			case sauce:
				used = txt(r["used_in"])
			}
		}
		return base, used
	}
	if base, used := inList(); used != usedIn || !strings.Contains(base, "Соус") {
		t.Errorf("список: %s %s", base, used)
	}

	// Основа из основы — нельзя ни с какой стороны.
	w = put(sauce, "made_from", strings.Replace(pastaFrom(pasta), `,"Canned tomatoes"`, "", 1))
	if e.expect("основа из другого", w, 400); e.json(w)["code"] != "bad_made_from" {
		t.Errorf("основа из другого: %v", e.json(w))
	}
	w = put(pasta, "batch", sauceBatch)
	if e.expect("блюдо из основы стало основой", w, 400); e.json(w)["code"] != "bad_batch" || e.json(w)["field"] != "kind" {
		t.Errorf("блюдо стало основой: %v", e.json(w))
	}

	// Старое приложение поправило состав — связь на месте. Основу убрали — блюдо обычное; вернули — связь снова есть.
	e.expect("поправить состав", h.as(h.o, "PUT", pasta, map[string]any{"name": "Паста", "servings": 1, "ingredients": "Pasta — 80 g"}), 200)
	state := func(what string) {
		t.Helper()
		e.expect(what, e.do(req{method: "POST", path: fmt.Sprintf("/admin/api/recipes/%.0f/%s", sauce, what), token: h.o.Token, org: h.o.Org}), 200)
	}
	state("remove")
	if got := h.card(pasta); got["base_recipe"] != nil || got["made_from"] == nil {
		t.Errorf("основу убрали: %v", got)
	}
	if base, used := inList(); base != "null" || used != "[]" {
		t.Errorf("основу убрали, список: %s %s", base, used)
	}
	state("restore")
	if got := h.card(pasta); got["base_recipe"] == nil {
		t.Errorf("основу вернули: %v", got)
	}
	e.expect("удалить основу", h.as(h.o, "DELETE", sauce, nil), 200)
	if got := h.card(pasta); got["base_recipe"] != nil {
		t.Errorf("основу удалили: %v", got)
	}
	e.expect("снять связь", put(pasta, "made_from", `null`), 200)
	if h.stored(pasta).MadeFrom != nil {
		t.Error("null не снял связь")
	}
}

// Правка, прочитавшая рецепт до чужой записи меток, их не затирает.
func TestKeepStateKitchen(t *testing.T) {
	stale := models.Recipe{Name: "Новое"}
	cur := models.Recipe{Name: "Старое", Needs: kitchen.Needs{{kitchen.Oven}}, Batch: &kitchen.Batch{Kind: kitchen.KindBase},
		MadeFrom: &kitchen.MadeFrom{BaseRecipeID: 7}}
	recipestore.KeepState(&stale, cur, false)
	if stale.Name != "Новое" || txt(stale.Needs) != txt(cur.Needs) || stale.Batch != cur.Batch || stale.MadeFrom != cur.MadeFrom {
		t.Fatalf("%+v", stale)
	}
}

// KIT-16 (P17-AC15, AC16): «Нужно» в тексте и таблице, предпросмотр, итог, замена без строки.
func TestImportNeeds(t *testing.T) {
	e := newEnv(t, 1500)
	sink := withSink(t)
	h := recipeHome{e, e.owner("imp-needs")}
	h.kitchen(`{"items":["scale"]}`)
	send := func(body map[string]any, code int) map[string]any {
		t.Helper()
		w := e.do(req{method: "POST", path: "/admin/api/recipe-imports", token: h.o.Token, org: h.o.Org, body: body})
		e.expect("загрузка", w, code)
		return e.json(w)
	}
	saved := func(name string) string {
		var r models.Recipe
		e.db.Where("organization_id = ? AND name = ?", h.o.Org, name).First(&r)
		return txt(r.Needs)
	}
	const tail = "\nИнгредиенты:\nМука — 50 г\nКак готовить:\n1. Смешать.\n\n"
	text := "## Вафли\nНужно: вафельница" + tail + "## Каша\nНужно: ничего особенного" + tail + "## Лепёшка\nНужно: тандыр" + tail + "## Рис\n" + tail
	items := objs(send(map[string]any{"text": text, "dry_run": true}, 200)["items"])
	for i, want := range []string{`[["waffle_maker"]] [["waffle_maker"]]`, `[] []`, `null []`, `null []`} {
		if got := txt(items[i]["needs"]) + " " + txt(items[i]["missing"]); got != want || items[i]["line"] == nil {
			t.Errorf("предпросмотр %d: %s, ждали %s", i+1, got, want)
		}
	}
	if !strings.Contains(txt(items[2]["warnings"]), `{"code":"plan_value","field":"needs","value":"тандыр"}`) {
		t.Errorf("предупреждение: %s", txt(items[2]["warnings"]))
	}
	create := []map[string]any{}
	for i := 1; i <= 4; i++ {
		create = append(create, map[string]any{"index": i, "action": "create"})
	}
	if res := send(map[string]any{"text": text, "decisions": create}, 201); res["created"] != 4.0 || res["missing_count"] != 1.0 {
		t.Errorf("итог: %v", res)
	}
	if saved("Вафли") != `[["waffle_maker"]]` || saved("Каша") != `[]` || saved("Лепёшка") != `null` || saved("Рис") != `null` {
		t.Errorf("записано: %s %s %s %s", saved("Вафли"), saved("Каша"), saved("Лепёшка"), saved("Рис"))
	}
	if ev, ok := sink.find("recipe_needs_set", byHome(h.o.Org)); !ok || ev.Props["from"] != "import" || ev.Props["kind"] != "some" || ev.Props["count"] != 2 {
		t.Errorf("событие: %+v", ev.Props)
	}

	// Замена без строки: метки прежние, предпросмотр показывает их; со строкой — новые.
	replace := []map[string]any{{"index": 1, "action": "replace"}}
	again := "## Вафли\n" + tail
	if it := objs(send(map[string]any{"text": again, "dry_run": true}, 200)["items"])[0]; txt(it["needs"]) != `[["waffle_maker"]]` || txt(it["missing"]) != `[["waffle_maker"]]` {
		t.Errorf("предпросмотр повтора: %v", it)
	}
	var waffles models.Recipe
	e.db.Where("organization_id = ? AND name = 'Вафли'", h.o.Org).First(&waffles)
	h.as(h.o, "PUT", float64(waffles.ID), map[string]any{"name": "Вафли", "servings": 1, "batch": raw(sauceBatch)})
	send(map[string]any{"text": again, "decisions": replace}, 201)
	if s := h.stored(float64(waffles.ID)); s.Batch == nil || *s.Batch != sauceBatch || saved("Вафли") != `[["waffle_maker"]]` {
		t.Errorf("замена стёрла поля: %s", txt(s))
	}
	send(map[string]any{"text": "## Вафли\nNeeds: oven" + tail, "decisions": replace}, 201)
	if saved("Вафли") != `[["oven"]]` {
		t.Errorf("замена со строкой: %s", saved("Вафли"))
	}

	table := "Название;Тип блюда;Ингредиенты;Нужно\nПанкейки;Завтрак;Мука — 50 г;\"вафельница; весы или мясорубка\"\n" +
		"Хлеб;Завтрак;Мука — 50 г;тандыр\nОладьи;Завтрак;Мука — 50 г;ничего\n"
	w := e.do(req{method: "POST", path: "/admin/api/recipe-imports/csv", token: h.o.Token, org: h.o.Org,
		body: map[string]any{"data": base64.StdEncoding.EncodeToString([]byte(table))}})
	e.expect("таблица", w, 200)
	res := e.json(w)
	unread := objs(res["needs_rows"])
	if res["created"] != 3.0 || res["missing_count"] != 1.0 || len(unread) != 1 || unread[0]["row"] != 3.0 ||
		unread[0]["name"] != "Хлеб" || unread[0]["value"] != "тандыр" {
		t.Errorf("таблица: %v", res)
	}
	if saved("Панкейки") != `[["waffle_maker"],["scale","meat_grinder"]]` || saved("Хлеб") != `null` || saved("Оладьи") != `[]` {
		t.Errorf("из таблицы: %s %s %s", saved("Панкейки"), saved("Хлеб"), saved("Оладьи"))
	}
}

// ANL: recipe_needs_set — один раз на действие, from только из списка; без меток, без смены и после ошибки — ничего.
func TestRecipeNeedsEvent(t *testing.T) {
	e := newEnv(t, 1500)
	sink := withSink(t)
	h := recipeHome{e, e.owner("needs-anl")}
	count := func() int { return sink.count("recipe_needs_set", byHome(h.o.Org)) }
	last := func() analytics.Event { ev, _ := sink.find("recipe_needs_set", byHome(h.o.Org)); return ev }

	id := h.add(map[string]any{"name": "Рыба", "needs": raw(`[["oven"]]`), "from": "hint"})
	if ev := last(); count() != 1 || ev.Props["from"] != "hint" || ev.Props["kind"] != "some" || ev.Props["count"] != 1 {
		t.Fatalf("создание: %d %+v", count(), ev.Props)
	}
	h.add(map[string]any{"name": "Рис"})
	put := func(body map[string]any) int {
		body["name"], body["servings"] = "Рыба", 1
		return h.as(h.o, "PUT", id, body).Code
	}
	put(map[string]any{})                           // поля нет
	put(map[string]any{"needs": raw(`[["oven"]]`)}) // то же самое
	put(map[string]any{"needs": raw(`[["nope"]]`)}) // ошибка
	put(map[string]any{"needs": raw(`null`)})       // сняли
	if put(map[string]any{"from": "form"}) != 200 || count() != 1 {
		t.Fatalf("лишние события: %d", count())
	}
	put(map[string]any{"needs": raw(`[]`), "from": "Мой рецепт"})
	if ev := last(); count() != 2 || ev.Props["from"] != "form" || ev.Props["kind"] != "none" {
		t.Fatalf("правка: %d %+v", count(), ev.Props)
	}
}

// Расчёт до сохранения и подсказка. Маршруты в роутере — задача B2, поэтому здесь обработчики на своём роутере.
func TestRecipeFitAndSuggest(t *testing.T) {
	e := newEnv(t, 1500)
	h := recipeHome{e, e.owner("fit")}
	other := recipeHome{e, e.owner("fit-other")}
	sauce := h.add(map[string]any{"name": "Соус", "batch": raw(sauceBatch), "needs": raw(`[["meat_grinder","food_processor"]]`)})
	plain := h.add(map[string]any{"name": "Рис"})
	foreign := other.add(map[string]any{"name": "Соус", "batch": raw(sauceBatch)})

	api := handlers.NewAdminHandler(e.db)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(middleware.ContextKeyUserID, h.o.UserID)
		c.Set(middleware.ContextKeyMembership, &models.Membership{OrganizationID: h.o.Org, UserID: h.o.UserID, Role: models.RoleOwner})
	})
	r.GET("/recipes/:id/fit", api.RecipeFit)
	r.POST("/recipes/needs-suggest", api.SuggestRecipeNeeds)
	call := func(method, path, body string) (int, map[string]any) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, e.json(w)
	}
	fit := func(id float64, query string) (int, map[string]any) {
		return call(http.MethodGet, fmt.Sprintf("/recipes/%.0f/fit?%s", id, query), "")
	}

	// Кухня не заполнена: 5 л, 8 порций, с пометкой «считаем на».
	code, m := fit(sauce, "servings=12&pack_servings=2")
	f, _ := m["fit"].(map[string]any)
	if code != 200 || f["code"] != "pot_small" || f["holds"] != 8.0 || f["assumed"] != true || f["total"] != 12.0 {
		t.Fatalf("не заполнена: %d %v", code, m)
	}
	h.kitchen(`{"pots":1,"max_pot_l":8,"items":["meat_grinder"]}`)
	if _, m := fit(sauce, "servings=12"); m["fit"].(map[string]any)["code"] != "ok" {
		t.Errorf("8 л: %v", m)
	}
	h.kitchen(`{"pots":1,"max_pot_l":8,"items":["scale"]}`)
	if _, m := fit(sauce, "servings=7.5"); m["fit"].(map[string]any)["code"] != "missing" {
		t.Errorf("нет мясорубки: %v", m)
	}
	if code, m := fit(plain, "servings=2"); code != 200 || m["fit"] != nil {
		t.Errorf("обычный рецепт: %d %v", code, m)
	}
	for _, q := range []string{"", "servings=0", "servings=1.3", "servings=NaN", "servings=241", "servings=x", "servings=4&pack_servings=0", "servings=4&pack_servings=21"} {
		if code, m := fit(sauce, q); code != 400 || m["code"] != "bad_servings" {
			t.Errorf("%q: %d %v", q, code, m)
		}
	}
	if code, _ := fit(foreign, "servings=4"); code != 404 {
		t.Errorf("чужой рецепт: %d", code)
	}

	for body, want := range map[string]string{
		`{"name":"Тыквенные вафли","instructions":"Печь в вафельнице."}`: `[["waffle_maker"]]`,
		`{"name":"Рис"}`: `[]`,
	} {
		if code, m := call(http.MethodPost, "/recipes/needs-suggest", body); code != 200 || txt(m["needs"]) != want {
			t.Errorf("подсказка %s: %d %v", body, code, m)
		}
	}
	if code, m := call(http.MethodPost, "/recipes/needs-suggest", `{"name":"`+strings.Repeat("a", 2001)+`"}`); code != 400 || m["code"] != "too_long" {
		t.Errorf("длинное название: %d %v", code, m)
	}
	if code, _ := call(http.MethodPost, "/recipes/needs-suggest", `[`); code != 400 {
		t.Errorf("не JSON: %d", code)
	}
}
