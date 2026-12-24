package mcpserver

import (
	"fmt"
	"time"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// План недели, правила «Кухни» (задача 12 автоплана, PRD 6.5–6.7, 9). Всё — через ручки приложения (/week-plans,
// /kitchen-rules): та же роль (собрать, править, утвердить — manage_routines), те же проверки и сверка планов.
// Причины — коды ядра без имён; номера людей — только с правом, которое людей показывает (peopleRights).

var planRights = menuRights // «Рецепты и меню» (kitchen)

const instructionsPlan = `Week plan (when autoplan is on in get_kitchen_rules): the app builds the menu of a week itself — who eats what, what is cooked on prep days, what comes from the stock. Days of a week without an approved plan wait for it (waiting_plan). get_week_plan shows the draft and the approved plan: slots (a meal's dish and its source: cook — cooked for this meal, part — part of another cooking, pack — from the stock, nocook, none), cookings with their parts and packs, minutes per day and warnings. Reasons and warnings are codes with parameters: explain them in the user's words.
build_week_plan builds or rebuilds a draft; edit_week_plan replaces or pins a dish of a slot (replacing a dish of a meal already in the day changes that day too); approve_week_plan puts the plan into the days after the user agrees. Approving never adds products to the shopping list: offer get_menu_products, and never add them without the user's yes.
Rules (get_kitchen_rules, set_kitchen_rules): daily cooking budget, kid packs buffer, when the plan is built and approved, and approve_auto: false — the app builds the plan but only the user approves it.`

// planShopping — что сказать про список покупок после утверждения (SHOP-48: сам он не растёт).
// Решение владелицы 21.12.2026: продукты не попадают в список сразу после утверждения — человек добавляет их сам.
const planShopping = "not changed: approving never adds products. Offer the products for these days (get_menu_products), but never add them without the user's yes: add_menu_to_shopping first shows what it will add and asks for confirmation."

type weekInput struct {
	Week string `json:"week,omitempty" jsonschema:"any date of the week, YYYY-MM-DD; empty — next week"`
}

type buildPlanInput struct {
	Week         string `json:"week" jsonschema:"any date of the week, YYYY-MM-DD (this week up to 4 weeks ahead)"`
	Version      int    `json:"version" jsonschema:"version of the plan you read with get_week_plan: the draft, if none — the approved one; 0 — the week has no plan"`
	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

// slotKey — ключ слота ровно как в get_week_plan (slots[].key).
type slotKey struct {
	RoutineID uint   `json:"routine_id"`
	Date      string `json:"date"`
	Time      string `json:"time"`
	Position  int    `json:"position"`
}

type editPlanInput struct {
	PlanID   uint     `json:"plan_id" jsonschema:"id of the draft or the approved plan from get_week_plan"`
	Version  int      `json:"version" jsonschema:"its version from get_week_plan"`
	Action   string   `json:"action" jsonschema:"replace (another recipe in the slot), pin (keep the slot's dish when rebuilding), unpin, prep_move or prep_rebuild (answer to pending prep_missed: move the prep day to move_to, or rebuild the plan without it), discard (a draft next to the approved plan of the same week: drop the draft, the approved plan stays as it is)"`
	Slot     *slotKey `json:"slot,omitempty" jsonschema:"for replace, pin, unpin: the slot's key from get_week_plan"`
	RecipeID uint     `json:"recipe_id,omitempty" jsonschema:"for replace: a recipe of the home of a fitting dish type (find_recipes)"`
	// Ответ на «День заготовки не состоялся» (pending prep_missed).
	RoutineID    uint   `json:"routine_id,omitempty" jsonschema:"for prep_move and prep_rebuild: routine_id of the pending question"`
	Date         string `json:"date,omitempty" jsonschema:"for prep_move and prep_rebuild: date of the pending question"`
	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

type approvePlanInput struct {
	PlanID       uint   `json:"plan_id" jsonschema:"id of the draft from get_week_plan"`
	Version      int    `json:"version" jsonschema:"its version from get_week_plan"`
	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

type rulesInput struct {
	Autoplan        *bool   `json:"autoplan,omitempty" jsonschema:"true — the app plans the weeks; false — days pick dishes themselves as before"`
	BudgetMin       *int    `json:"budget_min,omitempty" jsonschema:"hands-on cooking minutes on a usual day, 10–600"`
	FreshDinners    *int    `json:"fresh_dinners,omitempty"` // прежнее, см. oldRules
	AdultMaxRepeats *int    `json:"adult_max_repeats,omitempty" jsonschema:"not used since 16.12.2026: variety is automatic (the same dish is not repeated close together); kept for old clients"`
	KidMaxRepeats   *int    `json:"kid_max_repeats,omitempty" jsonschema:"not used since 16.12.2026: variety is automatic; kept for old clients"`
	KidBuffer       *int    `json:"kid_buffer,omitempty" jsonschema:"spare kid packs in the freezer, 0–10"`
	RefusalWeeks    *int    `json:"refusal_weeks,omitempty"` // прежнее, см. oldRules
	BuildWeekday    *int    `json:"build_weekday,omitempty" jsonschema:"day the next week's plan is built: 0 Sunday … 6 Saturday"`
	BuildAt         *string `json:"build_at,omitempty" jsonschema:"HH:MM in the home"`
	ApproveAuto     *bool   `json:"approve_auto,omitempty" jsonschema:"true — the plan is approved by itself at approve_weekday, approve_at if nobody did it; false — only the user approves"`
	ApproveWeekday  *int    `json:"approve_weekday,omitempty" jsonschema:"day the plan is approved by itself if nobody did: 0 Sunday … 6 Saturday"`
	ApproveAt       *string `json:"approve_at,omitempty" jsonschema:"HH:MM in the home"`
	KidSimpleDays   *int    `json:"kid_simple_days,omitempty"` // прежнее, см. oldRules
	ConfirmToken    string  `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

// weekArg — дата недели из параметра (пусто — следующая неделя, как у приложения).
func weekArg(raw string) (string, *toolError) {
	if raw == "" {
		return "", nil
	}
	d, err := time.Parse(dateFmt, raw)
	if err != nil {
		return "", &toolError{Code: "bad_input", Message: "week: YYYY-MM-DD"}
	}
	return plans.Monday(d).Format(dateFmt), nil
}

// scrub — номера людей из ответа плана, если право людей не показывает. Имён в плане и так нет.
func (s *srv) scrub(w *who, v any) {
	if hasAny(w.rights, peopleRights) {
		return
	}
	switch x := v.(type) {
	case []any:
		for _, y := range x {
			s.scrub(w, y)
		}
	case map[string]any:
		delete(x, "person_id")
		for _, y := range x {
			s.scrub(w, y)
		}
	}
}

// weekPlans — черновик и утверждённый план недели, как их отдаёт приложение.
func (s *srv) weekPlans(w *who, week string) (map[string]any, *toolError) {
	var out map[string]any
	if e := s.call(w, "GET", "/admin/api/week-plans?week="+week, nil, &out); e != nil {
		return nil, e
	}
	s.scrub(w, out)
	return out, nil
}

// planResult — ответ с планом.
func (s *srv) planResult(w *who, plan map[string]any, more map[string]any) *mcp.CallToolResult {
	s.scrub(w, plan)
	out := map[string]any{"plan": plan}
	for k, v := range more {
		out[k] = v
	}
	return jsonResult(out)
}

// planErr — отказ плана словами для ИИ: что делать дальше.
func planErr(e *toolError) *mcp.CallToolResult {
	switch e.Code {
	case "in_day":
		e.Message = "This dish is part of another cooking in the day: change it there with swap_dish or set_menu (task_id); the plan keeps that choice."
	case "version_conflict":
		e.Message = "The plan has changed since you read it. Read it again with get_week_plan."
	case "plan_stale":
		e.Message = "The days changed since the draft was built. Rebuild it with build_week_plan."
	case "autoplan_off":
		e.Message = "Autoplan is off in this home. It can be turned on with set_kitchen_rules (autoplan: true) if the user wants."
	case "bad_week":
		e.Message = "The week must be this week or up to 4 weeks ahead."
	case "past_week":
		e.Message = "This week has passed."
	case "bad_state":
		e.Message = "This plan can't be changed this way: only a draft is approved, and past meals stay as they are."
	case "salty":
		e.Message = "This is a kid meal: only recipes marked kid_ok (the toddler's portion before salt)."
	case "bad_recipe":
		e.Message = "The recipe doesn't fit the slot: another dish type, removed or not in this home."
	case "not_pinnable":
		e.Message = "Only a dish cooked for this meal can be pinned."
	case "bad_slot":
		e.Message = "There is no such slot in the plan: pass the key exactly as get_week_plan shows it."
	case "no_move":
		e.Message = "The prep day can't be moved: no day fits before the meals that need it. Rebuild instead (prep_rebuild)."
	}
	return errResult(*e)
}

// planRow — план дома по номеру (чужой — нет такого).
func (s *srv) planRow(w *who, id uint) (*plans.Plan, *mcp.CallToolResult) {
	p, err := plans.Load(s.db, w.orgID, id)
	if err != nil {
		return nil, notFound("week plan", id)
	}
	return p, nil
}

// planSummary — что в плане: для подтверждения.
func planSummary(p *plans.Plan) map[string]any {
	prep := map[string]bool{}
	for _, c := range p.Core.Cooks {
		if c.Slot == nil {
			prep[c.Date.String()] = true
		}
	}
	warnings := []string{}
	for _, r := range p.Core.Warnings {
		warnings = append(warnings, r.Code)
	}
	return map[string]any{"week": p.Row.Week.UTC().Format(dateFmt), "meals": len(p.Core.Slots), "cookings": len(p.Core.Cooks),
		"prep_days": len(prep), "warnings": warnings}
}

func (s *srv) addPlanTools(reg *registry) {
	tool(reg, planRights, &mcp.Tool{Name: "get_week_plan", Annotations: readOnly("Week plan"),
		Description: "The week plan: the draft and the approved plan of a week (each may be null), and the kitchen rules. A plan has slots (meal key, time, servings, for_kid, recipe, source: cook / part / pack / nocook / none, fixed, pinned, task_id if the meal is already in the day, reasons; no_kitchen_match — the place is empty because the kitchen has nothing to cook the fitting recipes with, hidden of them), cookings (where and when, how much, parts for other meals, packs for the stock), preps (cooking-ahead days: date, time, task_id, dishes with servings; visible false — the user doesn't see that task), minutes per day against the budget, warnings, needs_rebuild with rebuild reasons and pending questions (prep_missed). Reasons are codes with parameters."},
		func(w *who, in weekInput) *mcp.CallToolResult {
			week, e := weekArg(in.Week)
			if e != nil {
				return ref(e)
			}
			out, e := s.weekPlans(w, week)
			if e != nil {
				return planErr(e)
			}
			out["today"] = s.today(w).Format(dateFmt)
			return jsonResult(out)
		})

	tool(reg, planRights, &mcp.Tool{Name: "build_week_plan", Annotations: writes("Build the week plan", true),
		Description: "Build or rebuild the draft plan of a week (this week up to 4 weeks ahead). Dishes already shown in the days, pinned and cooked stay. Rebuilding a week with an approved plan returns needs_confirmation first; such a draft keeps the approved dishes and fills only new meals, meals at a new time or with other servings, and recipes no longer in the home. If nothing would change from today, no draft is made and the approved plan comes back (state approved). The draft changes nothing in the days until approve_week_plan."},
		func(w *who, in buildPlanInput) *mcp.CallToolResult {
			week, e := weekArg(in.Week)
			if e == nil && week == "" {
				e = &toolError{Code: "bad_input", Message: "week: YYYY-MM-DD"}
			}
			if e != nil {
				return ref(e)
			}
			cur, e := s.weekPlans(w, week)
			if e != nil {
				return planErr(e)
			}
			if approved, ok := cur["approved"].(map[string]any); ok {
				args := []any{week, in.Version}
				if in.ConfirmToken == "" {
					return s.needsConfirmation(w, "build_week_plan", args, map[string]any{"week": week, "approved_version": approved["version"],
						"will": "build a new draft of a week that already has an approved plan; the approved plan stays in the days until the new draft is approved"},
						"The week will be rebuilt.")
				}
				if !s.confirms.take(in.ConfirmToken, w.grantID, "build_week_plan", args, time.Now()) {
					return errResult(confirmationExpired)
				}
			}
			if b := s.limited(w, limitPlans); b != nil {
				return b
			}
			var p map[string]any
			if e := s.call(w, "POST", "/admin/api/week-plans/build", map[string]any{"week": week, "version": in.Version}, &p); e != nil {
				return planErr(e)
			}
			return s.planResult(w, p, nil)
		})

	tool(reg, planRights, &mcp.Tool{Name: "edit_week_plan", Annotations: writes("Change the week plan", true),
		Description: "Change one slot of a plan: replace its recipe (the slot gets pinned; only the cooking it belongs to is rebuilt), pin or unpin it; or answer a pending prep_missed question (prep_move / prep_rebuild). Replacing the dish of a meal already in the day changes the day at once. Changing the approved plan returns needs_confirmation first. discard drops a draft that sits next to the approved plan of the same week (\"keep as it was\"): the approved plan and the days stay as they are; it returns needs_confirmation first. After replace, missing — equipment the new dish needs and the kitchen doesn't have: the dish is set anyway, tell the user."},
		func(w *who, in editPlanInput) *mcp.CallToolResult {
			p, r := s.planRow(w, in.PlanID)
			if r != nil {
				return r
			}
			path, body := fmt.Sprintf("/admin/api/week-plans/%d/edit", p.Row.ID), map[string]any{"version": in.Version, "action": in.Action}
			approved := p.Row.State == models.PlanApproved
			switch in.Action {
			case "replace", "pin", "unpin":
				if in.Slot == nil {
					return bad("slot is required: the key from get_week_plan")
				}
				if in.Action == "replace" && in.RecipeID == 0 {
					return bad("recipe_id is required for replace")
				}
				body["slot"], body["recipe_id"] = in.Slot, in.RecipeID
			case "prep_move", "prep_rebuild":
				d, err := time.Parse(dateFmt, in.Date)
				if err != nil || in.RoutineID == 0 {
					return bad("routine_id and date (YYYY-MM-DD) of the pending prep_missed question are required")
				}
				// Ответ на вопрос меняет утверждённый план недели, какой бы plan_id ни прислали.
				cov, err := plans.Covering(s.db, w.orgID, d)
				if err != nil {
					return dbError()
				}
				approved = approved || cov != nil
				path = fmt.Sprintf("/admin/api/week-plans/%d/prep-missed", p.Row.ID)
				body = map[string]any{"routine_id": in.RoutineID, "date": in.Date, "action": map[string]string{"prep_move": plans.PrepMove, "prep_rebuild": plans.PrepRebuild}[in.Action]}
			case "discard":
				// CR-20: «Оставить как было» — черновик рядом с утверждённым планом уходит, утверждённый как был.
				if p.Row.State != models.PlanDraft {
					return planErr(&toolError{Code: "bad_state"})
				}
				args := []any{in.PlanID, in.Version, in.Action}
				if in.ConfirmToken == "" {
					return s.needsConfirmation(w, "edit_week_plan", args, map[string]any{"plan": planSummary(p), "action": in.Action,
						"will": "drop this draft; the approved plan of the week and the days stay as they are"}, "The draft will be dropped.")
				}
				if !s.confirms.take(in.ConfirmToken, w.grantID, "edit_week_plan", args, time.Now()) {
					return errResult(confirmationExpired)
				}
				if b := s.limited(w, limitPlans); b != nil {
					return b
				}
				var out map[string]any
				if e := s.call(w, "POST", fmt.Sprintf("/admin/api/week-plans/%d/discard", p.Row.ID), map[string]any{"version": in.Version}, &out); e != nil {
					return planErr(e)
				}
				return s.planResult(w, out, map[string]any{"discarded_draft": p.Row.ID})
			default:
				return bad("action: replace, pin, unpin, prep_move, prep_rebuild or discard")
			}
			if approved {
				args := []any{in.PlanID, in.Version, in.Action, in.Slot, in.RecipeID, in.RoutineID, in.Date}
				if in.ConfirmToken == "" {
					return s.needsConfirmation(w, "edit_week_plan", args, map[string]any{"plan": planSummary(p), "action": in.Action,
						"will": "change the approved plan: the days of this week follow it"}, "The approved plan will change.")
				}
				if !s.confirms.take(in.ConfirmToken, w.grantID, "edit_week_plan", args, time.Now()) {
					return errResult(confirmationExpired)
				}
			}
			if b := s.limited(w, limitPlans); b != nil {
				return b
			}
			var out map[string]any
			if e := s.call(w, "POST", path, body, &out); e != nil {
				return planErr(e)
			}
			more := map[string]any{}
			if in.Action == "replace" {
				if m := s.missingOf(w, in.RecipeID)[in.RecipeID]; m != nil {
					more["missing"] = m
				}
			}
			return s.planResult(w, out, more)
		})

	tool(reg, planRights, &mcp.Tool{Name: "approve_week_plan", Annotations: writes("Approve the week plan", true),
		Description: "Approve a draft: its dishes, cookings and prep days go into the days of the week (the previous approved plan of the week is replaced). The first call returns needs_confirmation with what will happen. It never adds products to the shopping list."},
		func(w *who, in approvePlanInput) *mcp.CallToolResult {
			p, r := s.planRow(w, in.PlanID)
			if r != nil {
				return r
			}
			if p.Row.State != models.PlanDraft {
				return planErr(&toolError{Code: "bad_state"})
			}
			if p.Row.Version != in.Version {
				return planErr(&toolError{Code: "version_conflict", Details: map[string]any{"version": p.Row.Version}})
			}
			args := []any{in.PlanID, in.Version}
			if in.ConfirmToken == "" {
				_, approved, err := plans.Week(s.db, w.orgID, p.Row.Week)
				if err != nil {
					return dbError()
				}
				return s.needsConfirmation(w, "approve_week_plan", args, map[string]any{"will_approve": planSummary(p),
					"replaces_approved": approved != nil, "shopping_list": planShopping}, "The plan will go into the days of the week.")
			}
			if !s.confirms.take(in.ConfirmToken, w.grantID, "approve_week_plan", args, time.Now()) {
				return errResult(confirmationExpired)
			}
			if b := s.limited(w, limitPlans); b != nil {
				return b
			}
			var out map[string]any
			if e := s.call(w, "POST", fmt.Sprintf("/admin/api/week-plans/%d/approve", p.Row.ID), map[string]any{"version": in.Version}, &out); e != nil {
				return planErr(e)
			}
			return s.planResult(w, out, map[string]any{"shopping_list": planShopping})
		})

	tool(reg, planRights, &mcp.Tool{Name: "get_kitchen_rules", Annotations: readOnly("Kitchen rules"),
		Description: "The home's kitchen rules for the week plan: autoplan on or off, daily hands-on cooking budget, spare kid packs, when the next week is built and approved (weekday 0 Sunday … 6 Saturday), approve_auto (false — only the user approves the plan)."},
		func(w *who, _ noInput) *mcp.CallToolResult {
			var out map[string]any
			if e := s.call(w, "GET", "/admin/api/kitchen-rules", nil, &out); e != nil {
				return ref(e)
			}
			return jsonResult(out)
		})

	tool(reg, planRights, &mcp.Tool{Name: "set_kitchen_rules", InputSchema: rulesSchema(), Annotations: writes("Change the kitchen rules", true),
		Description: "Change the kitchen rules: only the fields you pass change. Turning autoplan on or off returns needs_confirmation first."},
		func(w *who, in rulesInput) *mcp.CallToolResult { return s.setRules(w, in) })
}

func (s *srv) setRules(w *who, in rulesInput) *mcp.CallToolResult {
	body := map[string]any{}
	for k, v := range map[string]*int{"budget_min": in.BudgetMin, "fresh_dinners": in.FreshDinners, "adult_max_repeats": in.AdultMaxRepeats,
		"kid_max_repeats": in.KidMaxRepeats, "kid_buffer": in.KidBuffer, "refusal_weeks": in.RefusalWeeks, "build_weekday": in.BuildWeekday,
		"approve_weekday": in.ApproveWeekday, "kid_simple_days": in.KidSimpleDays} {
		if v != nil {
			body[k] = *v
		}
	}
	for k, v := range map[string]*string{"build_at": in.BuildAt, "approve_at": in.ApproveAt} {
		if v == nil {
			continue
		}
		if !hhmmRe.MatchString(*v) {
			return bad(k + ": HH:MM")
		}
		body[k] = *v
	}
	for k, v := range map[string]*bool{"autoplan": in.Autoplan, "approve_auto": in.ApproveAuto} {
		if v != nil {
			body[k] = *v
		}
	}
	if len(body) == 0 {
		return bad("Pass at least one rule to change.")
	}
	cur := plans.LoadRules(s.db, w.orgID)
	if in.Autoplan != nil && *in.Autoplan != cur.Autoplan || in.KidSimpleDays != nil {
		args := []any{body, cur}
		if in.ConfirmToken == "" {
			will := []string{}
			if in.Autoplan != nil && *in.Autoplan != cur.Autoplan {
				if *in.Autoplan {
					will = append(will, "autoplan on: days more than 2 days ahead wait for the week plan instead of picking dishes")
				} else {
					will = append(will, "autoplan off: days pick dishes themselves again; plans stay but are not followed")
				}
			}
			if in.KidSimpleDays != nil {
				will = append(will, fmt.Sprintf("the toddler eats simple food (no cooking) for %d days; packs given to those meals go back to the stock", *in.KidSimpleDays))
			}
			return s.needsConfirmation(w, "set_kitchen_rules", args, map[string]any{"will": will}, "The kitchen rules will change.")
		}
		if !s.confirms.take(in.ConfirmToken, w.grantID, "set_kitchen_rules", args, time.Now()) {
			return errResult(confirmationExpired)
		}
	}
	var out map[string]any
	if e := s.call(w, "PUT", "/admin/api/kitchen-rules", body, &out); e != nil {
		if e.Code == "bad_rules" || e.Code == "bad_kid_simple_days" {
			e.Message = "A rule is out of range: budget_min 10–600, kid_buffer 0–10, weekdays 0–6."
		}
		return ref(e)
	}
	return jsonResult(out)
}

// ── План в инструментах меню и задач ───────────────────────────────────────

// dayMinutes — минуты готовки дня по утверждённому плану. perPerson — по людям (с именем: только для права, которое
// людей показывает); иначе одной строкой на день.
func (s *srv) dayMinutes(w *who, d time.Time, perPerson bool) []map[string]any {
	_, p, err := plans.Week(s.db, w.orgID, plans.Monday(d))
	if err != nil || p == nil {
		return nil
	}
	day := d.Format(dateFmt)
	out := []map[string]any{}
	sum := map[string]any{"date": day}
	cook, prep, budget, found := 0, 0, 0, false
	for _, m := range p.Core.Minutes {
		if m.Date.String() != day {
			continue
		}
		if perPerson {
			out = append(out, map[string]any{"date": day, "person": s.person(w, m.PersonID), "cook_min": m.CookMin, "prep_min": m.PrepMin, "budget_min": m.BudgetMin})
			continue
		}
		found, cook, prep, budget = true, cook+m.CookMin, prep+m.PrepMin, max(budget, m.BudgetMin)
	}
	if found {
		sum["cook_min"], sum["prep_min"], sum["budget_min"] = cook, prep, budget
		out = append(out, sum)
	}
	return out
}

// planNote — что стало с утверждённым планом недели после правки еды в дне (PRD 9: «ответ называет, что пересобрано»):
// слот закреплён на выборе человека, или план просит пересборку. nil — у недели нет утверждённого плана.
func (s *srv) planNote(w *who, d time.Time, tasks ...uint) map[string]any {
	if row, err := plans.Covering(s.db, w.orgID, d); err != nil || row == nil {
		return nil
	}
	// Свои записи после ручки (set_menu раскладывает блюда сам) — сверка сразу, а не в следующем цикле.
	plans.SyncDates(s.db, w.orgID, d)
	_, p, err := plans.Week(s.db, w.orgID, plans.Monday(d))
	if err != nil || p == nil {
		return nil
	}
	v, err := plans.ViewOf(s.db, p)
	if err != nil {
		return nil
	}
	mine := map[uint]bool{}
	for _, id := range tasks {
		mine[id] = true
	}
	n, pinned := 0, 0
	for _, sl := range v.Slots {
		if sl.TaskID != 0 && mine[sl.TaskID] {
			n++
			if sl.Pinned {
				pinned++
			}
		}
	}
	out := map[string]any{"plan_id": v.ID, "needs_rebuild": v.NeedsRebuild}
	if n > 0 {
		out["pinned"] = pinned == n
	}
	switch {
	case v.NeedsRebuild:
		codes := []string{}
		for _, r := range v.Rebuild {
			codes = append(codes, r.Code)
		}
		out["rebuild"] = codes
		out["message"] = "The week plan now needs a rebuild (build_week_plan): the days changed against it. Nothing was cancelled."
	case n > 0 && pinned == n:
		out["message"] = "The week plan keeps this choice (pinned): rebuilding the week won't change it."
	}
	return out
}

// planUses — где рецепт стоит в планах недель с сегодняшнего дня (черновики и утверждённые): удаление их пересоберёт.
func (s *srv) planUses(w *who, recipe uint) []string {
	var dates []time.Time
	s.db.Raw(`SELECT DISTINCT d FROM (
			SELECT s.date AS d FROM week_plan_slots s JOIN week_plans p ON p.id = s.week_plan_id
				WHERE p.organization_id = ? AND p.state IN ? AND s.recipe_id = ? AND s.date >= ?
			UNION SELECT c.date FROM week_plan_cooks c JOIN week_plans p ON p.id = c.week_plan_id
				WHERE p.organization_id = ? AND p.state IN ? AND c.recipe_id = ? AND c.date >= ?) x ORDER BY d LIMIT 30`,
		w.orgID, []string{models.PlanDraft, models.PlanApproved}, recipe, s.today(w),
		w.orgID, []string{models.PlanDraft, models.PlanApproved}, recipe, s.today(w)).Scan(&dates)
	out := []string{}
	for _, d := range dates {
		out = append(out, d.Format(dateFmt))
	}
	return out
}

// planDayWarning — еду или день заготовки убирают на день в неделе утверждённого плана (PRD 6.6): что будет с планом.
// nil — плана нет или эти задачи в нём не участвуют.
func (s *srv) planDayWarning(w *who, d time.Time, prep bool) map[string]any {
	if row, err := plans.Covering(s.db, w.orgID, d); err != nil || row == nil {
		return nil
	}
	if prep {
		return map[string]any{"code": "week_plan_prep_missed", "date": d.Format(dateFmt),
			"message": "This prep day is in the approved week plan: its cooking is not cancelled. The owner is asked to move it or rebuild the plan (edit_week_plan prep_move / prep_rebuild); without an answer in 2 hours it is moved, or the plan is rebuilt, by itself."}
	}
	return map[string]any{"code": "week_plan_slot", "date": d.Format(dateFmt),
		"message": "This meal is in the approved week plan: the plan drops it by itself and adjusts the cooking that fed it; the other meals stay as they are."}
}

// mealPlanWarning — предупреждение плана, если эту еду убирают на день; не еда — nil.
func (s *srv) mealPlanWarning(w *who, r *models.Routine, d time.Time) map[string]any {
	if r.Kind != models.RoutineFood {
		return nil
	}
	return s.planDayWarning(w, d, false)
}
