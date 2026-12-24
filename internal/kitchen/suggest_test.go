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
		{"Суп", "Пробейте погружным блендером до гладкости", `[["blender","hand_blender","food_processor"]]`},
		{"Soup", "Blend with a hand-held blender or in a food processor.", `[["blender","hand_blender","food_processor"]]`},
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
		{"Суп", "Подрібнити занурювальним блендером.", `[["blender","hand_blender","food_processor"]]`},
		{"Пиріг", "Випікати в духовці у роз’ємній формі.", `[["oven"],["round_dish"]]`},
		{"Tortitas", "Triturar con la batidora de mano.", `[["blender","hand_blender","food_processor"]]`},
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
		{"Σούπα", "Χτυπήστε με ραβδομπλέντερ.", `[["blender","hand_blender","food_processor"]]`},
		{"सुप", "ब्लेन्डरमा पिस्नुहोस्।", blender},
		{"केक", "ओभनमा पकाउनुहोस्।", oven},
		{"සුප්", "බ්ලෙන්ඩරයෙන් අඹරන්න.", blender},
		{"කේක්", "අවන් එකේ පුළුස්සන්න.", oven},
		{"دجاج", "يُخبز بالفرن ٣٠ دقيقة.", oven},
		{"شوربة", "اخلطي الشوربة في البلندر.", blender},
		{"شوربة", "استخدمي الخلاط الغاطس.", `[["blender","hand_blender","food_processor"]]`},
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

// KIT-15: слово есть, а вещи за ним нет или их две — подсказка молчит.
func TestNeedsSuggestWrongWords(t *testing.T) {
	for _, x := range []struct{ name, steps, want string }{
		// «Французский», «ресторан», «плита» — не духовка.
		{"خبز", "قطّعي الخبز الفرنسي وقدّميه.", `[]`},
		{"බත්", "අවන්හල් රසයට බත් උයන්න.", `[]`},
		{"බත්", "අවන් හලක රසයට බත් උයන්න.", `[]`},
		{"සුප්", "උඳුනේ විනාඩි 20ක් උයන්න.", `[]`},
		{"කේක්", "අවනේ විනාඩි 20ක් තබන්න.", `[["oven"]]`},
		{"دجاج", "ضعيه في فرن ساخن.", `[["oven"]]`},
		// Микроволновка — не духовка, даже если в ней «запекают».
		{"आलु", "माइक्रोवेभ ओभनमा ५ मिनेट राख्नुहोस्।", `[]`},
		{"आलु", "माइक्रोवेव ओभनमा बेक गर्नुहोस्।", `[]`},
		{"आलु", "माइक्रोओभनमा तताउनुहोस्।", `[]`},
		{"අල", "මයික්‍රෝවේව් අවන් එකේ විනාඩි 5ක් තබන්න.", `[]`},
		{"අල", "මයික්‍රොවේව් අවනේ බේක් කරන්න.", `[]`},
		{"بطاطا", "سخّنيها في فرن الميكروويف.", `[]`},
		{"بطاطا", "تُخبز في فرن المايكروويف ٥ دقائق.", `[]`},
		{"Potato", "Bake in the microwave oven for 5 minutes.", `[]`},
		{"Papas", "Hornear en el horno de microondas.", `[["oven"]]`}, // «hornear» — отдельным словом
		{"Papas", "Calentar en el horno microondas.", `[]`},
		{"Πατάτες", "Ζεστάνετε στον φούρνο μικροκυμάτων.", `[]`},
		// Измельчитель овощей — не мясорубка.
		{"سلطة", "ضعي البصل في مفرمة الخضار.", `[]`},
		{"سلطة", "ضعي البصل في الفرّامة.", `[]`},
		{"كفتة", "ضعي اللحم في الفرامة.", `[["meat_grinder","food_processor"]]`},
		{"كفتة", "استخدمي فرّامة اللحم.", `[["meat_grinder","food_processor"]]`},
		// «Резать» мясо рядом с блендером — не молоть.
		{"मासु", "मासु काट्नुहोस् र ब्लेन्डर तयार गर्नुहोस्।", `[["blender","hand_blender","food_processor"]]`},
		{"මස්", "මස් කපන්න, බ්ලෙන්ඩරය සූදානම් කරන්න.", `[["blender","hand_blender","food_processor"]]`},
		{"මස්", "මස් කපන්න බ්ලෙන්ඩරය සූදානම් කරන්න.", `[["blender","hand_blender","food_processor"]]`},
		{"لحم", "اخلطي اللحم مع الصلصة من البلندر.", `[["blender","hand_blender","food_processor"]]`},
		// Двусмысленные слова.
		{"Manok", "Pasingawan ang manok nang 20 minuto.", `[]`},
		{"Sarsa", "I-blend sa blender, baka i-pulse muli.", `[["blender","hand_blender","food_processor"]]`},
		{"كيك", "اسكبي العجين في قالب كيك.", `[]`},
		{"كيك", "اخفقي البيض بالخلاط.", `[]`},
		{"كيك", "اخفقي البيض بالخلاط اليدوي.", `[]`},
		// Мясо уже готово.
		{"සැන්ඩ්විච්", "තම්බපු කුකුල් මස් අඹරන්න.", `[]`},
		{"සැන්ඩ්විච්", "උයපු කුකුල් මස් අඹරන්න.", `[]`},
		{"स्यान्डविच", "पाकेको मासु पिस्नुहोस्।", `[]`},
		{"Palaman", "Gilingin ang pinakuluang manok.", `[]`},
		{"Palaman", "Gilingin ang lutong manok.", `[]`},
		{"ساندويتش", "اطحني الدجاج المشوي.", `[]`},
	} {
		if got := js(Suggest(x.name, x.steps)); got != x.want {
			t.Errorf("%s | %s\n  есть  %s\n  ждали %s", x.name, x.steps, got, x.want)
		}
	}
}

