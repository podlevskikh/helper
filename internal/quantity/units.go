package quantity

import "strings"

// Единицы, которые понимаем и складываем. Код единицы — русское сокращение: так их отдаёт сервер,
// подпись на языке читающего ставит приложение.
const (
	G    = "г"
	Kg   = "кг"
	Ml   = "мл"
	L    = "л"
	Pcs  = "шт"
	Lb   = "lb"
	Oz   = "oz"
	None = ""
)

// Слова и сокращения на 10 языках (en ru uk es el ar fil id ne si), без точек и регистра.
// Здесь же — подписи, которые показывает само приложение: то, что оно напечатало, обязано разбираться обратно.
var unitWords = map[string]string{
	G: `г гр грам грама грами грамів грамм грамма граммы граммов g gr grs gm gms gram grams gramme grammes gramo gramos gramong
		γρ γραμ γραμμάριο γραμμάρια γραμμαρια γραμμαριο γραμμαρίων جم غ غم جرام غرام جرامات غرامات جرامًا غرامًا جراما غراما
		ग्राम ग्रा ග්‍රෑම් ග්රෑම් ග්‍රෑ ග්රෑ ග්‍රෑම ග්රෑම`,
	Kg: `кг кило килограмм килограмма килограммы килограммов кілограм кілограма кілограми кілограмів кіло
		kg kgs kilo kilos kilogram kilograms kilogramme kilogrammes kilogramo kilogramos kilogramong
		κιλό κιλά κιλο κιλα κιλού κιλών χγρ كجم كغ كغم كيلو كيلوغرام كيلوجرام كيلوغرامات كيلوجرامات
		केजी किलो किलोग्राम केजि किग्रा කිලෝ කිලෝග්‍රෑම් කිලෝග්රෑම් කිග්‍රෑ කිග්රෑ කිලෝව`,
	Ml: `мл миллилитр миллилитра миллилитры миллилитров мілілітр мілілітра мілілітри мілілітрів
		ml mls cc milliliter milliliters millilitre millilitres mililitro mililitros mililiter χιλιοστόλιτρο χιλιοστόλιτρα
		مل ملل مليلتر ملليلتر ميليلتر مليلترات मिलि मिली मिलिलिटर मिलीलिटर එම්එල් මිලී මිලිලීටර් මිලි`,
	L: `л литр литра литры литров літр літра літри літрів l lt ltr ltrs lts liter liters litre litres litro litros
		λ λτ λίτρο λίτρα λιτρο λιτρα λίτρων لتر ل لترات ليتر ليترات लि लिटर ली लीटर ලී ලීටර් ලීටර ලීටරය`,
	Pcs: `шт штук штука штуки штуку pc pcs pce piece pieces ud uds u un unid unids unidad unidades pza pzas pieza piezas
		τεμ τμχ τεμάχιο τεμάχια τεμαχιο τεμαχια τεμαχίων κομμάτι κομμάτια حبة حبات حبه قطعة قطع قطعه قطعات
		piraso piraso pirasong buah bh biji butir वटा ओटा गोटा थान පීස් කෑලි කෑල්ල කෑල්ලක් ගෙඩි ගෙඩිය`,
	Lb: `lb lbs pound pounds libra libras λίμπρα λίμπρες фунт фунта фунты фунтов фунтів رطل`,
	Oz: `oz ozs ounce ounces onza onzas унция унции унций унцію унцій أونصة اونصة`,
}

var units = func() map[string]string {
	out := map[string]string{}
	for code, words := range unitWords {
		for _, w := range strings.Fields(words) {
			out[foldUnit(w)] = code
		}
	}
	return out
}()

// foldUnit — слово единицы для сравнения: без регистра, точек, пробелов и невидимого соединителя сингальской письменности.
func foldUnit(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.NewReplacer(".", "", " ", "", " ", "", "‍", "", "‌", "").Replace(s)
}

// Unit — код единицы по слову; не знаем — "", false.
func Unit(word string) (string, bool) {
	u, ok := units[foldUnit(word)]
	return u, ok
}
