package kitchen

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func ptr[T any](v T) *T { return &v }

// saved — сохранённая кухня: правка пустого листа.
func saved(t *testing.T, raw string) Kitchen {
	t.Helper()
	e, err := Equipment{}.Apply([]byte(raw))
	if err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return Kitchen{Filled: true, Equipment: e}
}

const k5 = `{"burners":1,"pans":{"24":0,"28":1,"32":0},"saute_pans":0,"pots":1,"max_pot_l":5,"oven":true,"trays":1,
	"deep_dishes":0,"round_dishes":0,"loaf_dishes":0,"muffin_cups":0,"items":["meat_grinder","scale"]}`

// with — кухня К5 с правкой.
func with(t *testing.T, raw string) Kitchen {
	t.Helper()
	e, err := saved(t, k5).Apply([]byte(raw))
	if err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return Kitchen{Filled: true, Equipment: e}
}

func wantField(t *testing.T, err error, code, field string) {
	t.Helper()
	var fe *FieldError
	if !errors.As(err, &fe) || fe.Code != code || fe.Field != field {
		t.Errorf("error %v, want %s at %q", err, code, field)
	}
}

func js(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

// KIT-02: «не знаем» и «нет» (03-тесты.md, 4.4).
func TestKitchenHas(t *testing.T) {
	waffle := Needs{{WaffleMaker}}
	either := Needs{{HandBlender, FoodProcessor}}
	any3 := Needs{{HandBlender, Blender, FoodProcessor}}
	dish := Needs{{DeepDish, RoundDish}}
	empty := Kitchen{}
	bought := Kitchen{Equipment: saved(t, `{"pots":2,"max_pot_l":8}`).Equipment}
	for _, c := range []struct {
		name  string
		k     Kitchen
		needs Needs
		want  Needs
	}{
		{"К0", empty, waffle, Needs{}},
		{"К5", saved(t, k5), waffle, waffle},
		{"КП", with(t, `{"items":[]}`), waffle, Needs{}},
		{"чипы сняты", with(t, `{"items":null}`), waffle, Needs{}},
		{"другая группа", saved(t, `{"items":["whisk"]}`), waffle, Needs{}},
		{"та же группа", saved(t, `{"items":["whisk"]}`), Needs{{Steamer}}, Needs{{Steamer}}},
		{"замена есть", saved(t, `{"items":["food_processor"]}`), either, Needs{}},
		{"обычный — не погружной", saved(t, `{"items":["blender"]}`), Needs{{HandBlender}}, Needs{{HandBlender}}},
		{"любой блендер", saved(t, `{"items":["blender"]}`), any3, Needs{}},
		{"духовка: не знаем", with(t, `{"oven":null}`), Needs{{Oven}}, Needs{}},
		{"духовка: нет", with(t, `{"oven":false}`), Needs{{Oven}}, Needs{{Oven}}},
		{"духовка: да", with(t, `{"oven":true}`), Needs{{Oven}}, Needs{}},
		{"одну форму не знаем", saved(t, `{"deep_dishes":0,"round_dishes":null}`), dish, Needs{}},
		{"обеих форм нет", saved(t, `{"deep_dishes":0,"round_dishes":0}`), dish, dish},
		{"не проверен", saved(t, k5), nil, Needs{}},
		{"ничего особенного", saved(t, k5), Needs{}, Needs{}},
		{"две группы по порядку", saved(t, k5), Needs{{WaffleMaker}, {MeatGrinder}, {HandBlender, FoodProcessor}},
			Needs{{WaffleMaker}, {HandBlender, FoodProcessor}}},
		{"купили кастрюлю до листа", bought, waffle, Needs{}},
	} {
		got := c.k.Missing(c.needs)
		if js(got) != js(c.want) {
			t.Errorf("%s: missing %s, want %s", c.name, js(got), js(c.want))
		}
		if c.k.Cookable(c.needs) != (len(c.want) == 0) {
			t.Errorf("%s: cookable %v", c.name, c.k.Cookable(c.needs))
		}
	}
	for raw, want := range map[string]Tri{`{"pans":{"24":0,"28":0,"32":0}}`: No, `{"pans":{"24":0}}`: Unknown,
		`{"pans":{"32":1}}`: Yes} {
		if got := saved(t, raw).Has(Pan); got != want {
			t.Errorf("pan at %s: %v", raw, got)
		}
	}
	for _, code := range Codes() {
		if empty.Has(code) != Unknown || !Known(code) {
			t.Errorf("%s: empty kitchen must not know", code)
		}
	}
	if len(Codes()) != 27 {
		t.Errorf("%d codes", len(Codes()))
	}
	if empty.HasVacuum() || !(Kitchen{Equipment: Equipment{VacuumSealer: ptr(true)}}).HasVacuum() {
		t.Error("vacuum must not depend on the saved sheet")
	}
}

func TestEquipmentApply(t *testing.T) {
	was := saved(t, k5).Equipment
	before := js(was)
	got, err := was.Apply([]byte(`{"pots":3,"max_pot_l":5.5,"oven":null,"pans":{"32":1,"28":null},"items":["whisk","whisk"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if *got.Pots != 3 || *got.MaxPotL != 5500 || got.Oven != nil || *got.Trays != 1 || *got.Pans.S24 != 0 ||
		got.Pans.S28 != nil || *got.Pans.S32 != 1 || !slices.Equal(got.Items, []string{"whisk"}) {
		t.Errorf("patched: %s", js(got))
	}
	if js(was) != before {
		t.Errorf("the original changed: %s", js(was))
	}
	if got, err = was.Apply([]byte(`{"pans":null,"items":null}`)); err != nil || got.Pans != (Pans{}) || got.Items != nil {
		t.Errorf("null must clear: %s, %v", js(got), err)
	}
	if got, err = was.Apply([]byte(`{}`)); err != nil || js(got) != before {
		t.Errorf("nothing sent: %s, %v", js(got), err)
	}
	for raw, field := range map[string]string{
		`[]`: "", `null`: "", `{"burners":9}`: "burners", `{"pots":-1}`: "pots", `{"pots":10}`: "pots",
		`{"pots":"2"}`: "pots", `{"pots":1.5}`: "pots", `{"max_pot_l":5.3}`: "max_pot_l", `{"max_pot_l":0.5}`: "max_pot_l",
		`{"max_pot_l":50.5}`: "max_pot_l", `{"pans":{"26":1}}`: "pans.26", `{"pans":{"24":10}}`: "pans.24", `{"pans":3}`: "pans",
		`{"muffin_cups":97}`: "muffin_cups", `{"freezer_capacity":201}`: "freezer_capacity", `{"wok":1}`: "wok",
		`{"items":["oven"]}`: "items", `{"items":["spoon"]}`: "items", `{"oven":1}`: "oven",
	} {
		got, err := was.Apply([]byte(raw))
		wantField(t, err, BadEquipment, field)
		if js(got) != before {
			t.Errorf("%s: a refused patch changed the kitchen", raw)
		}
	}
	// Туда и обратно через базу: null остаётся null, пустой список — пустым.
	for _, raw := range []string{`{}`, k5, `{"items":[]}`} {
		e := saved(t, raw).Equipment
		v, err := e.Value()
		var back Equipment
		if err != nil || back.Scan(v) != nil || !reflect.DeepEqual(back, e) {
			t.Errorf("round trip of %s: %s", raw, js(back))
		}
	}
}

func TestParseNeeds(t *testing.T) {
	for raw, want := range map[string]string{
		`null`: `null`, `[]`: `[]`,
		`[["waffle_maker"],["hand_blender","food_processor"]]`:                   `[["waffle_maker"],["hand_blender","food_processor"]]`,
		`[["oven","oven"],["mixer","whisk"],["whisk","mixer"],["oven"],["pot"]]`: `[["oven"],["mixer","whisk"],["pot"]]`,
	} {
		n, err := ParseNeeds([]byte(raw))
		if err != nil || js(n) != want {
			t.Errorf("%s: %s, %v", raw, js(n), err)
		}
		v, _ := n.Value()
		var back Needs
		if (v == nil) != (n == nil) || back.Scan(v) != nil || (back == nil) != (n == nil) || js(back) != want {
			t.Errorf("%s: stored as %v, read as %s", raw, v, js(back))
		}
	}
	thirteen := Needs{}
	for _, c := range Codes()[:13] {
		thirteen = append(thirteen, []string{c})
	}
	for raw, field := range map[string]string{
		`[[]]`: "needs[0]", `[["oven"],["spoon"]]`: "needs[1]", js(thirteen): "needs", js(Needs{Codes()[:7]}): "needs[0]",
		`["oven"]`: "needs", `{}`: "needs",
	} {
		_, err := ParseNeeds([]byte(raw))
		wantField(t, err, BadNeeds, field)
	}
	if _, err := thirteen[:12].Clean(); err != nil {
		t.Errorf("12 groups: %v", err)
	}
	if _, err := (Needs{Codes()[:6]}).Clean(); err != nil {
		t.Errorf("6 items: %v", err)
	}
}

const fullBatch = `{"v":1,"kind":"base","default":12,"min":8,"max":12,"pack_servings":2,` +
	`"vessels":[{"code":"pot","count":1,"l_per_serving":0.45,"swap":"два сотейника"},{"code":"tray","count":2,"g_per_serving":150},` +
	`{"code":"loaf_dish","servings_per_form":6.5},{"code":"muffin_pan","pieces_per_serving":2}],` +
	`"prep_min":25,"cook_min":80,"total_min":147,"active_min":70,"cooling_min":42,"weight_g":[4500,5000],"pack_g":[750,830],` +
	`"pieces_per_pack":6,"packing":{"weigh":"a","cool":"b","pack":"c","store":"d","vacuum":"e"},"label_note":"без соли",` +
	`"reheat":"Грейте.","sources":{"active_min":"курс"}}`

// P15-AC1: каждое поле читается и пишется без потерь, пустое остаётся пустым.
func TestParseBatch(t *testing.T) {
	for _, raw := range []string{fullBatch, `{"v":1,"kind":"ready","default":8}`, `{"v":1,"kind":"ready","default":8,"vessels":[]}`,
		`{"v":1,"kind":"semi","default":0.5,"active_min":0}`} {
		b, err := ParseBatch([]byte(raw))
		if err != nil || js(b) != raw {
			t.Errorf("in  %s\nout %s, %v", raw, js(b), err)
			continue
		}
		v, _ := b.Value()
		var back Batch
		if back.Scan(v) != nil || !reflect.DeepEqual(&back, b) {
			t.Errorf("stored and read: %s", js(back))
		}
	}
	if b, err := ParseBatch([]byte(`null`)); b != nil || err != nil {
		t.Errorf("null: %v, %v", b, err)
	}
	if b, err := ParseBatch([]byte(`{"kind":"base","default":4,"pieces_per_pack":null,"vessels":null}`)); err != nil ||
		js(b) != `{"v":1,"kind":"base","default":4}` {
		t.Errorf("nulls are absent fields: %s, %v", js(b), err)
	}
	long := strings.Repeat("я", 301)
	base := `{"kind":"base","default":12,`
	for raw, field := range map[string]string{
		`[]`: "", `{"default":4}`: "kind", `{"kind":"soup","default":4}`: "kind", `{"kind":"base"}`: "default",
		`{"kind":"base","default":2.3}`: "default", `{"kind":"base","default":48.5}`: "default",
		`{"kind":"base","default":25}`: "pack_servings", base + `"pack_servings":0.5}`: "pack_servings",
		base + `"pack_servings":13}`: "pack_servings", base + `"min":13}`: "min", base + `"max":11}`: "max",
		base + `"v":2}`: "v", base + `"size":1}`: "size", base + `"active_min":1441}`: "active_min",
		base + `"active_min":-1}`: "active_min", base + `"weight_g":[5,4]}`: "weight_g", base + `"weight_g":[5]}`: "weight_g",
		base + `"pack_g":[0,4]}`: "pack_g", base + `"packing":["a"]}`: "packing", base + `"packing":{"x":"a"}}`: "packing.x",
		base + `"packing":{"cool":"` + long + `"}}`: "packing.cool", base + `"label_note":"` + long + `"}`: "label_note",
		base + `"vessels":[{"code":"oven"}]}`:                                            "vessels[0].code",
		base + `"vessels":[{"code":"pot"},{}]}`:                                          "vessels[1].code",
		base + `"vessels":[{"code":"pot","g_per_serving":150}]}`:                         "vessels[0].g_per_serving",
		base + `"vessels":[{"code":"pot","l_per_serving":3.1}]}`:                         "vessels[0].l_per_serving",
		base + `"vessels":[{"code":"pan","g_per_serving":9}]}`:                           "vessels[0].g_per_serving",
		base + `"vessels":[{"code":"pot","count":10}]}`:                                  "vessels[0].count",
		base + `"vessels":[{"code":"pot","litres":1}]}`:                                  "vessels[0].litres",
		base + `"vessels":[` + strings.Repeat(`{"code":"pot"},`, 6) + `{"code":"pot"}]}`: "vessels",
	} {
		_, err := ParseBatch([]byte(raw))
		wantField(t, err, BadBatch, field)
	}
	sources := func(letter string) string {
		m := map[string]string{}
		for i := range 20 {
			m[fmt.Sprint(i)] = strings.Repeat(letter, 200)
		}
		return js(m)
	}
	if _, err := ParseBatch([]byte(base + `"sources":` + sources("a") + `}`)); err != nil {
		t.Errorf("20 sources: %v", err)
	}
	_, err := ParseBatch([]byte(base + `"sources":` + sources("я") + `}`)) // по полям можно, целиком больше 8 КБ
	wantField(t, err, BadBatch, "")

	var none *Batch
	if none.Pack() != 4 || none.ActiveFor(8) != nil {
		t.Error("no batch: 2 servings in a pack and no minutes")
	}
	for raw, want := range map[string]int{`{"kind":"base","default":12}`: 6, `{"kind":"base","default":9}`: 4, `{"kind":"base","default":1}`: 1} {
		if b, _ := ParseBatch([]byte(raw)); b.DefaultPacks() != want {
			t.Errorf("%s: %d packs", raw, b.DefaultPacks())
		}
	}
}

func TestParseMadeFrom(t *testing.T) {
	full := `{"base_recipe_id":905,"servings":1,"replaces":["Beef shoulder"],"active_min":15,"total_min":25,"steps":"1. Сварите.","reheat":"Грейте.","needs":[]}`
	for _, raw := range []string{full, `{"base_recipe_id":1,"servings":0.5,"replaces":["a"],"active_min":0,"steps":"s","needs":null}`} {
		m, err := ParseMadeFrom([]byte(raw))
		if err != nil || js(m) != raw {
			t.Errorf("in  %s\nout %s, %v", raw, js(m), err)
			continue
		}
		v, _ := m.Value()
		var back MadeFrom
		if back.Scan(v) != nil || !reflect.DeepEqual(&back, m) {
			t.Errorf("stored and read: %s", js(back))
		}
	}
	if m, err := ParseMadeFrom([]byte(`null`)); m != nil || err != nil {
		t.Errorf("null: %v, %v", m, err)
	}
	set := func(key string, v any) string {
		var m map[string]any
		_ = json.Unmarshal([]byte(full), &m)
		if v == nil {
			delete(m, key)
		} else {
			m[key] = v
		}
		return js(m)
	}
	for _, c := range []struct {
		key   string
		v     any
		field string
	}{
		{"base_recipe_id", nil, "base_recipe_id"}, {"base_recipe_id", 0, "base_recipe_id"}, {"servings", nil, "servings"},
		{"servings", 4.5, "servings"}, {"servings", 0.3, "servings"}, {"replaces", nil, "replaces"},
		{"replaces", []string{}, "replaces"}, {"replaces", []string{"a", " "}, "replaces[1]"}, {"active_min", nil, "active_min"},
		{"active_min", 601, "active_min"}, {"total_min", 601, "total_min"}, {"steps", nil, "steps"}, {"steps", " ", "steps"},
		{"steps", strings.Repeat("я", 4001), "steps"}, {"needs", [][]string{{"spoon"}}, "needs[0]"}, {"x", 1, "x"},
	} {
		_, err := ParseMadeFrom([]byte(set(c.key, c.v)))
		wantField(t, err, BadMadeFrom, c.field)
	}
}

// 03-тесты.md, 5.5 и С13.
func TestBatchMin(t *testing.T) {
	for _, c := range []struct {
		active      int
		batch       Halves // целых порций
		total, want int    // total — в половинках
	}{
		{70, 12, 1, 25}, {70, 12, 2, 30}, {70, 12, 4, 35}, {70, 12, 8, 40}, {70, 12, 16, 55}, {70, 12, 20, 65}, {70, 12, 24, 70},
		{70, 12, 32, 85}, {70, 12, 48, 115}, {105, 12, 16, 85}, {105, 12, 20, 95}, {105, 12, 24, 105}, {90, 12, 16, 70},
		{100, 8, 8, 70}, {80, 12, 16, 65}, {80, 12, 20, 70}, {25, 12, 16, 20}, {20, 8, 8, 15}, {20, 8, 16, 20}, {20, 8, 24, 25},
		{42, 12, 24, 42}, {12, 12, 24, 12}, {5, 12, 2, 5}, {1, 12, 2, 5}, {0, 12, 2, 0}, {0, 12, 24, 0},
	} {
		if got := BatchMin(c.active, Halves(c.total), 2*c.batch); got != c.want {
			t.Errorf("%d min per %d, cooking %v halves: %d, want %d", c.active, c.batch, c.total, got, c.want)
		}
	}
}

func TestWithPot(t *testing.T) {
	for _, tc := range []struct {
		name, was string
		filled    bool
		pots, max int
	}{
		{"1 и 5 л", `{"pots":1,"max_pot_l":5}`, true, 2, 8000},
		{"была больше", `{"pots":1,"max_pot_l":10}`, true, 2, 10000},
		{"кастрюль 0, помнили 10 л", `{"pots":0,"max_pot_l":10}`, true, 1, 8000},
		{"не больше девяти", `{"pots":9,"max_pot_l":5}`, true, 9, 8000},
		{"число сняли, литры есть", `{"max_pot_l":5}`, true, 2, 8000},
		{"о кастрюлях не ответили", `{"trays":1}`, true, 1, 8000},
		{"лист не сохраняли", `{}`, false, 2, 8000},
		{"не сохраняли, вторая покупка", `{"pots":2,"max_pot_l":6}`, false, 3, 8000},
	} {
		k := saved(t, tc.was)
		k.Filled = tc.filled
		before := k.ware()
		e := k.WithPot(8000)
		if *e.Pots != tc.pots || int(*e.MaxPotL) != tc.max {
			t.Errorf("%s: %d и %d мл, ждали %d и %d", tc.name, *e.Pots, *e.MaxPotL, tc.pots, tc.max)
		}
		if k.ware() != before {
			t.Errorf("%s: исходная кухня изменилась", tc.name)
		}
	}
}
