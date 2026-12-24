package recipeimport

import (
	"regexp"
	"strings"

	"podlevskikh/awesomeProject/internal/kitchen"
)

// needNames — как называют вещи в строке «Нужно» (по-русски и по-английски, как все подписи шаблона); коды — тоже
// (NeedCode). Здесь вещь пишут точно: «блендер» — обычный, с чашей, а «любой из трёх» — это «blender or hand blender
// or food processor».
var needNames = map[string][]string{
	kitchen.Pan:             {"frying pan", "skillet", "сковорода", "сковородка"},
	kitchen.SautePan:        {"сотейник"},
	kitchen.Pot:             {"saucepan", "large pot", "кастрюля"},
	kitchen.Oven:            {"духовка", "духовой шкаф"},
	kitchen.Tray:            {"baking tray", "baking sheet", "oven tray", "sheet pan", "противень"},
	kitchen.DeepDish:        {"baking dish", "casserole dish", "deep baking dish", "глубокая форма", "форма для запекания"},
	kitchen.RoundDish:       {"round baking dish", "round pan", "springform", "springform pan", "springform tin", "круглая форма", "разъемная форма"},
	kitchen.LoafDish:        {"loaf pan", "loaf tin", "длинная форма", "форма для хлеба", "форма для кекса"},
	kitchen.MuffinPan:       {"muffin tin", "muffin tray", "форма для маффинов", "форма для кексов"},
	kitchen.VacuumSealer:    {"вакууматор"},
	kitchen.SlowCooker:      {"multicooker", "multi cooker", "crock pot", "мультиварка", "медленноварка"},
	kitchen.MeatGrinder:     {"meat mincer", "mincer", "мясорубка"},
	kitchen.HandBlender:     {"immersion blender", "stick blender", "handheld blender", "hand held blender", "погружной блендер", "ручной блендер", "блендер погружной"},
	kitchen.Blender:         {"блендер", "блендер с чашей"},
	kitchen.FoodProcessor:   {"комбайн", "кухонный комбайн"},
	kitchen.Mixer:           {"hand mixer", "stand mixer", "electric mixer", "миксер"},
	kitchen.AirFryer:        {"airfryer", "аэрогриль", "аэрофритюрница"},
	kitchen.WaffleMaker:     {"waffle iron", "вафельница"},
	kitchen.Microwave:       {"microwave oven", "микроволновка", "микроволновая печь"},
	kitchen.Dishwasher:      {"посудомойка", "посудомоечная машина"},
	kitchen.Scale:           {"scales", "kitchen scale", "kitchen scales", "весы", "кухонные весы"},
	kitchen.FoodThermometer: {"thermometer", "meat thermometer", "термометр", "термометр для еды", "термометр для мяса"},
	kitchen.Whisk:           {"венчик"},
	kitchen.Steamer:         {"steamer basket", "steam basket", "пароварка"},
	kitchen.Colander:        {"дуршлаг"},
	kitchen.Grater:          {"терка"},
	kitchen.FreezerTrays:    {"freezer tray", "лотки для заморозки"},
}

// needCodes — название → код. Название сверяем целиком, поэтому «hand blender» никогда не станет «blender», а
// «вафельница бельгийская» — непонятное слово, а не вафельница.
var needCodes = func() map[string]string {
	m := map[string]string{}
	for _, code := range kitchen.Codes() {
		m[needWord(code)] = code
		for _, n := range needNames[code] {
			m[needWord(n)] = code
		}
	}
	return m
}()

var (
	orWordRe  = regexp.MustCompile(`(?i)\s+(?:or|или)\s+`)
	needNoise = strings.NewReplacer("ё", "е", "é", "e", "_", " ", "-", " ", "‐", " ", "‑", " ")

	nothingNeeded = map[string]bool{"nothing special": true, "nothing": true, "none": true, "no": true,
		"ничего особенного": true, "ничего": true, "нет": true}
)

// needWord — название без регистра, «ё», дефисов, кавычек и лишних пробелов.
func needWord(s string) string {
	s = strings.Trim(strings.TrimSpace(s), ".!*\"'«»“”")
	return strings.Join(strings.Fields(needNoise.Replace(strings.ToLower(s))), " ")
}

// Needs — «waffle maker; hand blender or food processor» → группы меток: через «;» — нужно всё, через or/или — любое.
// «Nothing special», «ничего» — пустой список. Не поняли хоть одно слово — nil и это слово (длинная строка — целиком):
// половина меток хуже, чем никаких.
func Needs(v string) (kitchen.Needs, string) {
	if nothingNeeded[needWord(v)] {
		return kitchen.Needs{}, ""
	}
	var out kitchen.Needs
	for _, group := range strings.Split(v, ";") {
		if strings.TrimSpace(group) == "" {
			continue
		}
		var items []string
		for _, w := range orWordRe.Split(group, -1) {
			code, ok := needCodes[needWord(w)]
			if !ok {
				return nil, strings.TrimSpace(w)
			}
			items = append(items, code)
		}
		out = append(out, items)
	}
	clean, err := out.Clean()
	if err != nil || clean == nil { // групп или замен больше предела; одни «;»
		return nil, strings.TrimSpace(v)
	}
	return clean, ""
}
