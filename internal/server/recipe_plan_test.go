package server

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// TestRecipePlanFields — WP-14: поля рецепта для автоплана (активное время, впрок, холодильник, морозилка,
// «малышу можно», «для кого») в форме, через Claude и в загрузке списком; пустое active_min — пессимистично.
func TestRecipePlanFields(t *testing.T) {
	e := newEnv(t, 1500)
	o := e.owner("plan")
	recipe := func(id float64) models.Recipe {
		var r models.Recipe
		e.db.First(&r, uint(id))
		return r
	}

	// Форма: создать с полями; по умолчанию «для всех» и «неизвестно».
	w := e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": "Тефтели", "servings": 1, "prep_time": 15, "cook_time": 25,
			"active_min": 20, "make_ahead": true, "fridge_days": 3, "freezer_ok": true, "freezer_months": 2, "kid_ok": true}})
	e.expect("создать", w, 201)
	id := e.json(w)["id"].(float64)
	if got := e.json(w); got["active_min"] != 20.0 || got["audience"] != "family" || got["freezer_months"] != 2.0 {
		t.Fatalf("ответ на создание: %v", got)
	}
	r := recipe(id)
	if r.ActiveMin == nil || *r.ActiveMin != 20 || !r.MakeAhead || *r.FridgeDays != 3 || !r.FreezerOK || *r.FreezerMonths != 2 ||
		!r.KidOK || r.Audience != "family" {
		t.Fatalf("поля при создании: %+v", r)
	}
	plain := e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": "Каша", "servings": 1, "prep_time": 5, "cook_time": 10}})
	e.expect("без полей", plain, 201)
	plainID := e.json(plain)["id"].(float64)
	if p := recipe(plainID); p.ActiveMin != nil || p.Audience != "family" || p.MakeAhead {
		t.Fatalf("по умолчанию: %+v", p)
	}
	e.expect("неизвестная аудитория", e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": "X", "audience": "grandma"}}), 400)
	// Срок морозилки без «можно заморозить» — значит можно (как в правке и у Claude).
	frozen := e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": "Суп-пюре", "servings": 1, "freezer_months": 3}})
	e.expect("только срок морозилки", frozen, 201)
	if f := recipe(e.json(frozen)["id"].(float64)); !f.FreezerOK || *f.FreezerMonths != 3 {
		t.Fatalf("срок морозилки при создании: %+v", f)
	}
	e.expect("активно больше 600", e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": "Y", "active_min": 601}}), 400)

	// Старый клиент шлёт всё без новых полей — они не стираются.
	path := fmt.Sprintf("/admin/api/recipes/%.0f", id)
	e.expect("старый клиент", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Тефтели", "servings": 1, "is_active": true, "family_member": "all"}}), 200)
	if r := recipe(id); r.ActiveMin == nil || !r.MakeAhead || !r.KidOK || *r.FreezerMonths != 2 {
		t.Fatalf("старый клиент стёр поля: %+v", r)
	}
	// Правка: 0 — «неизвестно»; морозилка «нет» убирает срок.
	e.expect("правка", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Тефтели", "servings": 1, "is_active": true, "active_min": 0, "freezer_ok": false,
			"audience": "child"}}), 200)
	if r := recipe(id); r.ActiveMin != nil || r.FreezerOK || r.FreezerMonths != nil || r.Audience != "child" || r.FamilyMember != "baby" {
		t.Fatalf("правка полей: %+v", r)
	}
	e.expect("холодильник больше предела", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Тефтели", "fridge_days": 31}}), 400)
	// Старое приложение меняет «Для кого» (family_member) — новое поле идёт следом; тот же family_member — не трогает.
	e.expect("старое «для всех»", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Тефтели", "servings": 1, "is_active": true, "family_member": "all"}}), 200)
	if r := recipe(id); r.Audience != "family" {
		t.Fatalf("старое приложение сменило «для кого», audience не пошёл следом: %+v", r)
	}
	e.expect("старое «малыш»", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Тефтели", "servings": 1, "is_active": true, "family_member": "baby"}}), 200)
	e.expect("старое без смены", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Тефтели", "servings": 1, "is_active": true, "family_member": "baby"}}), 200)
	if r := recipe(id); r.Audience != "child" {
		t.Fatalf("«малыш» из старого приложения: %+v", r)
	}

	// Помощница правит текст, но не поля автоплана (они решают, что попадёт в меню).
	h := e.member(o, "helper", "plan")
	e.expect("помощница", e.do(req{method: "PUT", path: path, token: h.Token, org: h.Org,
		body: map[string]any{"name": "Тефтели", "servings": 1, "make_ahead": false, "audience": "family"}}), 200)
	if r := recipe(id); !r.MakeAhead || r.Audience != "child" {
		t.Fatalf("помощница поменяла поля автоплана: %+v", r)
	}

	// Claude: правка, карточка, поиск с фильтрами.
	access, _ := e.connect(o, o.Org)
	if txt, isErr := e.tool(access, "update_recipe", map[string]any{"id": uint(id), "active_min": 25, "freezer_months": 3,
		"audience": "family"}); isErr {
		t.Fatalf("update_recipe: %s", txt)
	}
	if r := recipe(id); *r.ActiveMin != 25 || !r.FreezerOK || *r.FreezerMonths != 3 || r.Audience != "family" {
		t.Fatalf("поля после update_recipe: %+v", r)
	}
	if txt, isErr := e.tool(access, "update_recipe", map[string]any{"id": uint(id), "audience": "teen"}); !isErr {
		t.Fatalf("неизвестная аудитория прошла: %s", txt)
	}
	txt, _ := e.tool(access, "get_recipe", map[string]any{"id": uint(id)})
	var got map[string]any
	_ = json.Unmarshal([]byte(txt), &got)
	if got["active_min"] != 25.0 || got["make_ahead"] != true || got["fridge_days"] != 3.0 || got["freezer_ok"] != true ||
		got["freezer_months"] != 3.0 || got["kid_ok"] != true || got["audience"] != "family" {
		t.Fatalf("get_recipe: %s", txt)
	}
	txt, _ = e.tool(access, "get_recipe", map[string]any{"id": uint(plainID)})
	if !strings.Contains(txt, `"active_min": null`) {
		t.Fatalf("неизвестное активное время — null: %s", txt)
	}
	// update_recipes: пачкой, всё или ничего.
	if txt, isErr := e.tool(access, "update_recipes", map[string]any{"recipes": []map[string]any{
		{"id": uint(plainID), "make_ahead": true, "kid_ok": true},
		{"id": uint(id), "fridge_days": 99}}}); !isErr || recipe(plainID).MakeAhead {
		t.Fatalf("пачка с ошибкой должна ничего не менять: %s", txt)
	}
	if txt, isErr := e.tool(access, "update_recipes", map[string]any{"recipes": []map[string]any{
		{"id": uint(plainID), "make_ahead": true, "kid_ok": true}}}); isErr || !recipe(plainID).MakeAhead || !recipe(plainID).KidOK {
		t.Fatalf("update_recipes: %s", txt)
	}

	names := func(args map[string]any) string {
		t.Helper()
		txt, isErr := e.tool(access, "find_recipes", args)
		if isErr {
			t.Fatalf("find_recipes %v: %s", args, txt)
		}
		var list []map[string]any
		_ = json.Unmarshal([]byte(txt), &list)
		var out []string
		for _, x := range list {
			out = append(out, x["name"].(string))
		}
		sort.Strings(out) // порядок имён зависит от сортировки базы
		return strings.Join(out, ",")
	}
	// Тефтели: активно 25. Каша: неизвестно → пессимистично подготовка + готовка = 15.
	if got := names(map[string]any{"max_active_min": 20}); got != "Каша" {
		t.Fatalf("max_active_min 20: %q", got)
	}
	if got := names(map[string]any{"max_active_min": 10}); got != "" {
		t.Fatalf("max_active_min 10 (неизвестное считается как подготовка + готовка): %q", got)
	}
	if got := names(map[string]any{"freezer_ok": true}); got != "Суп-пюре,Тефтели" {
		t.Fatalf("freezer_ok: %q", got)
	}
	if got := names(map[string]any{"make_ahead": true, "kid_ok": true}); got != "Каша,Тефтели" {
		t.Fatalf("make_ahead+kid_ok: %q", got)
	}
	if got := names(map[string]any{"audience": "child"}); got != "" {
		t.Fatalf("audience child: %q", got)
	}
	if txt, isErr := e.tool(access, "find_recipes", map[string]any{"audience": "teen"}); !isErr {
		t.Fatalf("неизвестная аудитория в поиске: %s", txt)
	}
	if txt, _ := e.tool(access, "find_recipes", map[string]any{"query": "тефтели"}); !strings.Contains(txt, `"active_min": 25`) ||
		!strings.Contains(txt, `"audience": "family"`) {
		t.Fatalf("поля в поиске: %s", txt)
	}

	// Загрузка списком: метки, предупреждение о выброшенном разделе, замена дубля без меток поля не трогает.
	text := "## Пюре из тыквы\nАктивно: 10 мин · Можно впрок: да\nХолодильник: 2 дня · Морозилка: 3 мес\n" +
		"Малышу можно: нет · Для кого: малыш\nИнгредиенты:\nТыква — 100 г\nКак готовить:\n1. Сварить.\n\n" +
		"### For the toddler\nServe warm.\n"
	txt, isErr := e.tool(access, "preview_recipe_import", map[string]any{"text": text})
	if isErr || !strings.Contains(txt, `"active_min": 10`) || !strings.Contains(txt, `"audience": "child"`) ||
		!strings.Contains(txt, `"code": "dropped_section"`) || !strings.Contains(txt, `"value": "For the toddler"`) {
		t.Fatalf("предпросмотр: %s", txt)
	}
	if txt, isErr := e.tool(access, "import_recipes", map[string]any{"text": text}); isErr {
		t.Fatalf("загрузка: %s", txt)
	}
	var puree models.Recipe
	e.db.Where("organization_id = ? AND name = ?", o.Org, "Пюре из тыквы").First(&puree)
	if puree.ActiveMin == nil || *puree.ActiveMin != 10 || !puree.MakeAhead || *puree.FridgeDays != 2 || !puree.FreezerOK ||
		*puree.FreezerMonths != 3 || puree.KidOK || puree.Audience != "child" {
		t.Fatalf("поля из загрузки: %+v", puree)
	}
	again := "## Пюре из тыквы\nИнгредиенты:\nТыква — 120 г\n"
	if txt, isErr := e.tool(access, "import_recipes", map[string]any{"text": again,
		"decisions": []map[string]any{{"index": 1, "action": "replace"}}}); isErr {
		t.Fatalf("замена: %s", txt)
	}
	e.db.First(&puree, puree.ID)
	if puree.ActiveMin == nil || !puree.MakeAhead || puree.Audience != "child" || *puree.FreezerMonths != 3 {
		t.Fatalf("замена без меток стёрла поля: %+v", puree)
	}
	withLabel := "## Пюре из тыквы\nДля кого: для всех · Активно: 0\nИнгредиенты:\nТыква — 120 г\n"
	if txt, isErr := e.tool(access, "import_recipes", map[string]any{"text": withLabel,
		"decisions": []map[string]any{{"index": 1, "action": "replace"}}}); isErr {
		t.Fatalf("замена с метками: %s", txt)
	}
	e.db.First(&puree, puree.ID)
	if puree.Audience != "family" || puree.ActiveMin != nil {
		t.Fatalf("замена с метками: %+v", puree)
	}
}
