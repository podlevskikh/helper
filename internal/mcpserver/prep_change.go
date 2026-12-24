package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Правки дня готовки впрок в update_prep: количество, выбор посуды, пересчёт, перенос и отмена (контракт §4, §9). Всё —
// ручками приложения. Перемену утверждённой недели и отмену дня сначала показываем человеку (needs_confirmation).

// prepMessages — отказы этих правок словами для ИИ; коды — как у приложения.
var prepMessages = map[string]string{
	"answered":     "This cooking is already cooked or marked: its quantity can't be changed.",
	"already_done": "Something of this day is already cooked or marked: the day can't be moved or cancelled.",
	"fit_changed":  "The cookware or the quantity changed since you read it. Read get_prep again and offer the options it has now.",
	"bad_choice":   "choice: reduce, two_pots, buy_pot or keep, one of the codes in fit.options of get_prep.",
	"bad_parts":    "The quantity doesn't fit: up to 12 packs and parts in one cooking, pack_servings in halves, and at least one pack or meal.",
	"bad_place":    "place: freezer or fridge.",
	"bad_date":     "date: a day of the same week, YYYY-MM-DD; see get_prep with days: true.",
	"bad_time":     "time: HH:MM; a day with a set time can't lose it.",
	"bad_item":     "item is required: the pot's name with its litres, in the language of the home.",
	"op_reused":    "This request_id was used for something else, use a new one.",
}

// closedDays — почему день закрыт для готовки впрок (409 day_closed).
var closedDays = map[string]string{
	"passed":     "that day or time has passed",
	"day_off":    "nobody works that day",
	"after_meal": "a meal that needs this food comes earlier",
	"has_prep":   "that day already has a cooking-ahead session",
}

func prepErr(e *toolError) *mcp.CallToolResult {
	if m, ok := prepMessages[e.Code]; ok {
		e.Message = m
		return errResult(*e)
	}
	if e.Code == "day_closed" {
		reason, _ := e.Details["reason"].(string)
		if why := closedDays[reason]; why != "" {
			e.Message = "The day can't be chosen: " + why + ". See the open days in get_prep with days: true."
		}
		return errResult(*e)
	}
	return cookErr(e)
}

// prepTask — день готовки впрок этого дома.
func (s *srv) prepTask(w *who, id uint) (time.Time, *toolError) {
	t, d, e := s.task(w, id)
	if e == nil && t.TaskType != models.TaskPrep {
		e = &toolError{Code: "not_found", Message: fmt.Sprintf("Task %d is not a cooking-ahead session of this home.", id)}
	}
	return d, e
}

// prepCooking — готовка дня впрок такой, какой её показывает get_prep: по ней ИИ говорит с человеком, она же держит
// подтверждение (изменилась — подтверждать заново).
type prepCooking struct {
	ID           uint          `json:"id"`
	RecipeName   string        `json:"recipe_name"`
	Total        models.Halves `json:"total"`
	State        string        `json:"state"`
	Packs        int           `json:"packs"`
	PackServings models.Halves `json:"pack_servings"`
	Place        string        `json:"place"`
	Fit          *kitchen.Fit  `json:"fit"`
	date         time.Time
}

func (c prepCooking) now() map[string]any {
	return map[string]any{"packs": c.Packs, "pack_servings": c.PackServings, "place": c.Place, "total": c.Total}
}

func (s *srv) prepCooking(w *who, id uint) (*prepCooking, *toolError) {
	none := &toolError{Code: "not_found", Message: fmt.Sprintf("There is no cooking-ahead cooking %d in this home.", id)}
	var ck models.Cook
	if err := s.db.Select("id", "task_id").Where("organization_id = ? AND prep", w.orgID).Limit(1).Find(&ck, id).Error; err != nil {
		return nil, &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
	}
	if ck.ID == 0 {
		return nil, none
	}
	d, e := s.prepTask(w, ck.TaskID)
	if e != nil {
		return nil, e
	}
	var day struct {
		Cooks []prepCooking `json:"cooks"`
	}
	if e := s.call(w, "GET", fmt.Sprintf("/admin/api/tasks/%d/prep", ck.TaskID), nil, &day); e != nil {
		return nil, e
	}
	for _, c := range day.Cooks {
		if c.ID == id {
			c.date = clock.Day(d)
			return &c, nil
		}
	}
	return nil, none
}

// planned — день в неделе утверждённого плана.
func (s *srv) planned(w *who, d time.Time) (bool, *toolError) {
	row, err := plans.Covering(s.db, w.orgID, d)
	if err != nil {
		return false, &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
	}
	return row != nil, nil
}

// askPrep — первый шаг правки: что было и что станет. nil — код верный, можно делать.
func (s *srv) askPrep(w *who, token string, args []any, summary map[string]any, message string) *mcp.CallToolResult {
	if token == "" {
		return s.needsConfirmation(w, "update_prep", args, summary, message)
	}
	if !s.confirms.take(token, w.grantID, "update_prep", args, time.Now()) {
		return errResult(confirmationExpired)
	}
	return nil
}

