package menu

import (
	"reflect"
	"testing"
)

// SHOP-51: строка рецепта → чистое название для покупок и заметка (примеры из базы рецептов).
func TestShopName(t *testing.T) {
	for _, c := range []struct {
		in   string
		want Name
	}{
		{"scallions, thinly sliced", Name{Shop: "Scallions", Note: "thinly sliced"}},
		{"Scallions (green part)", Name{Shop: "Scallions", Note: "green part"}},
		{"aged Swiss or Gruyere", Name{Shop: "Aged Swiss", Note: "or Gruyere"}},
		{"chicken or beef stock", Name{Shop: "Chicken stock", Note: "or beef stock"}},
		{"fresh or frozen blueberries", Name{Shop: "Fresh blueberries", Note: "or frozen blueberries"}},
		{"black or kalamata olives, pitted", Name{Shop: "Black olives", Note: "pitted; or kalamata olives"}},
		{"honey or maple syrup", Name{Shop: "Honey", Note: "or maple syrup"}},
		{"Pecans/peanuts", Name{Shop: "Pecans", Note: "/ peanuts"}},
		{"Beef shin, lean", Name{Shop: "Beef shin", Note: "lean"}},
		{"Avocado, medium", Name{Shop: "Avocado", Note: "medium"}},
		{"Minced beef, 5% fat", Name{Shop: "Minced beef", Note: "5% fat"}},
		{"Chicken thighs, boneless and skinless", Name{Shop: "Chicken thighs", Note: "boneless and skinless"}},
		{"Unsweetened, unsalted sparkling water", Name{Shop: "Unsweetened, unsalted sparkling water"}},
		{"Butter for brushing", Name{Shop: "Butter", Note: "for brushing"}},
		{"Fish bones and trimmings for stock", Name{Shop: "Fish bones and trimmings", Note: "for stock"}},
		{"Berries for decoration", Name{Shop: "Berries", Note: "for decoration"}},
		{"Any granola for topping", Name{Shop: "Granola", Note: "for topping; Any"}},
		{"Vegetable oil for frying and Parmesan", Name{Shop: "Vegetable oil for frying and Parmesan"}},
		{"Мука для обвалки", Name{Shop: "Мука", Note: "для обвалки"}},
		{"Соус для пиццы", Name{Shop: "Соус для пиццы"}},
		{"Говядина, постная", Name{Shop: "Говядина", Note: "постная"}},
		{"zest of 1/2 lemon", Name{Shop: "Zest of 1/2 lemon"}},
		{"hot-smoked chiken (thing or breast)", Name{Shop: "Hot-smoked chiken", Note: "thing or breast"}},
		{"capers (optional)", Name{Shop: "Capers", Note: "optional", Optional: true}},
		{"chili flakes optional", Name{Shop: "Chili flakes", Note: "optional", Optional: true}},
		{"(400 g) chickpeas, drained", Name{Shop: "Chickpeas", Note: "400 g; drained"}},
		{"large eggs", Name{Shop: "Eggs", Note: "large"}},
		{"almonds, hazelnuts, pecans, or nuts of choice", Name{Shop: "Almonds", Note: "hazelnuts, pecans, or nuts of choice"}},
		{"Говядина (лопатка, шея)", Name{Shop: "Говядина", Note: "лопатка, шея"}},
		{"Морковь, натёртая", Name{Shop: "Морковь", Note: "натёртая"}},
		{"Свежий или замороженный шпинат", Name{Shop: "Свежий шпинат", Note: "или замороженный шпинат"}},
		{"Соль, перец", Name{Shop: "Соль, перец"}},
		{"Молоко 2,5 % жирности", Name{Shop: "Молоко 2,5 % жирности"}},
		{"(optional)", Name{Note: "optional", Optional: true}},
	} {
		if got := ShopName(c.in); got != c.want {
			t.Errorf("ShopName(%q) = %+v, ждали %+v", c.in, got, c.want)
		}
	}
}

