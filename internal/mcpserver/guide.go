package mcpserver

import (
	"embed"
	"slices"
	"strings"

	"podlevskikh/awesomeProject/internal/oauth"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Инструкция для ИИ-приложений: тексты — guide/<тема>.md, общие для всех, без данных дома. Названное в них — настоящие
// инструменты, поля и коды: проверяет TestMCPGuide.

//go:embed guide/*.md
var guideFiles embed.FS

var guideTopics = []struct{ Topic, About string }{
	{"start", "the home, rights, confirmations, language, data and instructions"},
	{"recipes", "adding and changing recipes, duplicates, what a recipe needs"},
	{"kitchen", "cookware and appliances: codes, unknown and no, asking the user"},
	{"batch_recipes", "writing a cooking-ahead recipe: batch data, sources of numbers, packing"},
	{"bases", "dishes made from a cooked base"},
	{"prep_day", "a cooking-ahead day: quantity, cookware, moving and cancelling, a full example"},
	{"week_plan", "building, reading and approving the week plan"},
	{"shopping_stock", "shopping list and packs in the freezer and the fridge"},
	{"errors", "error codes and what to do"},
}

type guideInput struct {
	Topic string `json:"topic,omitempty" jsonschema:"start, recipes, kitchen, batch_recipes, bases, prep_day, week_plan, shopping_stock or errors; empty — the list of topics"`
}

// guideRights — любое подключение: в инструкции нет ничего о доме.
var guideRights = []string{oauth.Scope, oauth.RightTasks, oauth.RightKitchen, oauth.RightShopping, oauth.RightTeam}

func guide(topic string) *mcp.CallToolResult {
	topic = strings.TrimSpace(topic)
	names, list := []string{}, []map[string]string{}
	for _, t := range guideTopics {
		names = append(names, t.Topic)
		list = append(list, map[string]string{"topic": t.Topic, "about": t.About})
	}
	if topic == "" {
		return jsonResult(map[string]any{"topics": list})
	}
	if !slices.Contains(names, topic) {
		return errResult(toolError{Code: "bad_input", Message: "There is no such topic.", Details: map[string]any{"topics": names}})
	}
	text, err := guideFiles.ReadFile("guide/" + topic + ".md")
	if err != nil {
		return dbError()
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(text)}}}
}

func (s *srv) addGuideTool(reg *registry) {
	tool(reg, guideRights, &mcp.Tool{Name: "get_guide", Annotations: readOnly("How to work with Helper's Day"),
		Description: "Detailed instructions for working with the home, by topic: start, recipes, kitchen, batch_recipes, bases, prep_day, week_plan, shopping_stock, errors. Without topic — the list. Read batch_recipes before writing a cooking-ahead recipe, kitchen before touching the equipment, prep_day before changing a cooking-ahead day."},
		func(_ *who, in guideInput) *mcp.CallToolResult { return guide(in.Topic) })
}