// KIT-15: слова, которых подсказке не хватало.
func TestNeedsSuggestMoreWords(t *testing.T) {
	const (
		blender = `[["blender","hand_blender","food_processor"]]`
		meat    = `[["meat_grinder","food_processor"]]`
		deep    = `[["deep_dish","round_dish"]]`
		round   = `[["round_dish"]]`
		loaf    = `[["loaf_dish"]]`
		oven    = `[["oven"]]`
		steamer = `[["steamer"]]`
		slow    = `[["slow_cooker"]]`
		air     = `[["air_fryer"]]`
	)
	for steps, want := range map[string]string{
		"गोलो बेकिङ टिनमा राख्नुहोस्।": round, "लामो बेकिङ टिनमा राख्नुहोस्।": loaf, "बेकिङ डिशमा राख्नुहोस्।": deep,
		"කේක් ටින් එකට දමන්න.": round, "ලෝෆ් ටින් එකට දමන්න.": loaf, "පාන් ටින් එකට දමන්න.": loaf,
		"රවුම් බේකිං තැටියට දමන්න.": `[["oven"],["round_dish"]]`,
		"ضعيه في البيركس.":          deep, "Put it into a Pyrex.": deep, "صبّي العجين في قالب كب كيك.": `[["muffin_pan"]]`,
		"اسكبيه في قالب كيك دائري.": round,
		"३० मिनेट बेक गर्नुहोस्।":   oven, "बेकिङ ट्रेमा राख्नुहोस्।": oven, "විනාඩි 30ක් බේක් කරන්න.": oven, "බේකිං තැටියක තබන්න.": oven,
		"اخبزي ٣٠ دقيقة.": oven, "يُخبز ٣٠ دقيقة.": oven, "تخبز ٣٠ دقيقة.": oven, "ضعيه على صينية الخبز.": oven,
		"Inihurno nang 30 minuto.": oven, "Ihuhurno nang 30 minuto.": oven, "Nakahurno nang 30 minuto.": oven,
		"طحن اللحم.": meat, "يطحن اللحم.": meat, "فرم اللحم.": meat, "मासु पिँध्नुहोस्।": meat, "මස් අඹරගන්න.": meat,
		"මීට් ග්‍රයින්ඩරයෙන් අඹරන්න.": meat,
		"මික්සර් ග්‍රයින්ඩරයට දමන්න.": blender, "ضعيه في البلندر.": blender,
		"එයාර්ෆ්‍රයර් එකේ පිසින්න.": air, "एयरफ्रायरमा पकाउनुहोस्।": air, "اطبخيه في الإير فراير.": air,
		"මයික්‍රොවේව් එකේ උණු කරන්න.": `[]`, "माइक्रोवेवमा तताउनुहोस्।": `[]`, "سخّنيه في الميكرويف.": `[]`, "سخّنيه في المايكرويف.": `[]`,
		"ضعيه في سلة التبخير.": steamer, "ضعيه في سلة البخار.": steamer, "ස්ටිමරයේ තබන්න.": steamer,
		"اتركيه في قدر الطبخ البطيء.": slow, "اتركيه في جهاز الطهي البطيء.": slow,
		"वफल मेकरमा पकाउनुहोस्।": `[["waffle_maker"]]`, "اسكبيه في جهاز الويفل.": `[["waffle_maker"]]`,
		"استخدمي مضرب البيض الكهربائي.": `[["mixer"]]`,
	} {
		if got := js(Suggest("", steps)); got != want {
			t.Errorf("%s\n  есть  %s\n  ждали %s", steps, got, want)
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
