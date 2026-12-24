package kitchen

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// KIT-15 (P17-AC12): подсказка «Отметить, что нужно?» по названию и шагам.
func TestNeedsSuggest(t *testing.T) {
	const (
		blender = `[["blender","hand_blender","food_processor"]]`
		meat    = `[["meat_grinder","food_processor"]]`
		waffle  = `[["waffle_maker"]]`
		oven    = `[["oven"]]`
		form    = `[["oven"],["deep_dish","round_dish"]]`
	)
	for _, x := range []struct{ name, steps, want string }{
		{"Тыквенные вафли", "Тесто влить в вафельницу и печь 4 минуты.", waffle},
		{"Тыквенные вафли", "Печь до корочки.", waffle}, // вафли в названии — вафельница
		{"Мороженое", "Подать с вафлями, накрыть вафельным полотенцем.", `[]`},
		{"", "", `[]`},
		{"Рис с овощами", "Сварить рис. Нарезать овощи ножом.", `[]`},

		// Блендер: просто «блендер» — любое из трёх, точно названный — он сам.
		{"Суп", "Пробить суп блендером.", blender},
		{"Суп", "Пробейте погружным блендером до гладкости", `[["hand_blender"]]`},
		{"Soup", "Blend with a hand-held blender or in a food processor.", `[["hand_blender","food_processor"]]`},
		{"Soup", "Puree with an immersion blender. Or use a blender.", blender},
		{"Pesto", "Whizz in a food processor.", `[["food_processor"]]`},

		// Сырое мясо — мясорубка или комбайн, блендер не предлагаем.
		{"Котлеты", "Мясо пропустить через мясорубку.", meat},
		{"Котлеты", "Сырое филе индейки измельчить в блендере.", meat},
		{"Meatballs", "Grind the raw beef.", meat},
		{"Meatballs", "Pulse the turkey in a food processor, then shape.", meat},
		{"Pasta", "Fry the ground beef with onion.", `[]`},
		{"Паштет", "Отварную курицу измельчить в блендере.", blender},
		{"Curry", "Blend the sauce in a blender. Pour it over the chicken.", blender},
		{"Котлеты", "Филе прокрутить через мясорубку. Соус пробить блендером.",
			`[["meat_grinder","food_processor"],["blender","hand_blender","food_processor"]]`},
		{"Rub", "Use a coffee grinder for the spices.", `[]`},

		// Духовка: «запечь» — тоже, но не когда назван другой прибор и не «dutch oven», «baking soda».
		{"Рыба", "Запекать 20 минут при 180 °C.", oven},
		{"Bread", "Mix flour with baking soda and cook in a Dutch oven on the stove.", `[]`},
		{"Рыба", "Запечь в аэрогриле 12 минут.", `[["air_fryer"]]`},
		{"Рыба", "Готовить в аэрогриле или духовке.", `[["oven","air_fryer"]]`},
		{"Рёбра", "Мультиварка: 6 часов. Или духовка 160 °C.", `[["oven","slow_cooker"]]`},
		{"Мясо", "Запечатать пакет и убрать в холодильник.", `[]`},

		// Формы.
		{"Запеканка", "Выложить в форму и запечь.", form},
		{"Lasagna", "Layer in a baking dish.", form},
		{"Желе", "Залить в форму и охладить.", `[]`},
		{"Pie", "Line a springform tin, bake.", `[["oven"],["round_dish"]]`},
		{"Кекс", "Выпекать в форме для кекса.", `[["oven"],["loaf_dish"]]`},
		{"Маффины", "Разложить тесто в форму для маффинов, выпекать.", `[["oven"],["muffin_pan"]]`},
		{"Toast", "Toast the English muffins.", `[]`},

		{"Меренга", "Взбить белки миксером.", `[["mixer"]]`},
		{"Брокколи", "Готовить в пароварке 7 минут.", `[["steamer"]]`},

		// Остальные языки приложения.
		{"Гарбузові вафлі", "Випікати у вафельниці.", waffle},
		{"Суп", "Подрібнити занурювальним блендером.", `[["hand_blender"]]`},
		{"Пиріг", "Випікати в духовці у роз’ємній формі.", `[["oven"],["round_dish"]]`},
		{"Tortitas", "Triturar con la batidora de mano.", `[["hand_blender"]]`},
		{"Crema", "Pasar por la licuadora.", blender},
		{"Lasaña", "Poner en una fuente para horno y HORNEAR 30 min.", form},
		{"Hamburguesas", "Pasar la carne por la picadora de carne.", meat},
		{"Manok", "Ilagay sa oven nang 30 minuto.", oven},
		{"Sopas", "Gamitin ang blender.", blender},
		{"Wafel labu", "Panggang di cetakan wafel.", waffle},
		{"Ayam", "Masak di dalam oven.", oven},
		{"Bakso", "Giling daging dengan penggiling daging.", meat},
		{"Βάφλες", "Ψήστε στη βαφλιέρα.", waffle},
		{"Κοτόπουλο", "Ψήστε στον φούρνο.", oven},
		{"Σούπα", "Χτυπήστε με ραβδομπλέντερ.", `[["hand_blender"]]`},
		{"सुप", "ब्लेन्डरमा पिस्नुहोस्।", blender},
		{"केक", "ओभनमा पकाउनुहोस्।", oven},
		{"සුප්", "බ්ලෙන්ඩරයෙන් අඹරන්න.", blender},
		{"කේක්", "අවන් එකේ පුළුස්සන්න.", oven},
		{"دجاج", "يُخبز بالفرن ٣٠ دقيقة.", oven},
		{"شوربة", "اخلطي الشوربة في الخلّاط الكهربائي.", blender},
		{"شوربة", "استخدمي الخلاط اليدوي.", `[["hand_blender"]]`},
		{"كفتة", "افرمي اللحم بالمفرمة.", meat},
		{"وافل", "اسكبي العجين في جهاز الوافل.", waffle},
	} {
		got := Suggest(x.name, x.steps)
		if js(got) != x.want {
			t.Errorf("%s | %s\n  есть  %s\n  ждали %s", x.name, x.steps, js(got), x.want)
		}
		if clean, err := got.Clean(); err != nil || js(clean) != js(got) {
			t.Errorf("%s: предложили то, что сервер не примет: %v %s", x.name, err, js(got))
		}
	}
}

