package recipeimport

import (
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf16"

	"golang.org/x/text/encoding/charmap"
)

// RIMP-12: таблица CSV — столбцы, обязательные поля, номера строк, разделители, кодировки.
func TestParseCSV(t *testing.T) {
	const table = "Название (обязательно);Тип блюда (обязательно);Ингредиенты (обязательно);Как готовить;Подготовка, мин;Готовка, мин;Порций;Теги;Видео;Источник\r\n" +
		"Пример: Плов;Обед;Рис — 70 г;;;;;;;\r\n" +
		"Плов с курицей;Обед;\"Куриное бедро — 150 г\nРис — 70 г\";\"1. Обжарить.\n2. Тушить.\";15;45;;рис, курица;https://youtu.be/x;https://example.com/p\r\n" +
		";;;;;;;;;\r\n" +
		"Пад тай;Ужин;;;;;;;;\r\n" +
		"Суп;;Вода — 1 л;;;;;;;\r\n" +
		"Борщ;Обед;Свёкла — 80 г;;;час;;;;\r\n" +
		"Омлет;Завтрак;\"Яйцо — 2 шт; Молоко — 30 мл\";;;;;;;\r\n"
	check := func(what string, data []byte) {
		t.Helper()
		rows, err := ParseCSV(data)
		if err != nil || len(rows) != 5 {
			t.Fatalf("%s: %v, строк %d", what, err, len(rows))
		}
		for i, want := range []struct {
			row int
			ok  bool
		}{{3, true}, {5, false}, {6, false}, {7, false}, {8, true}} {
			if rows[i].Row != want.row || rows[i].OK != want.ok {
				t.Fatalf("%s: строка %d: %+v", what, i, rows[i])
			}
		}
		p := rows[0].Item
		if p.Name != "Плов с курицей" || p.DishType != "Обед" || p.Ingredients != "Куриное бедро — 150 г\nРис — 70 г" || p.PrepTime != 15 ||
			p.CookTime != 45 || p.Servings != 1 || p.Tags != "рис, курица" || p.VideoURL != "https://youtu.be/x" || p.SourceURL != "https://example.com/p" ||
			p.Instructions != "1. Обжарить.\n2. Тушить." {
			t.Fatalf("%s: %+v", what, p)
		}
		if rows[4].Item.Ingredients != "Яйцо — 2 шт\nМолоко — 30 мл" {
			t.Fatalf("%s: «;» между продуктами: %q", what, rows[4].Item.Ingredients)
		}
	}
	check("UTF-8", []byte(table))
	check("UTF-8 с меткой", append([]byte{0xEF, 0xBB, 0xBF}, table...))
	check("запятая", []byte(commas(table)))
	check("табуляция", []byte(tabs(table)))
	w, err := charmap.Windows1251.NewEncoder().String(table)
	if err != nil {
		t.Fatal(err)
	}
	check("Windows-1251", []byte(w))
	u := []byte{0xFF, 0xFE}
	for _, c := range utf16.Encode([]rune(table)) {
		u = append(u, byte(c), byte(c>>8))
	}
	check("UTF-16", u)

	rows, err := ParseCSV([]byte("Name (required),Dish type (required),Ingredients (required),Prep (min)\nJalape\xF1o soup,Lunch,Pepper \x97 2 pcs,5\n"))
	if err != nil || len(rows) != 1 || rows[0].Item.Name != "Jalapeño soup" || rows[0].Item.PrepTime != 5 || !rows[0].OK {
		t.Fatalf("английский, Windows-1252: %v %+v", err, rows)
	}
	for what, data := range map[string]string{
		"нет «Ингредиентов»": "Название;Тип блюда\nСуп;Обед\n",
		"xlsx":               "PK\x03\x04....",
		"пусто":              "",
		"не таблица":         "привет",
		"двоичный":           "Название;Тип блюда;Ингредиенты\n\x00\x00",
	} {
		if _, err := ParseCSV([]byte(data)); !errors.Is(err, ErrBadFile) {
			t.Fatalf("%s: %v", what, err)
		}
	}
	if rows, _ := ParseCSV([]byte("Название;Тип блюда;Ингредиенты;Теги\nСуп;Обед;Рис — 1 г;" + strings.Repeat("т", 61) + "\n")); len(rows) != 1 || rows[0].OK {
		t.Fatalf("длинный тег: %+v", rows)
	}
	long := strings.Repeat("я", MaxName+1)
	rows, _ = ParseCSV([]byte("Название;Тип блюда;Ингредиенты\n" + long + ";Обед;Рис — 1 г\nСуп;" + strings.Repeat("т", 41) + ";Рис — 1 г\nКаша;Обед;" + strings.Repeat("р", 301) + "\nСуп;!!!;Рис — 1 г\n"))
	if len(rows) != 4 || rows[0].OK || rows[1].OK || rows[2].OK || rows[3].OK {
		t.Fatalf("слишком длинное: %+v", rows)
	}
}

// Шаблон, который скачивают в приложении, читается целиком, а его пример не загружается.
func TestCSVTemplate(t *testing.T) {
	for file, mark := range map[string]string{"recipes-template.csv": "Пример: ", "recipes-template.en.csv": "Example: "} {
		data, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if rows, err := ParseCSV(data); err != nil || len(rows) != 0 {
			t.Fatalf("%s: %v %+v", file, err, rows)
		}
		rows, err := ParseCSV([]byte(strings.Replace(string(data), mark, "", 1)))
		if err != nil || len(rows) != 1 || !rows[0].OK || len(knownOnly(rows[0].Item.Warnings)) != 0 || rows[0].Row != 2 || rows[0].Item.CookTime != 45 ||
			rows[0].Item.PrepTime != 15 || rows[0].Item.SourceURL == "" || rows[0].Item.IngCount != 3 {
			t.Fatalf("%s: пример: %v %+v", file, err, rows)
		}
	}
}

// commas и tabs — та же таблица с другим разделителем: поля с запятой внутри берём в кавычки.
func commas(s string) string { return reDelim(s, ",") }
func tabs(s string) string   { return reDelim(s, "\t") }

func reDelim(s, d string) string {
	var b strings.Builder
	quoted := false
	field := ""
	flush := func() {
		if strings.Contains(field, d) && !strings.HasPrefix(field, "\"") {
			field = "\"" + field + "\""
		}
		b.WriteString(field)
		field = ""
	}
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
			field += "\""
		case r == ';' && !quoted:
			flush()
			b.WriteString(d)
		case (r == '\r' || r == '\n') && !quoted:
			flush()
			b.WriteRune(r)
		default:
			field += string(r)
		}
	}
	flush()
	return b.String()
}

// RIMP-13: столбец «Ккал на порцию» в таблице.
func TestParseCSVKcal(t *testing.T) {
	rows, err := ParseCSV([]byte("Название,Тип блюда,Ингредиенты,Ккал на порцию\nСуп,Обед,Свёкла — 80 г,310\n"))
	if err != nil || len(rows) != 1 || !rows[0].OK || rows[0].Item.Kcal != 310 {
		t.Fatalf("ккал из таблицы: %v %+v", err, rows)
	}
}

func TestParseCSVShortName(t *testing.T) {
	rows, err := ParseCSV([]byte("Название,Короткое название,Тип блюда,Ингредиенты\nБирьяни с креветками по-хайдарабадски,Бирьяни,Обед,Рис — 80 г\n"))
	if err != nil || len(rows) != 1 || !rows[0].OK || rows[0].Item.ShortName != "Бирьяни" {
		t.Fatalf("короткое название из таблицы: %v %+v", err, rows)
	}
}
