package recipeimport

import (
	"bytes"
	"encoding/csv"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// Загрузка рецептов таблицей CSV (шаблон — docs/work/recipes-import/recipes-template.csv во фронте): первая строка —
// названия столбцов, дальше строка — рецепт. Обязательны название, тип блюда и ингредиенты.

// ErrBadFile — файл целиком не подходит: не таблица или нет обязательного столбца.
var ErrBadFile = errors.New("bad file")

// Пределы строки таблицы — как у правки рецепта.
const (
	maxCSVDishType     = 40
	maxCSVDescription  = 2000
	maxCSVInstructions = 20000
	maxCSVIngredients  = 100
	maxCSVLine         = 300
	maxCSVTags         = 30
	maxCSVTag          = 60
)

// CSVRow — строка таблицы с рецептом. Row — номер строки, как его показывает Excel.
type CSVRow struct {
	Row  int
	Item Item
	OK   bool // подошла под формат
}

var (
	noteRe    = regexp.MustCompile(`\([^)]*\)`)
	exampleRe = regexp.MustCompile(`(?i)^(пример|example)\s*:`)
)

// columnKey — «Название (обязательно)», «Подготовка, мин», «Prep (min)» → подпись шаблона.
func columnKey(h string) key {
	h = noteRe.ReplaceAllString(strings.ToLower(h), " ")
	if i := strings.IndexByte(h, ','); i >= 0 {
		h = h[:i]
	}
	return keys[strings.Join(strings.Fields(strings.Trim(h, " *:")), " ")]
}

// decodeText — байты файла → текст: UTF-8 (с меткой и без), UTF-16 из Excel, старые кодировки Windows.
func decodeText(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}):
		data = data[3:]
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}), bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		le := data[0] == 0xFF
		data = data[2:]
		u := make([]uint16, 0, len(data)/2)
		for i := 0; i+1 < len(data); i += 2 {
			if le {
				u = append(u, uint16(data[i])|uint16(data[i+1])<<8)
			} else {
				u = append(u, uint16(data[i])<<8|uint16(data[i+1]))
			}
		}
		return string(utf16.Decode(u))
	}
	if utf8.Valid(data) {
		return string(data)
	}
	// Кириллица в Windows-1251 — почти сплошь старшие байты; в Windows-1252 это редкие «é», «ñ», «½».
	high, letters := 0, 0
	for _, b := range data {
		if b >= 0xC0 {
			high++
			letters++
		} else if (b|0x20) >= 'a' && (b|0x20) <= 'z' {
			letters++
		}
	}
	cm := charmap.Windows1252
	if letters > 0 && high*3 > letters {
		cm = charmap.Windows1251
	}
	out, err := cm.NewDecoder().Bytes(data)
	if err != nil {
		return ""
	}
	return string(out)
}

// delimiter — чем разделены столбцы в первой строке: «;», «,» или табуляция.
func delimiter(text string) rune {
	count := map[rune]int{}
	quoted := false
	for _, r := range text {
		if r == '"' {
			quoted = !quoted
		}
		if quoted {
			continue
		}
		if r == '\n' || r == '\r' {
			break
		}
		if r == ';' || r == ',' || r == '\t' {
			count[r]++
		}
	}
	best := ','
	for _, r := range []rune{';', '\t'} {
		if count[r] > count[best] {
			best = r
		}
	}
	return best
}

// ParseCSV разбирает таблицу. Пустые строки и строка-пример из шаблона («Пример: …») пропускаются молча.
func ParseCSV(data []byte) ([]CSVRow, error) {
	if bytes.HasPrefix(data, []byte("PK\x03\x04")) { // .xlsx, .numbers
		return nil, ErrBadFile
	}
	text := decodeText(data)
	if text == "" || strings.IndexByte(text, 0) >= 0 {
		return nil, ErrBadFile
	}
	firstRow := 1
	if l, rest, ok := strings.Cut(text, "\n"); ok && strings.HasPrefix(strings.ToLower(l), "sep=") {
		text = rest
		firstRow = 2
	}
	r := csv.NewReader(strings.NewReader(text))
	r.Comma = delimiter(text)
	r.FieldsPerRecord = -1
	r.LazyQuotes = true

	head, err := r.Read()
	if err != nil {
		return nil, ErrBadFile
	}
	col := map[key]int{}
	for i, h := range head {
		if k := columnKey(h); k != kNone {
			if _, ok := col[k]; !ok {
				col[k] = i
			}
		}
	}
	for _, k := range []key{kName, kType, kIngredients} {
		if _, ok := col[k]; !ok {
			return nil, ErrBadFile
		}
	}

	var rows []CSVRow
	for n := firstRow + 1; ; n++ {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return rows, nil
		}
		if err != nil {
			return nil, ErrBadFile
		}
		if strings.TrimSpace(strings.Join(rec, "")) == "" {
			continue
		}
		cell := func(k key) string {
			if i, ok := col[k]; ok && i < len(rec) {
				return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(rec[i], "\r\n", "\n"), "\r", "\n"))
			}
			return ""
		}
		if exampleRe.MatchString(cell(kName)) {
			continue
		}
		rows = append(rows, csvRow(n, cell))
	}
}

func csvRow(n int, cell func(key) string) CSVRow {
	b := &block{line: n, name: cleanName(strings.Join(strings.Fields(cell(kName)), " ")), isRecipe: true, meta: map[key]string{},
		ings: strings.FieldsFunc(cell(kIngredients), func(r rune) bool { return r == '\n' || r == ';' })}
	for _, k := range []key{kShortName, kType, kServings, kKcal, kPrep, kCook, kTotal, kTags, kVideo, kLink, kCooking,
		kActive, kMakeAhead, kFridge, kFreezer, kKidOK, kAudience, kNeeds} {
		if v := strings.Join(strings.Fields(cell(k)), " "); v != "" {
			b.meta[k] = v
		}
	}
	b.meta[kDescription] = cell(kDescription)
	if v := cell(kInstructions); v != "" {
		b.steps = strings.Split(v, "\n")
	}
	it := b.item(n)
	ok := it.OK() && NormalizeName(it.DishType) != "" && runes(it.DishType) <= maxCSVDishType && runes(it.Description) <= maxCSVDescription &&
		runes(it.Instructions) <= maxCSVInstructions && it.IngCount <= maxCSVIngredients && strings.Count(it.Tags, ",") < maxCSVTags
	for _, l := range strings.Split(it.Ingredients, "\n") {
		ok = ok && runes(l) <= maxCSVLine
	}
	for _, tag := range strings.Split(it.Tags, ", ") {
		ok = ok && runes(tag) <= maxCSVTag
	}
	return CSVRow{Row: n, Item: it, OK: ok}
}

func runes(s string) int { return utf8.RuneCountInString(s) }