// KIT-24: файл разметки рецептов читается, а его метки проходят ту же проверку, что в приложении. Настоящий файл — не в
// репозитории (данные дома): его путь — в NEEDS_FILE.
func TestNeedsFile(t *testing.T) {
	path := "testdata/recipe-needs-sample.json"
	if real := os.Getenv("NEEDS_FILE"); real != "" {
		path = real
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var list []struct {
		ID    uint            `json:"id"`
		Name  string          `json:"name"`
		Needs json.RawMessage `json:"needs"`
		Why   string          `json:"why"`
		Sure  bool            `json:"sure"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&list); err != nil || len(list) == 0 {
		t.Fatalf("файл: %v, записей %d", err, len(list))
	}
	seen := map[uint]bool{}
	for _, x := range list {
		needs, err := ParseNeeds(x.Needs)
		var sent Needs
		_ = json.Unmarshal(x.Needs, &sent)
		switch {
		case err != nil:
			t.Errorf("%d %s: %v", x.ID, x.Name, err)
		case js(needs) != js(sent):
			t.Errorf("%d %s: после проверки %s, в файле %s", x.ID, x.Name, js(needs), js(sent))
		case !x.Sure && needs != nil:
			t.Errorf("%d %s: не уверены — метки должны быть null", x.ID, x.Name)
		case x.ID == 0 || seen[x.ID]:
			t.Errorf("%d %s: номер пустой или повторяется", x.ID, x.Name)
		}
		seen[x.ID] = true
	}
}

// Подсказку зовут, пока человек пишет: на рецепте предельной длины — миллисекунды.
func BenchmarkSuggest(b *testing.B) {
	steps := strings.Repeat("Измельчить лук и обжарить на сковороде, chop the onion. ", 350)
	for b.Loop() {
		Suggest("Тыквенные вафли", steps)
	}
}
