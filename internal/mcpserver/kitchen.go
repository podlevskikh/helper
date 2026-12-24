package mcpserver

import (
	"encoding/json"
	"reflect"
	"slices"

	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipestore"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// «Посуда и техника» и всё, что от неё зависит в инструментах (docs/заготовки/разработка-24-12/02-контракт.md, §9).
// Посуду читаем и пишем ручкой приложения; чего не хватает, считает kitchen — здесь своих правил нет.

const instructionsKitchen = `Kitchen equipment (get_kitchen_equipment): what pots, pans, dishes and appliances the home has; it decides which recipes the app picks by itself and whether a cooking-ahead batch fits. Unknown is not "no": if something isn't filled in, ask the user what they have, never guess or invent it. Change it with set_kitchen_equipment only by the user's words. "missing" at a dish or a recipe lists groups the kitchen has nothing for: the app doesn't put such a recipe into the menu itself, the user still may. Read get_guide (topics kitchen, prep_day) before planning a cooking-ahead day, and never shrink a batch, move or cancel a cooking-ahead day before the user agrees.`

type equipmentPans struct {
	S24 *int `json:"24,omitempty" jsonschema:"24 cm pans, 0–9"`
	S28 *int `json:"28,omitempty" jsonschema:"28 cm pans, 0–9"`
	S32 *int `json:"32,omitempty" jsonschema:"32 cm pans, 0–9"`
}

// equipmentInput — правка посуды. null здесь — «поле не передали»: ИИ-приложения часто шлют его вместо пропуска, а
// в ручке он снял бы ответ. Снять ответ — Clear.
type equipmentInput struct {
	Burners         *int           `json:"burners,omitempty" jsonschema:"large burners, 0–8"`
	Pans            *equipmentPans `json:"pans,omitempty" jsonschema:"frying pans by size; only the sizes you pass change"`
	SautePans       *int           `json:"saute_pans,omitempty" jsonschema:"deep saute pans, 0–9"`
	Pots            *int           `json:"pots,omitempty" jsonschema:"large pots, 0–9"`
	MaxPotL         *float64       `json:"max_pot_l,omitempty" jsonschema:"litres of the largest pot, 1–50 in steps of 0.5"`
	Oven            *bool          `json:"oven,omitempty"`
	Trays           *int           `json:"trays,omitempty" jsonschema:"baking trays, 0–9"`
	DeepDishes      *int           `json:"deep_dishes,omitempty" jsonschema:"deep baking dishes about 30×40 cm, 0–9"`
	RoundDishes     *int           `json:"round_dishes,omitempty" jsonschema:"round baking dishes, 0–9"`
	LoafDishes      *int           `json:"loaf_dishes,omitempty" jsonschema:"loaf tins, 0–9"`
	MuffinCups      *int           `json:"muffin_cups,omitempty" jsonschema:"muffin cups in all pans together, 0–96"`
	FreezerCapacity *int           `json:"freezer_capacity,omitempty" jsonschema:"how many packs fit in the freezer, 0–200"`
	VacuumSealer    *bool          `json:"vacuum_sealer,omitempty"`
	Items           *[]string      `json:"items,omitempty" jsonschema:"the FULL new list of appliances and small tools (codes with field items from get_kitchen_equipment): it replaces the old list, so read it first and pass everything the home has"`
	Clear           []string       `json:"clear,omitempty" jsonschema:"names of fields to set back to unknown, e.g. [\"oven\"]; null in a field changes nothing"`
}

// equipmentFields — поля листа, которые можно вернуть в «не знаем».
var equipmentFields = []string{"burners", "pans", "saute_pans", "pots", "max_pot_l", "oven", "trays", "deep_dishes", "round_dishes",
	"loaf_dishes", "muffin_cups", "freezer_capacity", "vacuum_sealer", "items"}

// body — только переданные поля; Clear — null.
func (in equipmentInput) body() (map[string]any, *toolError) {
	clear := in.Clear
	in.Clear = nil
	raw, _ := json.Marshal(in)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	if p, ok := out["pans"].(map[string]any); ok && len(p) == 0 {
		delete(out, "pans")
	}
	for _, f := range clear {
		if !slices.Contains(equipmentFields, f) {
			return nil, &toolError{Code: "bad_input", Message: "clear: unknown field " + f, Details: map[string]any{"fields": equipmentFields}}
		}
		if out[f] != nil {
			return nil, &toolError{Code: "bad_input", Message: "Pass " + f + " either as a value or in clear, not both."}
		}
		out[f] = nil
	}
	if len(out) == 0 {
		return nil, &toolError{Code: "bad_input", Message: "Pass at least one field to change."}
	}
	return out, nil
}

// wareNames — вещи по-английски и поле листа, где на них отвечают.
var wareNames = map[string][2]string{
	kitchen.Pan: {"frying pan", "pans"}, kitchen.SautePan: {"saute pan", "saute_pans"}, kitchen.Pot: {"pot", "pots"},
	kitchen.Oven: {"oven", "oven"}, kitchen.Tray: {"baking tray", "trays"}, kitchen.DeepDish: {"deep baking dish", "deep_dishes"},
	kitchen.RoundDish: {"round baking dish", "round_dishes"}, kitchen.LoafDish: {"loaf tin", "loaf_dishes"},
	kitchen.MuffinPan: {"muffin pan", "muffin_cups"}, kitchen.VacuumSealer: {"vacuum sealer", "vacuum_sealer"},
	kitchen.SlowCooker: {"slow cooker", "items"}, kitchen.MeatGrinder: {"meat grinder", "items"},
	kitchen.HandBlender: {"hand (immersion) blender", "items"}, kitchen.Blender: {"blender with a jug", "items"},
	kitchen.FoodProcessor: {"food processor", "items"}, kitchen.Mixer: {"mixer", "items"}, kitchen.AirFryer: {"air fryer", "items"},
	kitchen.WaffleMaker: {"waffle maker", "items"}, kitchen.Microwave: {"microwave", "items"}, kitchen.Dishwasher: {"dishwasher", "items"},
	kitchen.Scale: {"kitchen scale", "items"}, kitchen.FoodThermometer: {"food thermometer", "items"}, kitchen.Whisk: {"whisk", "items"},
	kitchen.Steamer: {"steamer", "items"}, kitchen.Colander: {"colander", "items"}, kitchen.Grater: {"grater", "items"},
	kitchen.FreezerTrays: {"freezer trays", "items"},
}

type wareCode struct {
	Code  string `json:"code"`
	Name  string `json:"name"`
	Field string `json:"field"`
}

func wareCodes() []wareCode {
	out := []wareCode{}
	for _, c := range kitchen.Codes() {
		out = append(out, wareCode{c, wareNames[c][0], wareNames[c][1]})
	}
	return out
}

func (s *srv) addKitchenTools(reg *registry) {
	tool(reg, planRights, &mcp.Tool{Name: "get_kitchen_equipment", Annotations: readOnly("Kitchen equipment"),
		Description: "What cookware and appliances the home has. filled false — the user hasn't filled it in: ask them. In equipment null means not answered (it is not zero and not \"no\"); items lists the appliances and small tools the home has. codes — every code with its name and the field where it is answered; the same codes are used in a recipe's needs and batch vessels."},
		func(w *who, _ noInput) *mcp.CallToolResult {
			var out map[string]any
			if e := s.call(w, "GET", "/admin/api/kitchen-equipment", nil, &out); e != nil {
				return ref(e)
			}
			out["codes"] = wareCodes()
			return jsonResult(out)
		})

	tool(reg, planRights, &mcp.Tool{Name: "set_kitchen_equipment", Annotations: writes("Change the kitchen equipment", true),
		Description: "Record what cookware and appliances the home has: only the fields you pass change. Use only what the user told you, never a guess; read get_kitchen_equipment first and tell the user what you will change. Unapproved week plans swap dishes the kitchen can't cook at once; approved weeks stay. The answer has hidden (recipes the app won't pick by itself, before and after) and recheck: planned cooking-ahead batches the change concerns, with to — the quantity that would fit. Quantities are not recalculated: ask the user, then update_prep recalculate."},
		func(w *who, in equipmentInput) *mcp.CallToolResult {
			body, e := in.body()
			if e != nil {
				return ref(e)
			}
			var out map[string]any
			if e := s.call(w, "PUT", "/admin/api/kitchen-equipment", map[string]any{"equipment": body}, &out); e != nil {
				return kitchenErr(e)
			}
			return jsonResult(out)
		})
}

// kitchenErr — отказ проверки посуды и меток: к неизвестной вещи — список кодов.
func kitchenErr(e *toolError) *mcp.CallToolResult {
	switch e.Code {
	case kitchen.BadEquipment, kitchen.BadNeeds:
		if e.Details == nil {
			e.Details = map[string]any{}
		}
		e.Details["codes"] = kitchen.Codes()
	}
	return errResult(*e)
}

// missingOf — чего на кухне нет для рецептов ids: только те, кому чего-то не хватает.
func (s *srv) missingOf(w *who, ids ...uint) map[uint]kitchen.Needs {
	out := map[uint]kitchen.Needs{}
	if len(ids) == 0 {
		return out
	}
	var rs []models.Recipe
	s.db.Select("id", "needs").Where("organization_id = ? AND id IN ? AND needs IS NOT NULL", w.orgID, ids).Find(&rs)
	if len(rs) == 0 {
		return out
	}
	k := models.LoadKitchen(s.db, w.orgID)
	for _, r := range rs {
		if m := k.Missing(r.Needs); len(m) > 0 {
			out[r.ID] = m
		}
	}
	return out
}

// ── «Что нужно» в правке рецептов ───────────────────────────────────────────

// needsOf — метки рецептов до правки, для события; правка меток не касается — nil.
func (s *srv) needsOf(w *who, in ...updateInput) map[uint]kitchen.Needs {
	ids := []uint{}
	for _, x := range in {
		if x.Needs != nil || x.ClearNeeds {
			ids = append(ids, x.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var rs []models.Recipe
	s.db.Select("id", "needs").Where("organization_id = ? AND id IN ?", w.orgID, ids).Find(&rs)
	out := map[uint]kitchen.Needs{}
	for _, r := range rs {
		out[r.ID] = r.Needs
	}
	return out
}

// needsChanged — скольким рецептам правка записала другие метки (снятые не в счёт, как у приложения).
func needsChanged(before map[uint]kitchen.Needs, rs []models.Recipe) (n recipestore.NeedsSet) {
	for _, r := range rs {
		was, asked := before[r.ID]
		switch {
		case !asked || r.Needs == nil || reflect.DeepEqual(was, r.Needs):
		case len(r.Needs) == 0:
			n.None++
		default:
			n.Some++
		}
	}
	return n
}

// needsSet — событие recipe_needs_set, одно на вызов, как у приложения (handlers.needsSet), from: mcp.
func (s *srv) needsSet(w *who, n recipestore.NeedsSet) {
	if TrackEvent == nil || n.Some+n.None == 0 {
		return
	}
	kind := "none"
	if n.Some > 0 {
		kind = "some"
	}
	TrackEvent(s.db, w.userID, w.orgID, "recipe_needs_set", map[string]any{"kind": kind, "from": "mcp", "count": n.Some + n.None})
}

// rawOf — объект из параметра как JSON для проверки; clear — null (убрать); не передали — nil (не трогаем).
func rawOf(v *map[string]any, clear bool) json.RawMessage {
	if clear {
		return json.RawMessage("null")
	}
	if v == nil {
		return nil
	}
	b, _ := json.Marshal(*v)
	return b
}