// changePrep — новые действия update_prep; ok=false — действие не отсюда.
func (s *srv) changePrep(w *who, in updatePrepInput) (res *mcp.CallToolResult, ok bool) {
	do := map[string]func(*who, updatePrepInput) *mcp.CallToolResult{"set_quantity": s.setPrepQuantity, "fit_choice": s.setPrepFit,
		"recalculate": s.recalculatePrep, "move": s.movePrep, "cancel_day": s.cancelPrep}[in.Action]
	if do == nil {
		return nil, false
	}
	return do(w, in), true
}

func (s *srv) sendPrep(w *who, method, path string, body any) *mcp.CallToolResult {
	var out map[string]any
	if e := s.call(w, method, path, body, &out); e != nil {
		return prepErr(e)
	}
	return jsonResult(out)
}

func (s *srv) setPrepQuantity(w *who, in updatePrepInput) *mcp.CallToolResult {
	body := map[string]any{}
	if in.Packs != nil {
		body["packs"] = *in.Packs
	}
	if in.PackServings != nil {
		if _, ok := halves(*in.PackServings); !ok {
			return bad("pack_servings: in halves (0.5 steps)")
		}
		body["pack_servings"] = *in.PackServings
	}
	if in.Place != "" {
		body["place"] = in.Place
	}
	if len(body) == 0 {
		return bad("Pass packs, pack_servings or place for set_quantity.")
	}
	return s.changeCooking(w, in, "", body, body)
}

func (s *srv) setPrepFit(w *who, in updatePrepInput) *mcp.CallToolResult {
	body := map[string]any{"choice": in.Choice}
	if in.Choice == kitchen.ChoiceBuyPot {
		if !hasAny(w.rights, shoppingRights) { // пункт встаёт в список покупок
			return errResult(toolError{Code: "no_permission", Message: "buy_pot adds the pot to the shopping list, and this connection has no right to the shopping list. The user can allow it in the app (AI apps) or add the pot there."})
		}
		if b := badRequestID(in.RequestID); b != nil {
			return b
		}
		body["item"], body["quantity"], body["client_id"] = in.Item, in.Quantity, opID(w, in.RequestID, in.Action, in.CookID, in.Item, in.Quantity)
	}
	if in.Choice != kitchen.ChoiceReduce { // состав дня не меняется — спрашивать не о чем
		return s.sendPrep(w, "PUT", fmt.Sprintf("/admin/api/prep-cooks/%d/fit", in.CookID), body)
	}
	return s.changeCooking(w, in, "/fit", body, nil)
}

// changeCooking — правка количества готовки. will — что станет; nil — вариант «меньше порций» из fit.
func (s *srv) changeCooking(w *who, in updatePrepInput, path string, body, will map[string]any) *mcp.CallToolResult {
	c, e := s.prepCooking(w, in.CookID)
	if e != nil {
		return prepErr(e)
	}
	planned, e := s.planned(w, c.date)
	if e != nil {
		return ref(e)
	}
	if planned {
		if will == nil {
			var o *kitchen.Option
			if c.Fit != nil {
				o = c.Fit.Option(in.Choice)
			}
			if o == nil {
				return prepErr(&toolError{Code: "fit_changed"})
			}
			will = map[string]any{"packs": o.Packs, "pack_servings": o.PackServings, "total": o.Total}
		}
		if r := s.askPrep(w, in.ConfirmToken, []any{in.Action, in.CookID, body, c.now()}, map[string]any{"date": c.date.Format(dateFmt),
			"dish": c.RecipeName, "now": c.now(), "will": will}, "The quantity of a cooking in the approved week will change."); r != nil {
			return r
		}
	}
	return s.sendPrep(w, "PUT", fmt.Sprintf("/admin/api/prep-cooks/%d%s", in.CookID, path), body)
}

func (s *srv) recalculatePrep(w *who, in updatePrepInput) *mcp.CallToolResult {
	if len(in.CookIDs) == 0 || len(in.CookIDs) > 100 {
		return bad("cook_ids is required for recalculate: cook_id of the lines in recheck, up to 100")
	}
	in.CookIDs = slices.Compact(slices.Sorted(slices.Values(in.CookIDs))) // каждый номер — отдельное чтение дня
	list, state, ask := []map[string]any{}, []any{}, false
	for _, id := range in.CookIDs {
		c, e := s.prepCooking(w, id)
		if e != nil {
			return prepErr(e)
		}
		planned, e := s.planned(w, c.date)
		if e != nil {
			return ref(e)
		}
		ask = ask || planned
		state = append(state, id, c.now())
		list = append(list, map[string]any{"cook_id": id, "date": c.date.Format(dateFmt), "dish": c.RecipeName, "now": c.now()})
	}
	if ask {
		if r := s.askPrep(w, in.ConfirmToken, []any{in.Action, state}, map[string]any{"cookings": list,
			"will": "each quantity becomes what fits the cookware, at most what was planned at first (to in recheck)"},
			"Quantities of cookings in the approved week will change."); r != nil {
			return r
		}
	}
	return s.sendPrep(w, "POST", "/admin/api/kitchen-equipment/recalculate", map[string]any{"cook_ids": in.CookIDs})
}

