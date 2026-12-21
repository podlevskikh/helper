package recipeimport

import (
	"fmt"
	"strings"
	"testing"
)

// home — дом с рецептами: каждая строка — ингредиенты одного рецепта через «|».
func home(recipes ...string) *HomeProducts {
	h := NewHomeProducts()
	for _, r := range recipes {
		h.AddRecipe(strings.ReplaceAll(r, "|", "\n"))
	}
	return h
}

// checked — предупреждения similar_product и not_english к рецепту с этими ингредиентами.
func checked(h *HomeProducts, ings ...string) []Issue {
	it := Item{Ingredients: strings.Join(ings, "\n")}
	h.Check(&it)
	return it.Warnings
}

func similarText(ws []Issue) string {
	var out []string
	for _, w := range ws {
		switch w.Code {
		case WarnSimilar:
			out = append(out, fmt.Sprintf("%s→%s(%d)", w.Value, w.Product, w.Recipes))
		case WarnNotEnglish:
			out = append(out, "not_english:"+strings.Join(w.Names, ","))
		}
	}
	return strings.Join(out, "; ")
}

// RIMP-20: пары из списка покупок 21.12 — в доме продукт уже есть под другим названием, предлагаем самое частое.
func TestSimilarProductPairs(t *testing.T) {
	h := home(
		"Salmon fillet — 150 g|Lemon — 1 pc|Chicken breast fillet — 120 g",
		"Salmon fillet — 140 g|Wholegrain bread — 2 slices",
		"salmon fillet — 130 g|Buckwheat — 60 g|Lemon — ½ pc",
		"Chicken breast fillet (skinless) — 150 g|Ginger — 10 g|Mint — 5 g|Spinach — 50 g|Canned tomatoes — 400 g",
		"Lactose-free Greek yogurt — 150 g|Greek yogurt — 100 g|Milk — 200 ml|Potato — 200 g|Dried basil — 1 tsp|Ground ginger — 1 tsp",
	)
	for in, want := range map[string]string{
		"Salmon — 150 g":                  "Salmon→Salmon fillet(3)", // «Salmon fillet» чаще, чем «salmon fillet»
		"Chicken breast — 150 g":          "Chicken breast→Chicken breast fillet(2)",
		"Whole-grain bread — 2 slices":    "Whole-grain bread→Wholegrain bread(1)",
		"Buckwheat groats — 60 g":         "Buckwheat groats→Buckwheat(1)",
		"Fresh ginger — 10 g":             "Fresh ginger→Ginger(1)",
		"Mint leaves — 5 g":               "Mint leaves→Mint(1)",
		"Baby spinach — 50 g":             "Baby spinach→Spinach(1)",
		"Canned chopped tomatoes — 400 g": "Canned chopped tomatoes→Canned tomatoes(1)",
		// Уже есть в доме (тот же ключ) — не предупреждаем.
		"Salmon fillets — 150 g": "",
		"Lemon — 1 pc":           "",
		// Не похожие: другой продукт.
		"Lemon juice — 20 ml":   "", // форма продукта после общего начала
		"Coconut milk — 200 ml": "", // слово перед общим
		"Sweet potato — 200 g":  "",
		"Smoked salmon — 50 g":  "",
		"Blueberries — 50 g":    "",
		"Cinnamon — 1 tsp":      "", // «обычно есть дома» в список не попадает
		"Basil — 10 g":          "", // в доме только Dried basil — «обычно есть дома», свежему не предлагаем
		"Ginger root — 10 g":    "Ginger root→Ginger(1)",
	} {
		if got := similarText(checked(h, in)); got != want {
			t.Errorf("%s: %q, ждали %q", in, got, want)
		}
	}
}

// RIMP-21: слова диеты (lactose-free, gluten-free, sugar-free) — разные покупки, одним продуктом не подсказываем.
func TestSimilarProductDietWords(t *testing.T) {
	plain := home("Greek yogurt — 150 g|Pasta — 80 g|Syrup — 10 ml|Milk — 200 ml")
	for _, in := range []string{
		"Lactose-free Greek yogurt — 150 g", "Lactose free greek yogurt — 150 g", "Gluten-free pasta — 80 g",
		"Sugar-free syrup — 10 ml", "Lactose-free milk — 200 ml",
	} {
		if got := similarText(checked(plain, in)); got != "" {
			t.Errorf("%s: %q, ждали без подсказки", in, got)
		}
	}
	free := home("Lactose-free Greek yogurt — 150 g|Lactose-free milk — 200 ml")
	for _, in := range []string{"Greek yogurt — 150 g", "Milk — 200 ml", "Greek yogurt (plain) — 100 g"} {
		if got := similarText(checked(free, in)); got != "" {
			t.Errorf("%s: %q, ждали без подсказки", in, got)
		}
	}
	// Оба без лактозы — обычные правила.
	if got := similarText(checked(free, "Lactose-free Greek yogurt (plain) — 100 g", "Lactose-free milk — 1 l")); got != "" {
		t.Errorf("тот же продукт без лактозы: %q", got)
	}
	if got := similarText(checked(home("Lactose-free yogurt — 100 g"), "Lactose-free yogurt drink — 200 ml")); got != "Lactose-free yogurt drink→Lactose-free yogurt(1)" {
		t.Errorf("оба без лактозы, похожие: %q", got)
	}
}

// RIMP-22: «Лимон» в доме, где рецепты на английском, — not_english; в русском доме — нет.
func TestNotEnglish(t *testing.T) {
	en := home("Lemon — 1 pc|Salmon fillet — 150 g", "Rice — 70 g", "Курица — 100 g")
	if got := similarText(checked(en, "Лимон — 1 шт", "Salmon fillet — 150 g", "Сливки — 50 мл", "Соль — по вкусу", "Вода — 1 л")); got != "not_english:Лимон,Сливки,Соль" {
		t.Errorf("английский дом: %q", got)
	}
	ru := home("Лимон — 1 шт", "Рис — 70 г", "Lemon — 1 pc")
	if got := similarText(checked(ru, "Лимон — 1 шт", "Сливки — 50 мл")); got != "" {
		t.Errorf("русский дом: %q", got)
	}
	// Пустой дом — сравнивать не с чем.
	if got := similarText(checked(NewHomeProducts(), "Лимон — 1 шт", "Salmon — 100 g")); got != "" {
		t.Errorf("пустой дом: %q", got)
	}
	// Поровну — не «в основном латиницей».
	if got := similarText(checked(home("Rice — 70 g", "Рис — 70 г"), "Лимон — 1 шт")); got != "" {
		t.Errorf("поровну: %q", got)
	}
}

// Самый частый похожий: «Chicken» похож и на «Chicken breast», и на «Chicken thighs» — берём тот, что в большем числе рецептов.
func TestSimilarProductMostCommon(t *testing.T) {
	h := home("Chicken thighs — 150 g", "Chicken breast — 150 g", "Chicken breast — 120 g", "Chicken stock — 200 ml")
	if got := similarText(checked(h, "Chicken — 150 g")); got != "Chicken→Chicken breast(2)" {
		t.Errorf("самый частый: %q", got)
	}
}

func TestAlike(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"salmon", "salmon fillet", true},
		{"whole grain bread", "wholegrain bread", true},
		{"lemon", "lemon juice", false},
		{"milk", "coconut milk", false},
		{"salmon", "salmon", true},
		{"rice", "wild rice", false},
		{"egg", "egg yolk", true},
	} {
		if got := alike(strings.Fields(c.a), strings.Fields(c.b)); got != c.want {
			t.Errorf("alike(%q, %q) = %v", c.a, c.b, got)
		}
	}
}
