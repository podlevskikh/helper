package mcpserver

import (
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"podlevskikh/awesomeProject/internal/models"
)

// Готовки («еда без лишнего», дома пачки): то же, что кнопки приложения у готовки в задаче еды и в готовке впрок —
// «Сколько вышло?», «Осталось N», «Вернуть», «Не сделано» и выбор после него, состав готовки впрок и её отметка.
// Всё через те же ручки /cooks и /tasks/:id/prep: роли, правила и коды ошибок — как у приложения; события
// аналитики пишут сами ручки (client: mcp).

var cookRights = menuRights // «Рецепты и меню» (kitchen)

const instructionsCooks = `Cookings (homes with the food-without-waste planning; otherwise prep_link_off): get_day shows a meal's cooks (cook_id, state, yield, can_undo, not_done) and a cooking-ahead session's prep.cooks (cook_id). Use update_cook when the user tells how cooking went: yield — how many servings (or pieces) came out, with get_cook_yield first for where extra servings can go; left — servings still left; not_done — it wasn't cooked, then not_done_choice: redo (cook it in the first waiting meal or task_id) or other (the meals get their previous dishes). After other, if products were already bought, get_stock has a note ready_bought: answer it with not_done_choice redo (cook it in that meal) or ok. undo_yield and undo_not_done take an answer back. Cooking ahead: get_prep shows a session with each cooking's quantity, missing cookware and fit (whether the batch fits the pots), with recipe_id the meals a cooking can feed, with days the days it can move to; update_prep adds or removes a cooking, changes its quantity, answers fit, moves or cancels the day and marks a cooking done. When fit is not ok, tell the user what doesn't fit and offer its options; never choose for them.`

type cookInput struct {
	CookID uint `json:"cook_id" jsonschema:"cook_id from get_day (a meal's cooks or prep.cooks)"`
}

type updateCookInput struct {
	CookID    uint     `json:"cook_id" jsonschema:"cook_id from get_day"`
	Action    string   `json:"action" jsonschema:"yield (how many came out), left (servings still left), undo_yield (take the yield answer back), not_done (it wasn't cooked), undo_not_done, not_done_choice (what to do after not_done, or answer the ready_bought note)"`
	Servings  *float64 `json:"servings,omitempty" jsonschema:"for yield and left: servings, in halves (0.5 steps)"`
	Pieces    *int     `json:"pieces,omitempty" jsonschema:"for yield and left of a dish counted in pieces (pieces from get_cook_yield): pieces instead of servings"`
	ExtraTo   string   `json:"extra_to,omitempty" jsonschema:"for yield above the plan: tomorrow (a meal from get_cook_yield options), fridge, freezer or discard; empty — the first option"`
	TaskID    uint     `json:"task_id,omitempty" jsonschema:"for yield with extra_to tomorrow: the meal from get_cook_yield options; for not_done_choice redo: the meal to cook in (empty — the suggested one)"`
	FixRecipe *bool    `json:"fix_recipe,omitempty" jsonschema:"for yield: also change the recipe's servings so next time the shopping matches what came out"`
	Choice    string   `json:"choice,omitempty" jsonschema:"for not_done_choice: redo, other, or ok (dismiss the ready_bought note)"`
}

type getPrepInput struct {
	TaskID   uint `json:"task_id" jsonschema:"the cooking-ahead task from get_day (prep)"`
	Days     bool `json:"days,omitempty" jsonschema:"true — also days: the days of the week this session can move to (open, else reason: passed, day_off, after_meal, has_prep)"`
	RecipeID uint `json:"recipe_id,omitempty" jsonschema:"also list the meals a cooking of this recipe can feed (eat_task_ids for update_prep add_cook)"`
}

