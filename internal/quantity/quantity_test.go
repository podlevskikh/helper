package quantity

import (
	"math"
	"testing"
)

// SHOP-20: разбор количества — один для покупок и рецептов, на 10 языках.
func TestParse(t *testing.T) {
	one := func(a float64, u string) []Part { return []Part{{a, u}} }
	for in, want := range map[string][]Part{
		"":   nil,
		"  ": nil,
		// en
		"1 l": one(1, L), "500 ML": one(500, Ml), "2 Kg.": one(2, Kg), "250g": one(250, G), "3 pcs": one(3, Pcs),
		"2 pieces": one(2, Pcs), "1 lb": one(1, Lb), "8 oz": one(8, Oz), "1 litre": one(1, L), "2 pounds": one(2, Lb),
		// ru
		"1 л": one(1, L), "0,5 л.": one(0.5, L), "2 ЛИТРА": one(2, L), "1,5 кг": one(1.5, Kg), "100 гр.": one(100, G),
		"300 граммов": one(300, G), "10 шт.": one(10, Pcs), "1 штука": one(1, Pcs), "200мл": one(200, Ml),
		// uk
		"2 літри": one(2, L), "3 кілограми": one(3, Kg), "200 грамів": one(200, G), "100 мілілітрів": one(100, Ml),
		// es
		"2 uds.": one(2, Pcs), "1 unidad": one(1, Pcs), "2 litros": one(2, L), "500 gramos": one(500, G), "1 kilo": one(1, Kg),
		// el
		"2 τεμ.": one(2, Pcs), "1 λίτρο": one(1, L), "2 lt": one(2, L), "500 γρ.": one(500, G), "2 ΚΙΛΆ": one(2, Kg),
		// ar
		"٥٠٠ جم": one(500, G), "٢ كجم": one(2, Kg), "١٫٥ لتر": one(1.5, L), "٢٥٠ مل": one(250, Ml), "٣ حبة": one(3, Pcs), "۱۲ حبة": one(12, Pcs),
		// fil
		"3 piraso": one(3, Pcs), "2 kilo": one(2, Kg), "1 litro": one(1, L), "200 gramo": one(200, G),
		// id
		"4 buah": one(4, Pcs), "2 butir": one(2, Pcs), "1 liter": one(1, L), "500 gram": one(500, G),
		// ne
		"२ केजी": one(2, Kg), "५०० ग्राम": one(500, G), "१ लि": one(1, L), "२५० मि.लि.": one(250, Ml), "६ वटा": one(6, Pcs),
		// si
		"2 කිලෝ": one(2, Kg), "500 ග්‍රෑම්": one(500, G), "1 ලීටර්": one(1, L), "250 මි.ලී.": one(250, Ml), "6 ගෙඩි": one(6, Pcs),
		// числа
		"0.5": one(0.5, ""), ",5 л": one(0.5, L), "½ шт": one(0.5, Pcs), "1/2 шт": one(0.5, Pcs), "1 1/2 кг": one(1.5, Kg),
		"1½ кг": one(1.5, Kg), "1 ½ кг": one(1.5, Kg), "1⁄4 kg": one(0.25, Kg), "2-3 шт": one(3, Pcs), "300–400 г": one(400, G),
		"2 — 3 шт": one(3, Pcs), "~3 л": one(3, L), "2 x 400 g": one(800, G), "2х400 г": one(800, G), "6 × 330 ml": one(1980, Ml),
		"1.000 g": one(1000, G), "1,000 g": one(1000, G), "0.500 kg": one(0.5, Kg), "0,500 кг": one(0.5, Kg), "1.50 kg": one(1.5, Kg),
		"1 000 г": one(1000, G), "1 000 г": one(1000, G), "12,345 g": one(12345, G), "1,000,000 g": one(1e6, G),
		"1.250,5 g": one(1250.5, G), "1 2/3 л": one(1.6667, L),
		// слова как есть
		"2 пучка": one(2, "пучка"), "пучок": one(0, "пучок"), "по вкусу": one(0, "по вкусу"), "2 уп.": one(2, "уп."),
		"1 стакан": one(1, "стакан"), "3 ст. л.": one(3, "ст. л."), "1 шт (небольшой)": one(1, Pcs), "3": one(3, ""),
		"1/0 кг": one(0, "1/0 кг"), "99999999999999 кг": one(0, "99999999999999 кг"), "١٫٥٠٠ كجم": one(1.5, Kg), "١٬٥٠٠ جم": one(1500, G),
		// несколько частей
		"1 л + 2 уп.": {{1, L}, {2, "уп."}}, "1 кг + пучок": {{1, Kg}, {0, "пучок"}},
	} {
		got := Parse(in)
		if !Equal(got, want) && !(len(got) == 1 && len(want) == 1 && got[0].Unit == want[0].Unit && math.Abs(got[0].Amount-want[0].Amount) < 1e-3) {
			t.Errorf("%q → %v, ждали %v", in, got, want)
		}
	}
}

