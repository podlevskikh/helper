package recipeimport

import (
	"strings"
	"testing"
)

// WP-14: метки автоплана (PRD 9.1) — активное время, впрок, холодильник, морозилка, «малышу можно», «для кого».
func TestParsePlanLabels(t *testing.T) {
	text := `## Lentil meatballs
Type: Dinner
Prep: 15 min · Cooking: 25 min
Active: 20 min · Make ahead: yes
Fridge: 3 days · Freezer: 2 months
Kid ok: yes · Audience: family

Ingredients:
Red lentils — 60 g

How to cook:
1. Cook.
Active: stir every 5 min.
`
	it := Parse(text)[0]
	if !it.OK() {
		t.Fatalf("ошибки: %+v", it.Errors)
	}
	if it.ActiveMin == nil || *it.ActiveMin != 20 || it.MakeAhead == nil || !*it.MakeAhead ||
		it.FridgeDays == nil || *it.FridgeDays != 3 || it.FreezerOK == nil || !*it.FreezerOK ||
		it.FreezerMonths == nil || *it.FreezerMonths != 2 || it.KidOK == nil || !*it.KidOK ||
		it.Audience == nil || *it.Audience != AudienceFamily {
		t.Fatalf("поля: %+v", it.Plan)
	}
	if it.Description != "" {
		t.Fatalf("метки попали в описание: %q", it.Description)
	}
	if !strings.Contains(it.Instructions, "Active: stir every 5 min.") {
		t.Fatalf("«Active:» в шагах — это шаг, а не метка: %q", it.Instructions)
	}
}

func TestParsePlanLabelsRussian(t *testing.T) {
	text := `## Пюре из тыквы
Активно: 10 мин
Можно впрок: нет
Холодильник: 2 дня
Морозилка: нет
Малышу можно: нет
Для кого: малыш
Ингредиенты:
Тыква — 100 г
`
	it := Parse(text)[0]
	if !it.OK() {
		t.Fatalf("ошибки: %+v", it.Errors)
	}
	if *it.ActiveMin != 10 || *it.MakeAhead || *it.FridgeDays != 2 || *it.FreezerOK || it.FreezerMonths != nil ||
		*it.KidOK || *it.Audience != AudienceChild {
		t.Fatalf("поля: %+v", it.Plan)
	}
}

// Без меток поля пустые (nil): замена дубля не стирает то, что было.
func TestParsePlanLabelsAbsent(t *testing.T) {
	it := Parse("## Soup\nIngredients:\nCarrot — 1 pc\n")[0]
	if it.ActiveMin != nil || it.MakeAhead != nil || it.FridgeDays != nil || it.FreezerOK != nil ||
		it.FreezerMonths != nil || it.KidOK != nil || it.Audience != nil {
		t.Fatalf("без меток поля должны быть пустыми: %+v", it.Plan)
	}
}