type updatePrepInput struct {
	Action       string   `json:"action" jsonschema:"add_cook (add a cooking to the session), remove_cook (remove a planned cooking: the meals get their own dishes back), done (it was cooked), undo_done, set_quantity (packs, pack_servings or place of a planned cooking), fit_choice (what to do when the batch doesn't fit: choice), recalculate (quantities for the changed cookware: cook_ids from recheck of set_kitchen_equipment), move (the whole day to date, time), cancel_day (cancel the whole day)"`
	TaskID       uint     `json:"task_id,omitempty" jsonschema:"for add_cook, move, cancel_day: the cooking-ahead task from get_day"`
	CookID       uint     `json:"cook_id,omitempty" jsonschema:"for remove_cook, done, undo_done, set_quantity, fit_choice: cook_id from get_day prep.cooks"`
	RecipeID     uint     `json:"recipe_id,omitempty" jsonschema:"for add_cook: recipe of the home"`
	EatTaskIDs   []uint   `json:"eat_task_ids,omitempty" jsonschema:"for add_cook: meals this cooking feeds (from get_prep with recipe_id)"`
	Packs        *int     `json:"packs,omitempty" jsonschema:"for add_cook and set_quantity: packs to put into the stock"`
	PackServings *float64 `json:"pack_servings,omitempty" jsonschema:"for add_cook and set_quantity: servings per pack, in halves"`
	Place        string   `json:"place,omitempty" jsonschema:"for add_cook and set_quantity: freezer (default for add_cook) or fridge for the packs"`
	BeforeSalt   bool     `json:"before_salt,omitempty" jsonschema:"for add_cook: packs set aside before salt (fit the toddler)"`
	Servings     *float64 `json:"servings,omitempty" jsonschema:"for done: servings that came out if fewer than planned; empty — as planned"`
	Choice       string   `json:"choice,omitempty" jsonschema:"for fit_choice, a code from fit.options of get_prep: reduce (as many servings as fit), two_pots, buy_pot (put a bigger pot on the shopping list; the batch stays), keep"`
	Item         string   `json:"item,omitempty" jsonschema:"for buy_pot: the pot's name for the shopping list with size litres from the option, in the home's language, e.g. 8 L pot"`
	Quantity     string   `json:"quantity,omitempty" jsonschema:"for buy_pot: e.g. 1 pc"`
	RequestID    string   `json:"request_id,omitempty" jsonschema:"for buy_pot: a new random id for every new request; repeat the same id only when repeating the same request"`
	CookIDs      []uint   `json:"cook_ids,omitempty" jsonschema:"for recalculate: cook_id of the recheck lines the user agreed to"`
	Date         string   `json:"date,omitempty" jsonschema:"for move: the new day, YYYY-MM-DD, an open one from get_prep days"`
	Time         *string  `json:"time,omitempty" jsonschema:"for move: HH:MM; leave out to keep the time"`
	ConfirmToken string   `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

// cookMessages — отказы готовок словами для ИИ (коды — как у приложения).
var cookMessages = map[string]string{
	"prep_link_off": "Not available for this home yet.",
	"answered":      "The cooking already has an answer (it was cooked or marked): take it back first (undo_yield) or leave it.",
	"not_marked":    "There is nothing to choose: not_done isn't marked, or the choice was already made.",
	"bad_choice":    "choice: redo, other or ok; for redo task_id must be one of the waiting meals (or a meal that fits before the products spoil).",
	"no_dependents": "No meal to cook it in: use other.",
	"undo_unsafe":   "It can't be taken back: something was already changed after the answer (eaten, moved, marked) or nothing to undo.",
	"not_discarded": "The pack wasn't discarded, or it already stands in a meal.",
	"bad_yield":     "servings: 0.5 to 100, in halves.",
	"bad_extra_to":  "extra_to: tomorrow, fridge, freezer or discard.",
	"bad_pieces":    "pieces: 0 to 1000.",
	"bad_left":      "servings: from 0 to what is left now, in halves.",
	"not_yet":       "This cooking is in the future: answer on its day.",
	"bad_day":       "There is no such option for the extra servings now: see get_cook_yield options.",
	"bad_meal_role": "meal_role: whole or needs_side.",
}

func cookErr(e *toolError) *mcp.CallToolResult {
	if m, ok := cookMessages[e.Code]; ok {
		e.Message = m
	} else if m, ok := stockMessages[e.Code]; ok {
		e.Message = m
	}
	return errResult(*e)
}

// halves — число порций половинками (0.5 шаг); ok=false — не половинки или меньше нуля.
func halves(v float64) (int, bool) {
	n := models.HalvesOf(v)
	return int(n), float64(n) == v*2 && n >= 0
}

func (s *srv) addCookTools(reg *registry) {
	tool(reg, cookRights, &mcp.Tool{Name: "get_cook_yield", Annotations: readOnly("How much a cooking gave"),
		Description: "Before update_cook yield: the planned servings, the current answer, whether more is possible and where extra servings can go (options: a meal tomorrow, the freezer, discard; preselected), pieces for a dish counted in pieces, the last discrepancy of this recipe."},
		func(w *who, in cookInput) *mcp.CallToolResult {
			var out map[string]any
			if e := s.call(w, "GET", fmt.Sprintf("/admin/api/cooks/%d/yield", in.CookID), nil, &out); e != nil {
				return cookErr(e)
			}
			return jsonResult(out)
		})

	tool(reg, cookRights, &mcp.Tool{Name: "update_cook", Annotations: writes("Tell how a cooking went", true),
		Description: "What happened with a cooking of a meal or of a cooking-ahead session (cook_id from get_day): yield — how many servings came out (fewer takes them from the last meals; more goes to extra_to), left — servings still left now, undo_yield — take the yield answer back (only while can_undo), not_done — it wasn't cooked (returns the meals that wait for it and the redo option), undo_not_done, not_done_choice — redo or other after not_done, and redo or ok for a ready_bought note in get_stock."},
		func(w *who, in updateCookInput) *mcp.CallToolResult {
			path := fmt.Sprintf("/admin/api/cooks/%d", in.CookID)
			method, body := "POST", map[string]any{}
			switch in.Action {
			case "yield", "left":
				switch {
				case in.Servings == nil && in.Pieces == nil:
					return bad("servings (or pieces) is required for " + in.Action)
				case in.Servings != nil && in.Pieces != nil:
					return bad("Pass servings or pieces, not both.")
				case in.Pieces != nil:
					body["pieces"] = *in.Pieces
				default:
					n, ok := halves(*in.Servings)
					if !ok {
						return bad("servings: in halves (0.5 steps), from 0")
					}
					body["servings_half"] = n
				}
				if in.Action == "left" {
					path += "/left"
					body["mark_id"] = "mcp-" + strconv.FormatInt(time.Now().UnixNano(), 36)
					break
				}
				path += "/yield"
				body["extra_to"], body["task_id"] = in.ExtraTo, in.TaskID
				if in.FixRecipe != nil {
					body["fix_recipe"] = *in.FixRecipe
				}
			case "undo_yield":
				path += "/yield/undo"
			case "not_done":
				path += "/not-done"
			case "undo_not_done":
				method, path = "DELETE", path+"/not-done"
			case "not_done_choice":
				if in.Choice != "redo" && in.Choice != "other" && in.Choice != "ok" {
					return bad("choice: redo, other or ok")
				}
				path += "/not-done/choice"
				body["choice"], body["task_id"] = in.Choice, in.TaskID
			default:
				return bad("action: yield, left, undo_yield, not_done, undo_not_done or not_done_choice")
			}
			var out map[string]any
			if e := s.call(w, method, path, body, &out); e != nil {
				return cookErr(e)
			}
			return jsonResult(out)
		})

	tool(reg, cookRights, &mcp.Tool{Name: "get_prep", Annotations: readOnly("A cooking-ahead session"),
		Description: "A cooking-ahead session (prep task from get_day): its cookings with parts (packs to the stock, parts to meals), minutes, ready_by. Each cooking has packs, pack_servings, place, needs, batch, missing (groups of equipment the kitchen has nothing for) and fit: code ok, pot_small, rounds or missing, holds — servings that fit, choice — what the user chose earlier, options — what can be done (update_prep fit_choice); fit null — not known. With days — where the session can move. With recipe_id also meals: the meals a cooking of that recipe can feed (eat_task_ids for update_prep add_cook)."},
		func(w *who, in getPrepInput) *mcp.CallToolResult {
			var out map[string]any
			if e := s.call(w, "GET", fmt.Sprintf("/admin/api/tasks/%d/prep", in.TaskID), nil, &out); e != nil {
				return cookErr(e)
			}
			if in.Days {
				days, e := s.prepDays(w, in.TaskID, nil)
				if e != nil {
					return prepErr(e)
				}
				out["days"] = days.Days
			}
			if in.RecipeID != 0 {
				var m map[string]any
				q := url.Values{"recipe_id": {strconv.FormatUint(uint64(in.RecipeID), 10)}}
				if e := s.call(w, "GET", fmt.Sprintf("/admin/api/tasks/%d/prep/meals?%s", in.TaskID, q.Encode()), nil, &m); e != nil {
					return cookErr(e)
				}
				out["meals"] = m["meals"]
			}
			return jsonResult(out)
		})

	tool(reg, cookRights, &mcp.Tool{Name: "update_prep", Annotations: writes("Change a cooking-ahead session", true),
		Description: "Change what is cooked in a cooking-ahead session or mark it: add_cook (task_id, recipe_id, eat_task_ids and/or packs with pack_servings), remove_cook (cook_id; a planned cooking only, the meals get their own dishes back), done (cook_id; servings if fewer came out), undo_done (cook_id; while its packs are untouched), set_quantity (cook_id with packs, pack_servings or place), fit_choice (cook_id, choice), recalculate (cook_ids), move (task_id, date, time), cancel_day (task_id). cancel_day always returns needs_confirmation first; set_quantity, fit_choice reduce, recalculate and move do so in an approved week. Missing cookware never blocks: the answer shows missing, tell the user."},
		func(w *who, in updatePrepInput) *mcp.CallToolResult {
			if r, ok := s.changePrep(w, in); ok {
				return r
			}
			var out map[string]any
			var e *toolError
			switch in.Action {
			case "add_cook":
				if in.TaskID == 0 || in.RecipeID == 0 {
					return bad("task_id and recipe_id are required for add_cook")
				}
				packs := 0
				if in.Packs != nil {
					packs = *in.Packs
				}
				body := map[string]any{"recipe_id": in.RecipeID, "eat_task_ids": in.EatTaskIDs, "packs": packs,
					"place": in.Place, "before_salt": in.BeforeSalt}
				if in.PackServings != nil {
					if _, ok := halves(*in.PackServings); !ok {
						return bad("pack_servings: in halves (0.5 steps)")
					}
					body["pack_servings"] = *in.PackServings
				}
				e = s.call(w, "POST", fmt.Sprintf("/admin/api/tasks/%d/prep/cooks", in.TaskID), body, &out)
			case "remove_cook":
				e = s.call(w, "DELETE", fmt.Sprintf("/admin/api/prep-cooks/%d", in.CookID), nil, &out)
			case "done":
				var body any
				if in.Servings != nil {
					if _, ok := halves(*in.Servings); !ok {
						return bad("servings: in halves (0.5 steps)")
					}
					body = map[string]any{"yield": *in.Servings}
				}
				e = s.call(w, "POST", fmt.Sprintf("/admin/api/prep-cooks/%d/done", in.CookID), body, &out)
			case "undo_done":
				e = s.call(w, "DELETE", fmt.Sprintf("/admin/api/prep-cooks/%d/done", in.CookID), nil, &out)
			default:
				return bad("action: add_cook, remove_cook, done, undo_done, set_quantity, fit_choice, recalculate, move or cancel_day")
			}
			if e != nil {
				return cookErr(e)
			}
			return jsonResult(out)
		})
}
