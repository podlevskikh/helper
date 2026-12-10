package models

import (
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Обычные типы блюд на языках приложения — те же слова, что во фронте (src/core/features/recipes/dish-types.ts,
// DISH_TYPE_WORDS; тест LANG-33 сверяет их со словарями). Порядок: en, es, ar, id, ru, fil, uk, ne, si, el.
// Нужны, чтобы «Перекус» нашёл в доме уже заведённый Snack (PRD автоплана 8.2).
var dishTypeWords = map[string][]string{
	"breakfast": {"Breakfast", "Desayuno", "الفطور", "Sarapan", "Завтрак", "Almusal", "Сніданок", "बिहानको नास्ता", "උදේ කෑම", "Πρωινό"},
	"lunch":     {"Lunch", "Almuerzo", "الغداء", "Makan siang", "Обед", "Tanghalian", "Обід", "दिउँसोको खाना", "දවල් කෑම", "Μεσημεριανό"},
	"dinner":    {"Dinner", "Cena", "العشاء", "Makan malam", "Ужин", "Hapunan", "Вечеря", "बेलुकीको खाना", "රෑ කෑම", "Βραδινό"},
	"dessert":   {"Dessert", "Postre", "الحلوى", "Hidangan penutup", "Десерт", "Panghimagas", "Десерт", "मिठाई", "අතුරුපස", "Επιδόρπιο"},
	"snack":     {"Snack", "Snack", "وجبة خفيفة", "Camilan", "Перекус", "Meryenda", "Перекус", "खाजा", "සුළු කෑම", "Σνακ"},
}

var dishTypeByWord = func() map[string]string {
	out := map[string]string{}
	for k, ws := range dishTypeWords {
		for _, w := range ws {
			out[normWord(w)] = k
		}
	}
	return out
}()

func normWord(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(norm.NFC.String(s)), " "))
}

// StandardDishType — обычный тип блюда (breakfast, lunch, dinner, dessert, snack) по имени на любом языке
// приложения; "" — свой тип («Выпечка»).
func StandardDishType(name string) string {
	return dishTypeByWord[normWord(name)]
}
