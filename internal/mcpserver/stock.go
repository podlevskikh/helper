package mcpserver

import (
	"fmt"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Запас (задача 06 автоплана, PRD 9): пакеты в холодильнике и морозилке. Через ручки /stock — та же роль (manage_stock,
// «В еду» — manage_schedule) и те же правила хранения: срок, «до соли», морозилка только для рецептов, которые морозятся.

var stockRights = menuRights // «Рецепты и меню» (kitchen)

const instructionsStock = `Stock: packs of cooked food in the fridge or the freezer, each eaten whole by one meal before its "eat by" date (get_stock). add_to_stock puts a pack (a recipe of the home, or just a name for something bought); update_stock_item gives it to a meal (to_meal, with task_id and version from get_menu) or closes it (eaten, discarded); left sets what is still in it (0 — finished). Storage rules are the app's: the fridge only until tomorrow, the freezer only for recipes that can be frozen. A bought pack (just a name) keeps the "best before" date from its package instead (best_before).`

type addStockInput struct {
	RecipeID   uint    `json:"recipe_id,omitempty" jsonschema:"recipe of the home (find_recipes); 0 — a pack with just a name (label)"`
	Label      string  `json:"label,omitempty" jsonschema:"name of a pack without a recipe, e.g. Dumplings (bought), up to 120 characters"`
	Servings   float64 `json:"servings" jsonschema:"servings in the pack, 0.5 to 20 in halves (0.5 — a child's serving)"`
	Place      string  `json:"place" jsonschema:"freezer or fridge"`
	BestBefore string  `json:"best_before,omitempty" jsonschema:"eat by YYYY-MM-DD; empty — the longest the app's rules allow. For a bought pack (label, no recipe) — the best before date from the package: the fridge-until-tomorrow rule doesn't apply"`
	BeforeSalt bool    `json:"before_salt,omitempty" jsonschema:"set aside before salt: fits the toddler; such a pack keeps in the freezer up to 3 months"`
	DishTypeID *uint   `json:"dish_type_id,omitempty" jsonschema:"for food without a recipe: the dish type (list_dish_types), so the app can put it into the menu"`
	MealRole   string  `json:"meal_role,omitempty" jsonschema:"whole (a whole dish) or needs_side (needs a side dish)"`
	TaskID     uint    `json:"task_id,omitempty" jsonschema:"put it straight into this meal (get_menu); needs version. Empty — the app finds the nearest fitting meal itself (answer: placed or no_place)"`
	Version    string  `json:"version,omitempty" jsonschema:"with task_id: the meal's version from get_menu"`
	Replace    uint    `json:"replace_recipe_id,omitempty" jsonschema:"with task_id: the dish of the meal it replaces; 0 — the app picks the dish of the same type or adds it"`
}

type updateStockInput struct {
	ID           uint     `json:"id" jsonschema:"pack id from get_stock"`
	Action       string   `json:"action" jsonschema:"to_meal (the whole pack goes into a meal), left (servings or pieces still in the pack; 0 means it is finished), eaten, discarded, reopen (take a discard back, within 24 hours) or set_type (dish type and role of food without a recipe)"`
	TaskID       uint     `json:"task_id,omitempty" jsonschema:"for to_meal: the meal from get_menu"`
	Version      string   `json:"version,omitempty" jsonschema:"for to_meal: the meal's version from get_menu"`
	Replace      uint     `json:"replace_recipe_id,omitempty" jsonschema:"for to_meal: the dish of the meal the pack replaces; 0 — added to the meal"`
	ConfirmToken string   `json:"confirm_token,omitempty" jsonschema:"for discarded: the token from the needs_confirmation answer"`
	Servings     *float64 `json:"servings,omitempty" jsonschema:"for left: servings still in the pack, in halves (0 — finished)"`
	Pieces       *int     `json:"pieces,omitempty" jsonschema:"for left of food counted in pieces: pieces still in the pack instead of servings"`
	DishTypeID   *uint    `json:"dish_type_id,omitempty" jsonschema:"for set_type: the dish type (list_dish_types); a fridge pack then goes into the nearest fitting meal"`
	MealRole     string   `json:"meal_role,omitempty" jsonschema:"for set_type: whole or needs_side"`
}

type packInput struct {
	ID uint `json:"id" jsonschema:"pack id from get_stock"`
}

// stockMessages — отказы запаса словами для ИИ (коды — как у приложения).
var stockMessages = map[string]string{
	"fridge_too_long":  "The fridge keeps it only until tomorrow: put it in the freezer or set an earlier date.",
	"bad_left":         "servings: from 0 to what is in the pack now, in halves.",
	"prep_link_off":    "left is not available for this home yet: use eaten or discarded.",
	"freezer_too_long": "The freezer keeps it for a shorter time: set an earlier date.",
	"freezer_not_ok":   "This recipe can't be frozen (freezer_ok is off): put it in the fridge.",
	"expired":          "The pack is past its date: it can only be discarded.",
	"kid_stock_off":    "Kid meals from the stock are off in this home.",
	"salted":           "The pack is salted: it doesn't fit a kid meal.",
	"thaw_late":        "It must be taken out of the freezer the evening before: too late for this meal.",
	"pack_taken":       "The pack is already in another meal.",
	"pack_in_meal":     "The pack stands in a meal: change the meal instead.",
	"recipe_gone":      "The recipe is no longer in the home.",
	"bad_place":        "place: freezer or fridge.",
	"bad_state":        "The pack can't be changed this way now.",
	"bad_date":         "The best before date is too far ahead: check the year.",
}

func stockErr(e *toolError) *mcp.CallToolResult {
	if m, ok := stockMessages[e.Code]; ok {
		e.Message = m
	}
	return errResult(*e)
}

func (s *srv) addStockTools(reg *registry) {
	tool(reg, stockRights, &mcp.Tool{Name: "get_stock", Annotations: readOnly("Stock"),
		Description: "Packs of cooked food in the fridge and the freezer: dish (recipe or just a name), servings, place, eat by (best_before), before salt (fits the toddler), when it was made, expired, and the meal it is given to (if any); for_recipe_id — it is a base set aside for that dish of the meal, not a dish of its own. The order is the order to use them."},
		func(w *who, _ noInput) *mcp.CallToolResult {
			var out map[string]any
			if e := s.call(w, "GET", "/admin/api/stock", nil, &out); e != nil {
				return ref(e)
			}
			out["today"] = s.today(w).Format(dateFmt)
			return jsonResult(out)
		})

	tool(reg, stockRights, &mcp.Tool{Name: "add_to_stock", Annotations: writes("Put a pack into the stock", false),
		Description: "Put a pack of cooked (or bought) food into the stock: a recipe of the home or just a name, servings, freezer or fridge. The app sets eat by from its storage rules unless you pass an earlier date; for a bought pack pass the best before date from its package (best_before), it may be later than the rules."},
		func(w *who, in addStockInput) *mcp.CallToolResult {
			in.Label = strings.TrimSpace(in.Label)
			n := models.HalvesOf(in.Servings)
			switch {
			case in.RecipeID == 0 && in.Label == "":
				return bad("Pass recipe_id or label.")
			case float64(n) != in.Servings*2 || !models.ValidServings(n):
				return bad("servings: 0.5 to 20, in halves")
			case in.Place != "freezer" && in.Place != "fridge":
				return bad("place: freezer or fridge")
			}
			if in.BestBefore != "" {
				if _, err := time.Parse(dateFmt, in.BestBefore); err != nil {
					return bad("best_before: YYYY-MM-DD")
				}
			}
			if in.TaskID != 0 {
				if _, _, e := s.meal(w, in.TaskID, in.Version); e != nil {
					return ref(e)
				}
			}
			body := map[string]any{"recipe_id": in.RecipeID, "label": in.Label, "servings_half": int(n), "place": in.Place,
				"best_before": in.BestBefore, "before_salt": in.BeforeSalt, "dish_type_id": in.DishTypeID, "meal_role": in.MealRole,
				"task_id": in.TaskID, "replace_recipe_id": in.Replace}
			var out map[string]any
			if e := s.call(w, "POST", "/admin/api/stock", body, &out); e != nil {
				return stockErr(e)
			}
			return jsonResult(out)
		})

	tool(reg, stockRights, &mcp.Tool{Name: "update_stock_item", Annotations: writes("Use a pack from the stock", true),
		Description: "Give a pack to a meal as a whole (to_meal: task_id and version from get_menu; replace_recipe_id — the dish it replaces), or close it: eaten, or discarded (returns needs_confirmation first; reopen takes it back within 24 hours); left: servings or pieces still in the pack (0 — finished); set_type: dish type and role of food without a recipe (needs_type in get_stock)."},
		func(w *who, in updateStockInput) *mcp.CallToolResult {
			switch in.Action {
			case "eaten", "discarded":
				if in.Action == "discarded" {
					// «Выбросили» не вернуть: с подтверждением и в дневном лимите удалений.
					args := []any{in.ID}
					if in.ConfirmToken == "" {
						return s.needsConfirmation(w, "update_stock_item", args, map[string]any{"id": in.ID, "will": "discard the pack"},
							"The pack will be marked discarded; this can't be undone.")
					}
					if !s.confirms.take(in.ConfirmToken, w.grantID, "update_stock_item", args, time.Now()) {
						return errResult(confirmationExpired)
					}
					if b := s.limited(w, limitDeletes); b != nil {
						return b
					}
				}
				var out map[string]any
				if e := s.call(w, "POST", fmt.Sprintf("/admin/api/stock/%d/close", in.ID), map[string]any{"state": in.Action}, &out); e != nil {
					return stockErr(e)
				}
				return jsonResult(out)
			case "left":
				body := map[string]any{}
				switch {
				case in.Pieces != nil:
					body["pieces"] = *in.Pieces
				case in.Servings == nil:
					return bad("servings (or pieces) is required for left: what is still in the pack, 0 — finished")
				default:
					n := models.HalvesOf(*in.Servings)
					if float64(n) != *in.Servings*2 || n < 0 {
						return bad("servings: from 0, in halves")
					}
					body["servings_half"] = int(n)
				}
				var out map[string]any
				if e := s.call(w, "POST", fmt.Sprintf("/admin/api/stock/%d/left", in.ID), body, &out); e != nil {
					return stockErr(e)
				}
				return jsonResult(out)
			case "reopen", "set_type":
				method, path, body := "POST", fmt.Sprintf("/admin/api/stock/%d/reopen", in.ID), map[string]any(nil)
				if in.Action == "set_type" {
					method, path, body = "PUT", fmt.Sprintf("/admin/api/stock/%d/type", in.ID), map[string]any{"dish_type_id": in.DishTypeID, "meal_role": in.MealRole}
				}
				var out map[string]any
				if e := s.call(w, method, path, body, &out); e != nil {
					return cookErr(e)
				}
				return jsonResult(out)
			case "to_meal":
				if in.TaskID == 0 {
					return bad("task_id and version of the meal from get_menu are required")
				}
				if _, _, e := s.meal(w, in.TaskID, in.Version); e != nil {
					return ref(e)
				}
				body := map[string]any{"task_id": in.TaskID, "replace_recipe_id": in.Replace, "source": "stock"}
				if e := s.call(w, "PUT", fmt.Sprintf("/admin/api/stock/%d/meal", in.ID), body, nil); e != nil {
					return stockErr(e)
				}
				t, d, e := s.task(w, in.TaskID)
				if e != nil {
					return ref(e)
				}
				return jsonResult(map[string]any{"id": in.ID, "meal": s.mealOf(w, t.ID, d.Format(dateFmt))})
			}
			return bad("action: to_meal, left, eaten, discarded, reopen or set_type")
		})

	tool(reg, stockRights, &mcp.Tool{Name: "get_stock_item_meals", Annotations: readOnly("Meals for a pack"),
		Description: "Meals a pack from get_stock can go into (nearest first, with the dish it would replace), e.g. for a pack lying in the freezer for weeks; then update_stock_item to_meal."},
		func(w *who, in packInput) *mcp.CallToolResult {
			var out map[string]any
			if e := s.call(w, "GET", fmt.Sprintf("/admin/api/stock/%d/meals", in.ID), nil, &out); e != nil {
				return stockErr(e)
			}
			out["id"] = in.ID
			return jsonResult(out)
		})
}
