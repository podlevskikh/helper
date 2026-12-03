package menu

import "strings"

// «Обычно есть дома» и вода: короткие списки слов на 10 языках. Память дома (пакет shopping) главнее слов.
// Английские слова совпадают целиком: «flour tortillas», «sugar snap peas» и «coconut water» — обычные продукты.

// water — не покупаем никогда.
var water = wordSet(`water|boiling water|hot water|cold water|warm water|lukewarm water|tap water|filtered water|ice water
	вода|кипяток|вода горячая|вода холодная|вода теплая|горячая вода|холодная вода|теплая вода|кипящая вода
	вода гаряча|вода холодна|вода тепла|гаряча вода|холодна вода|тепла вода|окріп
	agua|agua caliente|agua fría|agua fria|agua tibia|agua hirviendo
	νερό|νερο|ζεστό νερό|κρύο νερό|χλιαρό νερό|βραστό νερό
	ماء|مياه|الماء|ماء ساخن|ماء دافئ|ماء بارد|ماء مغلي
	tubig|mainit na tubig|malamig na tubig
	air|air panas|air dingin|air hangat|air matang
	पानी|तातो पानी|चिसो पानी
	වතුර|ජලය|උණු වතුර|සීතල වතුර`)

// pantryExact — совпадает всё название.
var pantryExact = wordSet(`salt|table salt|sea salt|fine salt|fine sea salt|kosher salt|rock salt|coarse salt|iodized salt|salt and pepper|salt & pepper
	pepper|black pepper|ground pepper|ground black pepper|freshly ground black pepper|white pepper|peppercorns
	sugar|white sugar|brown sugar|granulated sugar|caster sugar|powdered sugar|icing sugar|vanilla sugar
	flour|all-purpose flour|all purpose flour|plain flour|wheat flour|white flour|whole wheat flour|bread flour|self-raising flour
	olive oil|extra virgin olive oil|extra-virgin olive oil|virgin olive oil|vegetable oil|sunflower oil|canola oil|cooking oil|rapeseed oil
	spices|seasoning|seasonings|tomato paste|honey|vinegar|white vinegar|apple cider vinegar|balsamic vinegar|wine vinegar
	baking soda|bicarbonate of soda|baking powder|bay leaf|bay leaves
	turmeric|ground turmeric|cinnamon|ground cinnamon|paprika|smoked paprika|sweet paprika|cumin|ground cumin|cumin seeds
	ground coriander|coriander seeds|ground ginger|nutmeg|ground nutmeg|cardamom|ground cardamom|cloves|ground cloves
	star anise|juniper berries|allspice|black peppercorns|lemon pepper|cayenne pepper|chili flakes|chilli flakes|red pepper flakes
	chili powder|curry|curry powder|garam masala|pilaf spice mix|plov spices|fennel seeds|mustard seeds|sumac|za'atar|zaatar
	dried basil|dried oregano|oregano|dried thyme|dried rosemary|dried mint|dried parsley|dried sage|dried dill|dried marjoram
	italian herbs|italian seasoning|herbes de provence|herbes de provence mix|provençal herbs|provencal herbs|mixed dried herbs
	dried herbs|dried herb mix|khmeli suneli|caucasian herbs|dried garlic|garlic powder|onion powder|smoked garlic
	smoked salt|mushroom salt|smoked mushroom salt|vanilla|vanilla extract|vanilla paste
	перец
	asin|paminta|asukal|harina|mantika|olive oil|suka|langis|langis ng oliba|pulot|baking soda|baking powder|tomato paste|dahon ng laurel
	asukal na puti|asukal na pula|brown na asukal|pamintang durog
	garam|lada|merica|lada hitam|lada putih|gula|gula pasir|gula merah|tepung|tepung terigu|minyak|minyak goreng|minyak zaitun|madu|cuka
	soda kue|baking powder|pasta tomat|daun salam
	नुन|नून|मरिच|कालो मरिच|चिनी|पिठो|मैदा|तेल|ओलिभ तेल|मह|सिरका|बेकिङ सोडा|बेकिङ पाउडर|मसला|तेजपात
	ලුණු|ගම්මිරිස්|සීනි|පිටි|තිරිඟු පිටි|තෙල්|ඔලිව් තෙල්|පොල්තෙල්|මී පැණි|විනාකිරි|බේකින් සෝඩා|බේකින් පවුඩර්|කුළුබඩු`)

