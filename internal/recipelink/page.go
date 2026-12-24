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
	maxDepth  = 200
	maxLDJSON = 12 // уровней вложенности в разметке
)

// pageText — что на странице относится к рецепту: разметка schema.org/Recipe, а без неё — видимый текст.
// "" — читать нечего.
func pageText(page string) string {
	doc, err := nethtml.Parse(strings.NewReader(page))
	if err != nil {
		return ""
	}
	var ld []string
	var text strings.Builder
	var walk func(n *nethtml.Node, depth int)
	walk = func(n *nethtml.Node, depth int) {
		if depth > maxDepth {
			return
		}
		if n.Type == nethtml.ElementNode {
			switch n.Data {
			case "script":
				if strings.HasPrefix(strings.ToLower(attr(n, "type")), "application/ld+json") && n.FirstChild != nil && len(ld) < 20 {
					ld = append(ld, n.FirstChild.Data)
				}
				return
			case "style", "noscript", "template", "svg", "iframe", "nav", "footer", "form", "select", "button", "head":
				if n.Data == "head" {
					break // в head бывает разметка; видимого текста там нет
				}
				return
			case "title":
				return
			case "p", "div", "li", "br", "tr", "h1", "h2", "h3", "h4", "h5", "h6", "section", "article", "ul", "ol", "table":
				text.WriteByte('\n')
			}
		}
		if n.Type == nethtml.TextNode && text.Len() < 8*maxText {
			if s := strings.Join(strings.Fields(n.Data), " "); s != "" {
				text.WriteString(s + " ")
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, depth+1)
		}
	}
	walk(doc, 0)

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

func attr(n *nethtml.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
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

var tagRe = regexp.MustCompile(`<[^>]{0,300}>`)

// texts — строки из значения разметки: строка, число, список, HowToStep, HowToSection.
func texts(v any, depth int) []string {
	if depth > maxLDJSON {
		return nil
	}
	switch x := v.(type) {
	case string:
		if s := squeeze(tagRe.ReplaceAllString(html.UnescapeString(x), " ")); s != "" {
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