func (s *srv) movePrep(w *who, in updatePrepInput) *mcp.CallToolResult {
	from, e := s.prepTask(w, in.TaskID)
	if e != nil {
		return ref(e)
	}
	if _, err := time.Parse(dateFmt, in.Date); err != nil {
		return prepErr(&toolError{Code: "bad_date"})
	}
	body := map[string]any{"date": in.Date}
	if in.Time != nil {
		body["time"] = *in.Time
	}
	// Закрытый день говорим сразу, а не после согласия человека.
	days, e := s.prepDays(w, in.TaskID, in.Time)
	if e != nil {
		return prepErr(e)
	}
	for _, d := range days.Days {
		if d.Date == in.Date && !d.Open {
			return prepErr(&toolError{Code: "day_closed", Details: map[string]any{"reason": d.Reason}})
		}
	}
	planned, e := s.planned(w, from)
	if e != nil {
		return ref(e)
	}
	if planned {
		if r := s.askPrep(w, in.ConfirmToken, []any{in.Action, in.TaskID, body, from.Format(dateFmt), days.At}, map[string]any{
			"from": map[string]any{"date": from.Format(dateFmt), "time": days.At}, "to": body},
			"A cooking-ahead day of the approved week will move."); r != nil {
			return r
		}
	}
	if b := s.limited(w, limitPlans); b != nil {
		return b
	}
	return s.sendPrep(w, "POST", fmt.Sprintf("/admin/api/tasks/%d/prep/move", in.TaskID), body)
}

func (s *srv) cancelPrep(w *who, in updatePrepInput) *mcp.CallToolResult {
	d, e := s.prepTask(w, in.TaskID)
	if e != nil {
		return ref(e)
	}
	var day struct {
		Cooks []prepCooking `json:"cooks"`
	}
	if e := s.call(w, "GET", fmt.Sprintf("/admin/api/tasks/%d/prep", in.TaskID), nil, &day); e != nil {
		return prepErr(e)
	}
	dishes, state := []map[string]any{}, []any{}
	for _, c := range day.Cooks {
		dishes = append(dishes, map[string]any{"dish": c.RecipeName, "total": c.Total})
		state = append(state, c.ID, c.State, c.now())
	}
	if r := s.askPrep(w, in.ConfirmToken, []any{in.Action, in.TaskID, d.Format(dateFmt), state}, map[string]any{"date": d.Format(dateFmt),
		"cookings": dishes, "will": "the day and all its cookings are cancelled; the meals that waited for this food get other dishes, whose products are not added to the shopping list by themselves"},
		"The cooking-ahead day will be cancelled."); r != nil {
		return r
	}
	if b := s.limited(w, limitPlans); b != nil {
		return b
	}
	return s.sendPrep(w, "POST", fmt.Sprintf("/admin/api/tasks/%d/prep/cancel", in.TaskID), nil)
}

// prepDaysOut — куда можно перенести готовку впрок.
type prepDaysOut struct {
	Date string `json:"date"`
	At   string `json:"time"`
	Days []struct {
		Date   string `json:"date"`
		Open   bool   `json:"open"`
		Reason string `json:"reason,omitempty"`
	} `json:"days"`
}

func (s *srv) prepDays(w *who, task uint, at *string) (out prepDaysOut, e *toolError) {
	path := fmt.Sprintf("/admin/api/tasks/%d/prep/days", task)
	if at != nil {
		path += "?" + url.Values{"time": {*at}}.Encode()
	}
	e = s.call(w, "GET", path, nil, &out)
	return out, e
}

// ── Правила «Кухни»: прежние поля ───────────────────────────────────────────

// oldRules — настройки, которых в приложении больше нет: в описании их не видно, от прежних клиентов принимаем.
var oldRules = []string{"fresh_dinners", "refusal_weeks", "kid_simple_days"}

// rulesFields — поля без методов: UnmarshalJSON не зовёт сам себя.
type rulesFields rulesInput

// UnmarshalJSON — схема пропускает прежние поля, поэтому незнакомое ловим здесь.
func (in *rulesInput) UnmarshalJSON(raw []byte) error {
	return strictJSON(raw, (*rulesFields)(in))
}

var _ json.Unmarshaler = (*rulesInput)(nil)

func strictJSON(raw []byte, to any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(to)
}

// rulesSchema — параметры set_kitchen_rules без прежних полей.
func rulesSchema() *jsonschema.Schema {
	sch, err := jsonschema.For[rulesFields](nil)
	if err != nil {
		panic(err) // схема собирается из типа: ошибка видна при первом же запуске
	}
	for _, f := range oldRules {
		delete(sch.Properties, f)
	}
	sch.PropertyOrder = slices.DeleteFunc(sch.PropertyOrder, func(f string) bool { return slices.Contains(oldRules, f) })
	sch.AdditionalProperties = nil
	return sch
}