// pantryPrefix — название начинается с этих слов, дальше уточнение: «соль морская», «harina de trigo», «ملح خشن».
// Специи — тоже здесь: их покупают пачкой, а не граммами под блюдо; заканчиваются — «+» в «проверьте».
var pantryPrefix = list(`salt and|salt &
	куркума|корица|паприка|зира|кумин|кориандр молотый|молотый кориандр|имбирь молотый|молотый имбирь|мускатный орех
	кардамон|гвоздика|бадьян|ягоды можжевельника|можжевельник|душистый перец|сушеный базилик|базилик сушеный|орегано
	сушеный тимьян|тимьян сушеный|сушеный розмарин|розмарин сушеный|итальянские травы|прованские травы|сушеные травы
	хмели сунели|сушеный чеснок|чеснок сушеный|чесночный порошок|карри|гарам масала|приправа|ваниль|ванильный экстракт
	кориця|мускатний горіх|сушений часник|прованські трави|італійські трави|приправа
	соль|перец черный|черный перец|перец молотый|специи|сахар|мука|масло растительное|масло оливковое|масло подсолнечное
	растительное масло|оливковое масло|подсолнечное масло|томатная паста|мед|уксус|сода|разрыхлитель|лавровый лист
	сіль|перець чорний|чорний перець|перець мелений|спеції|цукор|борошно|олія|оливкова олія|соняшникова олія|томатна паста|оцет|розпушувач|лавровий лист
	sal|pimienta|pimienta negra|azúcar|azucar|harina|aceite de oliva|aceite vegetal|aceite de girasol|aceite|miel|vinagre|especias
	bicarbonato|levadura química|polvo de hornear|concentrado de tomate|laurel|hoja de laurel|hojas de laurel
	αλάτι|αλατι|πιπέρι|πιπερι|ζάχαρη|ζαχαρη|αλεύρι|αλευρι|ελαιόλαδο|ελαιολαδο|ηλιέλαιο|σπορέλαιο|λάδι|μέλι|ξίδι|ξύδι|μπαχαρικά
	μαγειρική σόδα|μπέικιν πάουντερ|πελτές|δάφνη|φύλλα δάφνης
	ملح|الملح|فلفل أسود|فلفل اسود|سكر|السكر|دقيق|طحين|زيت زيتون|زيت الزيتون|زيت نباتي|زيت دوار الشمس|زيت|عسل|خل|بهارات|توابل
	بيكنج صودا|بيكنج باودر|معجون طماطم|ورق غار|ورق الغار`)

func list(s string) []string {
	out := []string{}
	for _, line := range strings.Split(s, "\n") {
		for _, w := range strings.Split(line, "|") {
			if w = Key(w); w != "" {
				out = append(out, w)
			}
		}
	}
	return out
}

func wordSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range list(s) {
		out[w] = true
	}
	return out
}

// plain — название без уточнений через запятую и «по вкусу»: «Salt, to taste» → «salt».
func plain(name string) string {
	k := Key(name)
	if i := strings.IndexAny(k, ",،"); i > 0 {
		k = strings.TrimSpace(k[:i])
	}
	for _, s := range []string{" to taste", " for frying", " по вкусу", " за смаком", " al gusto", " secukupnya", " स्वादअनुसार"} {
		k = strings.TrimSpace(strings.TrimSuffix(k, s))
	}
	return k
}

// Skip — то, что не покупают (вода).
func Skip(name string) bool {
	k := plain(name)
	return water[k] || strings.HasPrefix(k, "вода ")
}

// Pantry — обычно есть дома: в список не кладём, показываем «проверьте».
func Pantry(name string) bool {
	k := plain(name)
	if pantryExact[k] {
		return true
	}
	for _, p := range pantryPrefix {
		if k == p || strings.HasPrefix(k, p+" ") {
			return true
		}
	}
	return false
}
