package mcpserver

import (
	"strings"
	"testing"
)

// MCP-64: описание рецепта — только то, что помогает готовить или купить. Пример в шаблоне загрузки не хвалит блюдо,
// в правилах шаблона и в инструкциях подключения сказано, что писать в описании и что нет.
func TestRecipeDescriptionRule(t *testing.T) {
	if strings.Contains(template, "Fluffy") {
		t.Error("в примере шаблона снова похвала блюду")
	}
	if !strings.Contains(template, "Description: Side: cabbage and carrot salad. Keeps 3 days in the fridge.") {
		t.Error("в примере шаблона нет полезного описания")
	}
	for name, text := range map[string]string{"template": template, "instructionsRecipes": instructionsRecipes} {
		if !strings.Contains(text, "No praise") && !strings.Contains(text, "never praise") {
			t.Errorf("%s: нет правила про описание без похвалы", name)
		}
	}
}