// SHOP-51: единственное и множественное число, нарезка и варианты — один ключ; разные продукты — разные.
func TestKeyMergesForms(t *testing.T) {
	for _, g := range [][]string{
		{"Scallions", "scallion", "scallions, thinly sliced", "Scallions (green part)", "Large scallions"},
		{"Tomatoes", "tomato", "Tomato, diced"},
		{"Berries", "berry"},
		{"Cookies", "cookie"},
		{"Molasses", "molasses"},
		{"Peaches", "peach"},
		{"Eggs", "Egg", "large eggs"},
		{"Помидоры", "Помидор"},
		{"Яйца", "Яйцо"},
		{"Куриное бедро", "Куриные бедра"},
		{"Aged Swiss or Gruyere", "aged Swiss"},
	} {
		for _, n := range g[1:] {
			if Key(n) != Key(g[0]) {
				t.Errorf("Key(%q)=%q, Key(%q)=%q — ждали одно", n, Key(n), g[0], Key(g[0]))
			}
		}
	}
	for _, p := range [][2]string{{"Сливки", "Сливы"}, {"Swiss", "Swiss chard"}, {"Hummus", "Humus"}, {"Peas", "Pears"}} {
		if Key(p[0]) == Key(p[1]) {
			t.Errorf("%q и %q — разные продукты, ключ %q", p[0], p[1], Key(p[0]))
		}
	}
	// Ключ от ключа — тот же: им сравнивают и сохранённые названия, и слова словарей.
	for _, n := range []string{"Tomatoes", "Какао", "Berries", "Помидоры черри", "Glasses", "Сливки 10%"} {
		if k := Key(n); Key(k) != k {
			t.Errorf("Key(Key(%q)) = %q, а Key = %q", n, Key(k), k)
		}
	}
}

// SHOP-52: подзаголовки и пояснения — не продукты; «;» и «each» — несколько продуктов; «1 large onion, diced» — один.
func TestParseHeadersAndLists(t *testing.T) {
	for _, h := range []string{"Marinade:", "To serve:", "- For the sauté (vegetable base):", "(optional)", "(or 150 g beef + 150 g pork)", "Для соуса:", "Optional"} {
		if !IsHeader(h) {
			t.Errorf("%q — подзаголовок", h)
		}
	}
	for _, l := range []string{"Мука: 100 г", "Salt", "Step 1: 200 g flour"} {
		if IsHeader(l) {
			t.Errorf("%q — продукт", l)
		}
	}
	names := func(text string) []string {
		out := []string{}
		for _, in := range Parse(text) {
			out = append(out, ShopName(in.Name).Shop+"|"+in.Raw)
		}
		return out
	}
	for text, want := range map[string][]string{
		"Marinade:\n- 2 tbsp soy sauce\n\nTo serve:\n- 2 scallions, thinly sliced\n(optional)": {"Soy sauce|2 tbsp", "Scallions|2"},
		"2 medium carrots; 4 cups whole milk or plant-based milk; 1 tsp each coriander, cumin and turmeric": {
			"Carrots|2", "Whole milk|4 cups", "Coriander|1 tsp", "Cumin|1 tsp", "Turmeric|1 tsp"},
		"- 1 carrot, 1 celery stalk, 6 radishes, cut into sticks": {"Carrot|1", "Celery stalk|1", "Radishes|6"},
		"1 large onion, diced":                            {"Onion|1"},
		"Молоко - 2 стакана, Банан - 1 шт":                {"Молоко|2 стакана", "Банан|1 шт"},
		"Fresh thyme sprig (optional — honey) — 1":        {"Fresh thyme sprig|1"},
		"1 tablespoon lemon juice\n1 чайная ложка сахара": {"Lemon juice|1 tablespoon", "Сахара|1 чайная ложка"},
	} {
		if got := names(text); !reflect.DeepEqual(got, want) {
			t.Errorf("Parse(%q) = %v, ждали %v", text, got, want)
		}
	}
}

// Словарь отделов — по началу слова без стемминга: «кури» (курица) не ловит «куркуму» и «курагу».
func TestCategoryNotOverStemmed(t *testing.T) {
	for _, n := range []string{"Куркума", "Курага", "Миндаль"} {
		if c := Category(n); c == "meat" {
			t.Errorf("%s — не мясо", n)
		}
	}
	for _, n := range []string{"Курица (бёдра)", "Куриные бедра", "Индейка"} {
		if c := Category(n); c != "meat" {
			t.Errorf("%s — мясо, а %q", n, c)
		}
	}
}
