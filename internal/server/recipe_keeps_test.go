package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipeterms"
)

// TestRecipeKeeps — NEW-01 (PL-02…PL-04): keeps_days по классу блюда («примерно») при создании и правке; присланное
// человеком (приложение, MCP) — ручное, и оценка его больше не трогает; разовый шаг дополняет старые рецепты.
func TestRecipeKeeps(t *testing.T) {
	x := newMCPHome(t, "keeps", "kitchen")
	o := x.o
	recipe := func(id float64) models.Recipe {
		var r models.Recipe
		x.db.First(&r, uint(id))
		return r
	}
	keeps := func(r models.Recipe) int {
		if r.KeepsDays == nil {
			return -1
		}
		return *r.KeepsDays
	}
	create := func(body map[string]any) float64 {
		w := x.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org, body: body})
		x.expect("создать "+fmt.Sprint(body["name"]), w, 201)
		return x.json(w)["id"].(float64)
	}

	// PL-02: по классу; источник клиент не задаёт.
	soup := create(map[string]any{"name": "Борщ", "servings": 4, "keeps_source": "manual"})
	if r := recipe(soup); keeps(r) != 3 || r.KeepsSource != recipeterms.Estimated {
		t.Fatalf("борщ: %d %q", keeps(r), r.KeepsSource)
	}
	rice := create(map[string]any{"name": "Рис с овощами", "servings": 2})
	if r := recipe(rice); keeps(r) != 0 || r.KeepsSource != recipeterms.Estimated {
		t.Fatalf("рис: %d %q", keeps(r), r.KeepsSource)
	}
	// Прислали keeps_days при создании — ручное, 0 — значение, а не «неизвестно».
	cake := create(map[string]any{"name": "Котлеты рыбные", "servings": 2, "keeps_days": 1, "pieces_per_serving": 3})
	if r := recipe(cake); keeps(r) != 1 || r.KeepsSource != recipeterms.Manual || r.PiecesPerServing == nil || *r.PiecesPerServing != 3 {
		t.Fatalf("котлеты: %+v", r)
	}

	// PL-03: правка без keeps_days — оценка по новому названию; тот же keeps_days из формы — не ручное.
	path := fmt.Sprintf("/admin/api/recipes/%.0f", rice)
	x.expect("переименовать", x.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Рагу овощное", "servings": 2, "keeps_days": 0}}), 200)
	if r := recipe(rice); keeps(r) != 3 || r.KeepsSource != recipeterms.Estimated {
		t.Fatalf("рагу: %d %q", keeps(r), r.KeepsSource)
	}
	x.expect("поправить", x.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Рагу овощное", "servings": 2, "keeps_days": 1}}), 200)
	x.expect("ещё правка", x.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Суп-рагу", "servings": 2}}), 200)
	if r := recipe(rice); keeps(r) != 1 || r.KeepsSource != recipeterms.Manual {
		t.Fatalf("ручное перетёрто: %d %q", keeps(r), r.KeepsSource)
	}
	x.expect("вне пределов", x.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Суп-рагу", "keeps_days": 31}}), 400)
	// Помощница keeps_days не меняет (поля автоплана — у того, кто ведёт дом).
	x.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/recipes/%.0f", soup), token: x.h.Token, org: o.Org,
		body: map[string]any{"name": "Борщ", "servings": 4, "keeps_days": 0}})
	if r := recipe(soup); keeps(r) != 3 || r.KeepsSource != recipeterms.Estimated {
		t.Fatalf("помощница поменяла: %d %q", keeps(r), r.KeepsSource)
	}

	// PL-04: MCP видит и ставит keeps_days; поставленное — ручное.
	if g := x.ok("get_recipe", map[string]any{"id": soup}); g["keeps_days"] != 3.0 || g["keeps_source"] != "estimated" {
		t.Fatalf("get_recipe: %v", g)
	}
	if u := x.ok("update_recipe", map[string]any{"id": soup, "keeps_days": 1}); u["keeps_days"] != 1.0 || u["keeps_source"] != "manual" {
		t.Fatalf("update_recipe: %v", u)
	}

	// PL-02: разовый шаг — старые рецепты без keeps_days по классу; ручные не трогает.
	old := []models.Recipe{{OrganizationID: o.Org, Name: "Тефтели", Servings: 2}, {OrganizationID: o.Org, Name: "Паста карбонара", Servings: 2}}
	for i := range old {
		if err := x.db.Create(&old[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := recipeterms.FillKeeps(x.db); err != nil {
		t.Fatal(err)
	}
	if a, b := recipe(float64(old[0].ID)), recipe(float64(old[1].ID)); keeps(a) != 3 || keeps(b) != 0 || a.KeepsSource != recipeterms.Estimated {
		t.Fatalf("шаг: тефтели %d %q, паста %d", keeps(a), a.KeepsSource, keeps(b))
	}
	if r := recipe(rice); keeps(r) != 1 || r.KeepsSource != recipeterms.Manual {
		t.Fatalf("шаг тронул ручное: %d %q", keeps(r), r.KeepsSource)
	}
}
