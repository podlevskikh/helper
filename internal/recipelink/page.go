package recipelink

import (
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strings"

	nethtml "golang.org/x/net/html"
)

const (
	maxText   = 20000 // знаков источника, которые уходят модели: цена одного разбора ограничена
	minText   = 200   // меньше — на странице нет рецепта (её рисует скрипт): просим скриншот, модель не зовём
	maxString = 40000 // байт одной строки разметки
	maxLDJSON = 12    // уровней вложенности в разметке
)

// pageSlots — не больше двух страниц в разборе сразу на весь сервер.
var pageSlots = make(chan struct{}, 2)

// skipped — внутри этих элементов рецепта нет.
var skipped = map[string]bool{"style": true, "noscript": true, "template": true, "svg": true, "iframe": true, "nav": true,
	"footer": true, "select": true, "button": true, "title": true, "script": true}

var blocks = map[string]bool{"p": true, "div": true, "li": true, "br": true, "tr": true, "h1": true, "h2": true, "h3": true, "h4": true,
	"h5": true, "h6": true, "section": true, "article": true, "ul": true, "ol": true, "table": true}

// pageText — что на странице относится к рецепту: разметка schema.org/Recipe, а без неё — видимый текст.
// "" — читать нечего. Страницу читаем потоком, без дерева в памяти: дерево враждебной страницы в сто раз больше её самой.
func pageText(page string) string {
	var ld []string
	var text strings.Builder
	z := nethtml.NewTokenizer(strings.NewReader(page))
	skip, depth := "", 0 // пропускаем до закрытия этого элемента
	inLD := false
	for {
		tt := z.Next()
		if tt == nethtml.ErrorToken {
			break
		}
		switch tt {
		case nethtml.StartTagToken, nethtml.SelfClosingTagToken:
			name, more := z.TagName()
			tag := string(name)
			switch {
			case skip != "" && skip != "script" && tag == "script" && tt == nethtml.StartTagToken && len(ld) < 20 && isLD(z, more):
				// Разметка рецепта бывает и внутри <footer> или <nav>; сам пропуск продолжается.
				if z.Next() == nethtml.TextToken {
					ld = append(ld, string(z.Raw()))
				}
			case skip != "":
				if tag == skip && tt == nethtml.StartTagToken {
					depth++
				}
			case skipped[tag] && tt == nethtml.StartTagToken:
				skip, depth = tag, 1
				inLD = tag == "script" && isLD(z, more) && len(ld) < 20
			case blocks[tag]:
				text.WriteByte('\n')
			}
		case nethtml.EndTagToken:
			if name, _ := z.TagName(); skip != "" && string(name) == skip {
				if depth--; depth == 0 {
					skip, inLD = "", false
				}
			}
		case nethtml.TextToken:
			if inLD {
				ld = append(ld, string(z.Raw()))
				inLD = false
			} else if skip == "" && text.Len() < 8*maxText {
				if s := strings.Join(strings.Fields(string(z.Text())), " "); s != "" {
					text.WriteString(s + " ")
				}
			}
		}
	}

	var recipes []string
	for _, raw := range ld {
		var v any
		if json.Unmarshal([]byte(raw), &v) == nil {
			recipes = append(recipes, ldRecipes(v, 0)...)
		}
	}
	if len(recipes) > 0 {
		return cut(strings.Join(recipes, "\n\n"), maxText)
	}
	t := cut(squeeze(text.String()), maxText)
	if len([]rune(t)) < minText {
		return ""
	}
	return t
}

// isLD — у тега script разметка JSON-LD.
func isLD(z *nethtml.Tokenizer, more bool) bool {
	for more {
		var k, v []byte
		if k, v, more = z.TagAttr(); string(k) == "type" {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(string(v))), "application/ld+json")
		}
	}
	return false
}

// ldRecipes — рецепты разметки текстом. Без состава это не рецепт, а карточка-анонс.
func ldRecipes(v any, depth int) []string {
	if depth > maxLDJSON {
		return nil
	}
	var out []string
	switch x := v.(type) {
	case []any:
		for _, i := range x {
			out = append(out, ldRecipes(i, depth+1)...)
		}
	case map[string]any:
		if isType(x["@type"], "Recipe") {
			if s := ldRecipe(x); s != "" {
				return []string{s}
			}
		}
		for _, k := range []string{"@graph", "mainEntity", "mainEntityOfPage", "itemListElement", "item"} {
			out = append(out, ldRecipes(x[k], depth+1)...)
		}
	}
	return out
}

func isType(v any, want string) bool {
	for _, s := range texts(v, 0) {
		if s == want || strings.HasSuffix(s, "/"+want) {
			return true
		}
	}
	return false
}

func ldRecipe(m map[string]any) string {
	ings := texts(m["recipeIngredient"], 0)
	if len(ings) == 0 {
		ings = texts(m["ingredients"], 0)
	}
	if len(ings) == 0 {
		return ""
	}
	var b strings.Builder
	line := func(label string, v []string) {
		if len(v) > 0 {
			fmt.Fprintf(&b, "%s: %s\n", label, cut(strings.Join(v, "; "), 500))
		}
	}
	line("Name", texts(m["name"], 0))
	line("Servings", texts(m["recipeYield"], 0))
	line("Prep time", texts(m["prepTime"], 0))
	line("Cooking time", texts(m["cookTime"], 0))
	line("Total time", texts(m["totalTime"], 0))
	if n, ok := m["nutrition"].(map[string]any); ok {
		line("Calories per serving", texts(n["calories"], 0))
	}
	b.WriteString("Ingredients:\n")
	for _, s := range ings {
		b.WriteString("- " + cut(s, 300) + "\n")
	}
	b.WriteString("Steps:\n")
	for _, s := range texts(m["recipeInstructions"], 0) {
		b.WriteString("- " + s + "\n")
	}
	return b.String()
}

// Без ограничителя и с «<» в исключениях: разбор строки из одних «<» остаётся линейным.
var tagRe = regexp.MustCompile(`<[^<>]*>`)

// texts — строки из значения разметки: строка, число, список, HowToStep, HowToSection.
func texts(v any, depth int) []string {
	if depth > maxLDJSON {
		return nil
	}
	switch x := v.(type) {
	case string:
		if s := squeeze(tagRe.ReplaceAllString(html.UnescapeString(cutBytes(x, maxString)), " ")); s != "" {
			return []string{s}
		}
	case float64:
		return []string{fmt.Sprint(x)}
	case []any:
		var out []string
		for _, i := range x {
			if out = append(out, texts(i, depth+1)...); len(out) > 200 {
				return out[:200]
			}
		}
		return out
	case map[string]any:
		for _, k := range []string{"itemListElement", "steps", "text", "name"} {
			if s := texts(x[k], depth+1); len(s) > 0 {
				return s
			}
		}
	}
	return nil
}

// squeeze — без пустых строк и лишних пробелов.
func squeeze(s string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// cutBytes — не длиннее n байт, целыми знаками.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