func TestParsePlanValues(t *testing.T) {
	cases := []struct {
		line   string
		check  func(it Item) bool
		unread string // поле, значение которого не поняли: строка в описании и предупреждение
	}{
		{"Freezer: yes", func(it Item) bool { return *it.FreezerOK && it.FreezerMonths == nil }, ""},
		{"Freezer: 3 мес", func(it Item) bool { return *it.FreezerOK && *it.FreezerMonths == 3 }, ""},
		{"Freezer: 6 weeks", func(it Item) bool { return *it.FreezerOK && *it.FreezerMonths == 1 }, ""},
		{"Freezer: 2-3 months", func(it Item) bool { return *it.FreezerOK && *it.FreezerMonths == 2 }, ""},
		{"Freezer: 1 year", func(it Item) bool { return *it.FreezerOK && *it.FreezerMonths == 12 }, ""},
		{"Freezer: 1 month", func(it Item) bool { return *it.FreezerOK && *it.FreezerMonths == 1 }, ""},
		{"Freezer: no", func(it Item) bool { return !*it.FreezerOK && it.FreezerMonths == nil }, ""},
		{"Fridge: 4", func(it Item) bool { return *it.FridgeDays == 4 }, ""},
		{"Fridge: 3-4 days", func(it Item) bool { return *it.FridgeDays == 3 }, ""},
		{"Fridge: 1 week", func(it Item) bool { return *it.FridgeDays == 7 }, ""},
		{"Active: 1 h", func(it Item) bool { return *it.ActiveMin == 60 }, ""},
		{"Audience: child", func(it Item) bool { return *it.Audience == AudienceChild }, ""},
		{"Audience: Toddler", func(it Item) bool { return *it.Audience == AudienceChild }, ""},
		{"Для кого: для всех", func(it Item) bool { return *it.Audience == AudienceFamily }, ""},
		{"Для кого: для всей семьи", func(it Item) bool { return *it.Audience == AudienceFamily }, ""},
		{"Audience: grandma", nil, "audience"},
		{"Fridge: no", nil, "fridge"},
		{"Fridge: 40 days", nil, "fridge"},
		{"Freezer: 30 months", nil, "freezer"},
		{"Freezer: 2 days", nil, "freezer"},
		{"Freezer: maybe", nil, "freezer"},
		{"Freeze: portion and freeze flat", nil, "freezer"},
		{"Active: soon", nil, "active"},
		{"Active: 11 h", nil, "active"},
		{"Make ahead: prepare the sauce 2 days in advance.", nil, "make_ahead"},
		{"Малышу: без соли", nil, "kid_ok"},
	}
	for _, c := range cases {
		it := Parse("## Soup\n" + c.line + "\nIngredients:\nCarrot — 1 pc\n")[0]
		if !it.OK() {
			t.Errorf("%q: ошибки вместо предупреждения: %+v", c.line, it.Errors)
			continue
		}
		if c.unread != "" {
			var w *Issue
			for i := range it.Warnings {
				if it.Warnings[i].Code == WarnPlanValue {
					w = &it.Warnings[i]
				}
			}
			if w == nil || w.Field != c.unread || it.Description != c.line {
				t.Errorf("%q: ждали предупреждение %s и строку в описании, получили %+v, описание %q", c.line, c.unread, it.Warnings, it.Description)
			}
			continue
		}
		if !c.check(it) {
			t.Errorf("%q: %+v", c.line, it.Plan)
		}
	}
}

// Раздел после шагов («### For the toddler», «### Storage») не сохраняется: превью предупреждает, а не молчит.
func TestParseDroppedSection(t *testing.T) {
	text := `# Book chapter

## Fish cakes
Ingredients:
Cod fillet — 100 g
How to cook:
1. Mix and fry.

### For the toddler
Serve in strips.

### Storage
Fridge: 3 days

## Pea soup
Ingredients:
Peas — 80 g

## Chapter two
`
	items := Parse(text)
	if len(items) != 2 {
		t.Fatalf("рецептов: %d %+v", len(items), items)
	}
	var dropped []string
	for _, w := range items[0].Warnings {
		if w.Code == WarnDroppedSection {
			dropped = append(dropped, w.Value)
		}
	}
	if strings.Join(dropped, "|") != "For the toddler|Storage" {
		t.Fatalf("предупреждения о выброшенных разделах: %+v", items[0].Warnings)
	}
	if items[0].FridgeDays != nil {
		t.Fatalf("метка из выброшенного раздела попала в рецепт: %+v", items[0].Plan)
	}
	for _, w := range items[1].Warnings {
		if w.Code == WarnDroppedSection {
			t.Fatalf("пустой заголовок главы — не раздел рецепта: %+v", w)
		}
	}
}

// CSV: те же столбцы.
func TestCSVPlanColumns(t *testing.T) {
	data := "Name,Type,Ingredients,Active (min),Make ahead,Fridge,Freezer,Kid ok,Audience\n" +
		"Soup,Lunch,Carrot — 1 pc,15,yes,3 days,2 months,yes,child\n"
	rows, err := ParseCSV([]byte(data))
	if err != nil || len(rows) != 1 || !rows[0].OK {
		t.Fatalf("%v %+v", err, rows)
	}
	it := rows[0].Item
	if *it.ActiveMin != 15 || !*it.MakeAhead || *it.FridgeDays != 3 || !*it.FreezerOK || *it.FreezerMonths != 2 ||
		!*it.KidOK || *it.Audience != AudienceChild {
		t.Fatalf("поля CSV: %+v", it.Plan)
	}
}