func TestSumFormat(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{"1 л", "2 л", "3 л"}, {"1 kg", "500 g", "1,5 кг"}, {"0,3 л", "200 мл", "500 мл"}, {"500 г", "500 г", "1 кг"},
		{"1 л", "2 уп.", "1 л + 2 уп."}, {"2 шт", "3 pcs", "5 шт"}, {"0,5 л", "", "0,5 л"}, {"", "пучок", "пучок"},
		{"пучок", "пучок", "пучок"}, {"1 л + 2 уп.", "1 л", "2 л + 2 уп."}, {"1 lb", "2 lbs", "3 lb"}, {"0,25 кг", "0,5 кг", "750 г"},
		{"2", "3", "5"}, {"0,25 л", "", "0,25 л"}, {"1,25 кг", "1 г", "1,25 кг"},
	} {
		got := Format(Sum(Parse(c.a), Parse(c.b)))
		if got != c.want {
			t.Errorf("%q + %q = %q, ждали %q", c.a, c.b, got, c.want)
		}
		if again := Format(Parse(got)); again != got {
			t.Errorf("%q разбирается обратно в %q", got, again)
		}
	}
}

func TestLead(t *testing.T) {
	word := func(s string) bool { return s == "cup" || s == "ст. л." }
	for in, want := range map[string][2]string{
		"1/4 cup buckwheat groats": {"1/4 cup", "buckwheat groats"}, "100 г творога": {"100 г", "творога"},
		"100г творога": {"100 г", "творога"}, "2 large eggs": {"2", "large eggs"}, "3 ст. л. масла": {"3 ст. л.", "масла"},
		"५०० ग्राम पनीर": {"500 ग्राम", "पनीर"}, "7up": {"", "7up"}, "Творог": {"", "Творог"}, "200 g": {"200", "g"},
		"~300–400 g beef": {"~300–400 g", "beef"}, "2 x 400 g tomatoes": {"2 x 400 g", "tomatoes"},
	} {
		q, n := Lead(in, word)
		if q != want[0] || n != want[1] {
			t.Errorf("%q → %q | %q, ждали %q | %q", in, q, n, want[0], want[1])
		}
	}
}

// SHOP-59: ручное покрывает меню — большее в сравнимых единицах, несравнимое складывается.
func TestCover(t *testing.T) {
	for _, c := range []struct {
		manual, need, want string
		hit                bool
	}{
		{"8", "4 шт", "8", true},
		{"2", "4 шт", "4 шт", true},
		{"500 г", "9 шт", "500 г + 9 шт", false},
		{"5 г", "10 г", "10 г", true},
		{"1 л", "600 мл", "1 л", true},
		{"300 мл", "1,5 л", "1,5 л", true},
		{"1 кг", "1500 г", "1,5 кг", true},
		{"", "200 г", "200 г", false},
		{"1 пучок", "10 г", "1 пучок + 10 г", false},
		{"1 шт + 200 г", "300 г", "1 шт + 300 г", true},
		{"1", "2 + 3 шт", "5 шт", true},
	} {
		got, hit := Cover(Parse(c.manual), Parse(c.need))
		if Format(got) != c.want || hit != c.hit {
			t.Errorf("Cover(%q, %q) = %q %v, ждали %q %v", c.manual, c.need, Format(got), hit, c.want, c.hit)
		}
	}
}
