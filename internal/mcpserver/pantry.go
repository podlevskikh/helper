package mcpserver

import (
	"errors"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/oauth"
	"podlevskikh/awesomeProject/internal/pantry"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// «Дома» (задача 13 автоплана, PRD 6.8, раздел 9): что из купленного лежит дома и до какого числа. Видно и с правом
// «Кухня», и с правом «Покупки»: это и про меню, и про список. В список покупок отсюда ничего не пишется (SHOP-48).

var pantryRights = []string{oauth.RightKitchen, oauth.RightShopping}

const instructionsPantry = `At home: get_pantry lists what the home has bought or noted (product, how much, use by). Perishables bought from the shopping list appear there by themselves; cooking a meal takes its products away. Use add_pantry_item for things bought outside the list or gifts, and use_soon: true when the user wants dishes with a product this week ("we have lots of mushrooms") — then find_recipes with uses suggests what to cook. Amounts are approximate.`

type pantryAddInput struct {
	Product  string  `json:"product" jsonschema:"the product as it is named in recipes, e.g. Champignons"`
	Quantity string  `json:"quantity,omitempty" jsonschema:"how much, e.g. 370 g, 1.5 kg, 6 pcs; empty — unknown"`
	UseBy    *string `json:"use_by,omitempty" jsonschema:"use by YYYY-MM-DD; omit — by the product (mushrooms and herbs 4 days, fish and mince 1, meat 2, vegetables and fruit 7, others none); empty string — no date"`
	UseSoon  bool    `json:"use_soon,omitempty" jsonschema:"true — use this week: dish suggestions prefer recipes with it"`
}

type pantryUpdateInput struct {
	ID       uint    `json:"id" jsonschema:"item id from get_pantry"`
	Quantity *string `json:"quantity,omitempty" jsonschema:"how much is left, e.g. 200 g; empty string — unknown"`
	UseBy    *string `json:"use_by,omitempty" jsonschema:"use by YYYY-MM-DD; empty string — no date"`
	UseSoon  *bool   `json:"use_soon,omitempty" jsonschema:"use this week"`
	Closed   *bool   `json:"closed,omitempty" jsonschema:"true — used up or thrown away: the item leaves the list"`
}

func pantryErr(err error) *mcp.CallToolResult {
	switch {
	case errors.Is(err, pantry.ErrNotFound):
		return errResult(toolError{Code: "not_found", Message: "There is no such item at home. See get_pantry."})
	case errors.Is(err, pantry.ErrBadProduct):
		return errResult(toolError{Code: "bad_input", Message: "The product name is empty or longer than 120 characters."})
	case errors.Is(err, pantry.ErrBadQuantity):
		return errResult(toolError{Code: "bad_input", Message: "The quantity is not clear: write it like 370 g, 1.5 kg or 6 pcs."})
	case errors.Is(err, pantry.ErrBadDate):
		return errResult(toolError{Code: "bad_input", Message: "use_by must be a date YYYY-MM-DD within a year from today."})
	}
	return dbError()
}

func (s *srv) addPantryTools(reg *registry) {
	tool(reg, pantryRights, &mcp.Tool{Name: "get_pantry", Annotations: readOnly("At home"),
		Description: "What the home has at home: products bought from the shopping list (perishables only) and noted by hand — how much is left (approximate), bought on, use by, use_soon (\"use this week\"), expired. Also which recipes of the home (not removed) use them before the date: recipes — recipe_id and products."},
		func(w *who, _ noInput) *mcp.CallToolResult {
			today := s.today(w)
			items, err := pantry.List(s.db, w.orgID, today)
			if err != nil {
				return dbError()
			}
			recipes, err := pantry.RecipesUsing(s.db, w.orgID, today)
			if err != nil {
				return dbError()
			}
			return jsonResult(map[string]any{"today": today.Format("2006-01-02"), "items": items, "recipes": recipes})
		})

	tool(reg, pantryRights, &mcp.Tool{Name: "add_pantry_item", Annotations: writes("Note a product at home", false),
		Description: "Note a product the home has: bought outside the list, a gift, or a product to use this week (use_soon: true, quantity can be empty). It does not touch the shopping list."},
		func(w *who, in pantryAddInput) *mcp.CallToolResult {
			v, err := pantry.Add(s.db, w.orgID, pantry.Input{Product: in.Product, Quantity: in.Quantity, UseBy: in.UseBy, UseSoon: in.UseSoon,
				Lang: models.AuthorLang(s.db, w.userID)}, s.today(w))
			if err != nil {
				return pantryErr(err)
			}
			return jsonResult(v)
		})

	tool(reg, pantryRights, &mcp.Tool{Name: "update_pantry_item", Annotations: writes("Change a product at home", false),
		Description: "Change a product at home: how much is left, use by, use this week, or close it (used up, thrown away). Only the given fields change."},
		func(w *who, in pantryUpdateInput) *mcp.CallToolResult {
			v, err := pantry.Update(s.db, w.orgID, in.ID, pantry.Patch{Quantity: in.Quantity, UseBy: in.UseBy, UseSoon: in.UseSoon, Closed: in.Closed},
				s.today(w), clock.Now().In(time.UTC))
			if err != nil {
				return pantryErr(err)
			}
			return jsonResult(v)
		})
}

// splitList — «a, b ,c» → [a b c] без пустых.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
