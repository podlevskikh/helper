package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"time"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/oauth"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/recipestore"
	"podlevskikh/awesomeProject/internal/shopping"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// «Рецепты и меню»: меню по дням, порции, замена блюда, меню руками, удаление рецепта. Кто готовит, здесь не видно.
// Случайный подбор не выключаем: он заполняет то, что не поставили руками.

var menuRights = []string{oauth.RightKitchen}

const instructionsMenu = `Menu: the app picks dishes itself (or follows the approved week plan); you can replace a dish for a day (swap_dish) or set the dishes of meals by hand (set_menu) for the next 7 days. Use recipes of the home (find_recipes). A dish's source tells where it comes from: cook (cooked for this meal), part (cooked earlier for several meals), pack (from the stock). The shopping list only shrinks by itself (a removed dish, fewer servings); products of new dishes and bigger servings are added only by add_menu_to_shopping, after the user agrees — a change that needs them returns shopping.`

const (
	maxMenuMeals = 21
	askMenuMeals = 5
)

type dishView struct {
	RecipeID uint          `json:"recipe_id"`
	Name     string        `json:"name"`
	Servings models.Halves `json:"servings"`
	Kcal     int           `json:"kcal_per_serving,omitempty"` // калорийность одной порции, если указана
	Instead  string        `json:"instead_of,omitempty"`       // что стояло до замены
	// Source — откуда блюдо (PRD 9): cook — готовят в этой еде, part — часть другой готовки, pack — пакет из запаса.
	Source     string `json:"source"`
	BeforeSalt bool   `json:"before_salt,omitempty"` // часть малышу: отложить до соли
	// Missing — чего на кухне нет для блюда (kitchen.Missing).
	Missing kitchen.Needs `json:"missing,omitempty"`
	Twice   *twice        `json:"cooked_for_two_times,omitempty"`
	// Готовка кормит до трёх еды: остальные части, кроме cooked_for_two_times.
	MoreParts []*twice `json:"more_parts,omitempty"`
}

// twice — блюдо «на два раза»: здесь готовят и на другой день (cook) или здесь готовое, только разогреть (ready).
// Place: now — тот же день, сразу; fridge — назавтра; freezer — дольше. BeforeSalt — часть малышу, отложить до соли.
type twice struct {
	Role       string `json:"role"`
	CookOn     string `json:"cook_on"`
	EatOn      string `json:"second_part_on"`
	EatMeal    string `json:"second_part_meal,omitempty"`
	Place      string `json:"place"`
	BeforeSalt bool   `json:"before_salt,omitempty"`
	Cooked     bool   `json:"already_cooked"`
	BatchID    uint   `json:"-"`
	Pack       bool   `json:"-"` // пакет запаса, а не часть «на несколько раз»
}

type mealView struct {
	TaskID   uint          `json:"task_id"`
	Date     string        `json:"date"`
	Meal     string        `json:"meal"`
	Time     string        `json:"time,omitempty"`
	Servings models.Halves `json:"servings"`
	Usual    models.Halves `json:"usual_servings,omitempty"`
	ForKid   bool          `json:"for_kid,omitempty"` // еда «для малыша»
	// ReadyBy — «готово к» (ЧЧ:ММ): часть этой готовки нужна раньше, в тот же день (задача 04).
	ReadyBy string `json:"ready_by,omitempty"`
	// WaitingPlan — блюд нет: автоплан включён, день ждёт план недели (PRD 6.1).
	WaitingPlan bool `json:"waiting_plan,omitempty"`
	// EmptyReason — почему место пустое: no_kitchen_match — подходящие рецепты есть, посуды для них нет.
	EmptyReason string     `json:"empty_reason,omitempty"`
	Dishes      []dishView `json:"dishes"`
	// Bases — готовые основы, отложенные для блюд этой еды: такое блюдо собирают из них.
	Bases   []models.MealBase `json:"bases,omitempty"`
	Done    bool              `json:"done"`
	Version string            `json:"version"`
}

func mealVersion(t models.ScheduleTask) string {
	ids := []uint{}
	for _, r := range menu.TaskRecipes(t) {
		ids = append(ids, r.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	parties := []string{}
	for _, b := range t.Batches {
		parties = append(parties, fmt.Sprint(b.ID, b.Role, b.State))
	}
	return hashOf(t.ID, t.ScheduleID, t.Completed, t.Servings, ids, parties)[:12]
}

func viewMeal(t models.ScheduleTask, date string) mealView {
	v := mealView{TaskID: t.ID, Date: date, Meal: menu.MealLabel(t.Title), Time: t.Time, Servings: t.Servings, Usual: t.UsualServings, ForKid: t.ForKid,
		ReadyBy: t.ReadyBy, EmptyReason: t.EmptyReason, Bases: t.Bases, Done: t.Completed, Dishes: []dishView{}, Version: mealVersion(t)}
	if v.Servings <= 0 {
		v.Servings = t.UsualServings
	}
	own, missing := map[uint]models.Halves{}, map[uint]kitchen.Needs{}
	for _, d := range t.Dishes {
		if d.RecipeID != nil {
			own[*d.RecipeID], missing[*d.RecipeID] = d.Servings, d.Missing
		}
	}
	for _, r := range menu.TaskRecipes(t) {
		d := dishView{RecipeID: r.ID, Name: r.Name, Servings: own[r.ID], Kcal: r.Kcal, Missing: missing[r.ID]}
		if d.Servings <= 0 {
			d.Servings = v.Servings
		}
		for _, sw := range t.Swaps {
			if sw.CurrentRecipeID == r.ID {
				d.Instead = sw.OriginalName
			}
		}
		d.Twice = twiceOf(t, r.ID)
		d.Source = sourceOf(d.Twice)
		if d.Twice != nil {
			d.BeforeSalt = d.Twice.BeforeSalt
		}
		if d.Twice != nil && d.Twice.Role == "cook" {
			for _, x := range twicesOf(t, r.ID) {
				if x.Role == "cook" && x.BatchID != d.Twice.BatchID {
					d.MoreParts = append(d.MoreParts, x)
				}
			}
		}
		v.Dishes = append(v.Dishes, d)
	}
	// Пакет из запаса без рецепта (покупное): блюдо только с названием, готовое — разогреть.
	for _, b := range t.Batches {
		if b.Role == models.BatchEat && b.Pack && b.RecipeID == 0 && (b.State == models.BatchPlanned || b.State == models.BatchCooked) {
			v.Dishes = append(v.Dishes, dishView{Name: b.Label, Servings: b.EatServings, Source: "pack", BeforeSalt: b.BeforeSalt,
				Twice: &twice{Role: "ready", CookOn: b.CookDate, EatOn: b.EatDate, EatMeal: b.EatMeal, Place: b.Place,
					BeforeSalt: b.BeforeSalt, Cooked: true, BatchID: b.ID}})
		}
	}
	return v
}

// twiceOf — партия этого блюда. Их бывает две (готовили на один день, потом ещё на другой): важнее та, которую правка отменит.
func twiceOf(t models.ScheduleTask, recipe uint) *twice {
	var first *twice
	for _, x := range twicesOf(t, recipe) {
		if x.cancels() {
			return x
		}
		if first == nil {
			first = x
		}
	}
	return first
}

// twicesOf — действующие партии блюда в этой еде; съеденные и отменённые не в счёт.
func twicesOf(t models.ScheduleTask, recipe uint) (out []*twice) {
	for _, b := range t.Batches {
		if b.RecipeID != recipe || b.State != models.BatchPlanned && b.State != models.BatchCooked {
			continue
		}
		role := "cook"
		if b.Role == models.BatchEat {
			role = "ready"
		}
		out = append(out, &twice{Role: role, CookOn: b.CookDate, EatOn: b.EatDate, EatMeal: b.EatMeal, Place: b.Place, BeforeSalt: b.BeforeSalt,
			Cooked: b.State == models.BatchCooked, BatchID: b.ID, Pack: b.Pack})
	}
	return out
}

// sourceOf — откуда блюдо еды: готовят здесь, часть другой готовки или пакет из запаса.
func sourceOf(x *twice) string {
	switch {
	case x == nil || x.Role == "cook":
		return "cook"
	case x.Pack:
		return "pack"
	}
	return "part"
}

// cancels — уберут это блюдо отсюда, и вторая часть отменится. Уже приготовленное в первый день можно менять: еда готова.
func (x *twice) cancels() bool { return x != nil && (x.Role == "ready" || !x.Cooked) }

// askTwice — блюдо меняют на день: сначала предупредить о второй части. nil — можно делать.
func (s *srv) askTwice(w *who, tool string, args []any, t models.ScheduleTask, recipe uint, token string) *mcp.CallToolResult {
	x := twiceOf(t, recipe)
	if !x.cancels() {
		return nil
	}
	if token == "" {
		return s.needsConfirmation(w, tool, args, map[string]any{"warnings": []any{twiceWarning(dishName(t, recipe), x)}}, "Check this with the user.")
	}
	if !s.confirms.take(token, w.grantID, tool, args, time.Now()) {
		return errResult(confirmationExpired)
	}
	return nil
}

// twiceWarning — блюдо «на два раза»: его замена отменит вторую часть в другом дне.
func twiceWarning(name string, x *twice) map[string]any {
	return map[string]any{"code": "cooked_for_two_times", "dish": name, "role": x.Role, "cook_on": x.CookOn, "second_part_on": x.EatOn, "already_cooked": x.Cooked,
		"message": "This dish is cooked for several meals: changing it cancels its other parts; those meals get back what was there before."}
}

// meals — приёмы пищи дня, как их видит приложение.
func (s *srv) meals(w *who, d time.Time) ([]models.ScheduleTask, *toolError) {
	tasks, e := s.dayTasks(w, d)
	if e != nil {
		return nil, e
	}
	out := tasks[:0]
	for _, t := range tasks {
		if t.TaskType == "meal" {
			out = append(out, t)
		}
	}
	return out, nil
}

// meal — приём пищи этого дома с блюдами, и можно ли его ещё менять.
func (s *srv) meal(w *who, id uint, version string) (*models.ScheduleTask, time.Time, *toolError) {
	t, d, e := s.task(w, id)
	if e != nil {
		return nil, d, e
	}
	if t.TaskType != "meal" {
		return nil, d, &toolError{Code: "not_meal", Message: "This task is not a meal."}
	}
	if s.db.Preload("Recipes").Preload("Recipe").First(t, t.ID).Error != nil {
		return nil, d, &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
	}
	list := []models.ScheduleTask{*t}
	models.FillMealInfo(s.db, list)
	*t = list[0]
	switch {
	case d.After(s.lastBuilt(w)):
		return nil, d, &toolError{Code: "too_far", Message: "The menu can be changed only for the next 7 days."}
	case d.Before(s.today(w)):
		return nil, d, &toolError{Code: "past_date", Message: "This day has passed, its menu can't be changed."}
	case t.Completed:
		return nil, d, &toolError{Code: "already_done", Message: "The meal is already done."}
	case mealVersion(*t) != version:
		return nil, d, &toolError{Code: "stale", Message: "The meal has changed since you read it. Look at it again.",
			Details: map[string]any{"now": viewMeal(*t, d.Format(dateFmt))}}
	}
	return t, d, nil
}

// mealAfter — еда после правки, что стало с планом недели (закреплён слот или нужна пересборка) и чего не хватает в
// списке покупок для изменённых блюд.
func (s *srv) mealAfter(w *who, id uint, d time.Time) *mcp.CallToolResult {
	note := s.planNote(w, d, id)
	v := s.mealOf(w, id, d.Format(dateFmt))
	if v == nil {
		return dbError()
	}
	shop := s.shoppingHint(w)
	if note == nil && shop == "" {
		return jsonResult(v)
	}
	b, _ := json.Marshal(v)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	if note != nil {
		out["week_plan"] = note
	}
	if shop != "" {
		out["shopping"] = shop
	}
	return jsonResult(out)
}

// shoppingHint — меню изменилось в днях, уже добавленных в список покупок, и там есть что добрать (решение 21.12.2026):
// сама подстройка только убирает (SHOP-48), добирает add_menu_to_shopping. "" — нечего или нет права на покупки.
func (s *srv) shoppingHint(w *who) string {
	if !hasAny(w.rights, shoppingRights) {
		return ""
	}
	p, err := shopping.Preview(s.db, w.orgID, &w.userID, shopping.MaxDays)
	if err != nil || p.Grown == 0 {
		return ""
	}
	return fmt.Sprintf("%d products for the changed dishes are not in the shopping list yet; offer add_menu_to_shopping (it adds only after the user agrees).", p.Grown)
}

// mealOf — еда, как её показывает get_menu (nil — не прочиталась).
func (s *srv) mealOf(w *who, id uint, date string) *mealView {
	var t models.ScheduleTask
	if s.db.Where("organization_id = ?", w.orgID).Preload("Recipes").Preload("Recipe").First(&t, id).Error != nil {
		return nil
	}
	list := []models.ScheduleTask{t}
	models.FillMealInfo(s.db, list)
	v := viewMeal(list[0], date)
	return &v
}

type menuInput struct {
	From string `json:"from" jsonschema:"YYYY-MM-DD, today or later; the menu is ready for the next 7 days"`
	Days int    `json:"days" jsonschema:"1 to 7"`
}

type servingsInput struct {
	TaskID   uint    `json:"task_id"`
	Version  string  `json:"version"`
	Servings float64 `json:"servings" jsonschema:"0.5 to 20, in halves (0.5 — a child's serving); 0 — as usual"`
}

type swapInput struct {
	TaskID  uint   `json:"task_id"`
	Version string `json:"version"`
	From    uint   `json:"from_recipe_id"`
	To      uint   `json:"to_recipe_id"`

	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
	// Готовое без еды (CR-05): выбор из needs_confirmation.
	OrphanChoice string `json:"orphan_choice,omitempty" jsonschema:"when needs_confirmation returned orphan_ready: the kind of the option the user chose (tomorrow, day_after, freezer, discard)"`
	OrphanTaskID uint   `json:"orphan_task_id,omitempty" jsonschema:"for orphan_choice tomorrow or day_after: task_id of that option"`
}

type undoSwapInput struct {
	TaskID   uint   `json:"task_id"`
	Version  string `json:"version"`
	RecipeID uint   `json:"recipe_id" jsonschema:"the dish that stands there now"`

	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

type mealPlan struct {
	TaskID    uint   `json:"task_id"`
	Version   string `json:"version"`
	RecipeIDs []uint `json:"recipe_ids" jsonschema:"all dishes of this meal, 0 to 5"`
}

type setMenuInput struct {
	Meals        []mealPlan `json:"meals" jsonschema:"1 to 21 meals of the next 7 days"`
	ConfirmToken string     `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

type deleteRecipeInput struct {
	ID           uint   `json:"id"`
	Version      string `json:"version" jsonschema:"from get_recipe"`
	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

func recipeVersion(r models.Recipe) string {
	return hashOf(r.ID, r.Name, r.Ingredients, r.Instructions, r.UpdatedAt.UnixMicro())[:12]
}

func (s *srv) addMenuTools(reg *registry) {
	tool(reg, menuRights, &mcp.Tool{Name: "get_menu", Annotations: readOnly("Menu"),
		Description: "Meals of the next days with dishes and servings: each dish's source (cook, part, pack) and before_salt, the meal's ready_by, waiting_plan for meals that wait for the week plan, missing — groups of equipment a dish needs and the kitchen doesn't have, empty_reason no_kitchen_match — a place is empty because the kitchen has nothing to cook the fitting recipes with, bases — finished bases set aside for a dish (see get_guide, topic bases), and cooking_minutes per day from the approved plan. Use task_id and version from here to change them."},
		func(w *who, in menuInput) *mcp.CallToolResult {
			from, e := s.day(w, in.From, false)
			if e != nil {
				return ref(e)
			}
			if in.Days < 1 || in.Days > 7 || from.AddDate(0, 0, in.Days-1).After(s.today(w).AddDate(0, 0, 6)) {
				return errResult(toolError{Code: "too_far", Message: "The menu is ready only for the next 7 days."})
			}
			out := []mealView{}
			days := []map[string]any{}
			for i := 0; i < in.Days; i++ {
				d := from.AddDate(0, 0, i)
				list, e := s.meals(w, d)
				if e != nil {
					return ref(e)
				}
				waiting := plans.Waiting(s.db, w.orgID, d)
				for _, t := range list {
					v := viewMeal(t, d.Format(dateFmt))
					v.WaitingPlan = waiting && len(v.Dishes) == 0
					out = append(out, v)
				}
				if m := s.dayMinutes(w, d, false); m != nil {
					days = append(days, m...)
				}
			}
			res := map[string]any{"meals": out}
			if len(days) > 0 {
				res["cooking_minutes"] = days
			}
			return jsonResult(res)
		})

	tool(reg, menuRights, &mcp.Tool{Name: "set_servings", Annotations: writes("Servings for a day", true),
		Description: "How many servings to cook for one meal on its day; 0 — as usual."},
		func(w *who, in servingsInput) *mcp.CallToolResult {
			t, d, e := s.meal(w, in.TaskID, in.Version)
			if e == nil {
				e = s.call(w, "PUT", fmt.Sprintf("/admin/api/tasks/%d/servings", in.TaskID), map[string]any{"servings_half": int(models.HalvesOf(in.Servings))}, nil)
			}
			if e != nil {
				return ref(e)
			}
			if models.HalvesOf(in.Servings) > 0 {
				e = s.pin(w, t.ID, false) // порции на день держатся и после правки «Распорядка»
			} else if err := s.db.Where("task_id = ? AND dishes = ?", t.ID, false).Delete(&models.MealPin{}).Error; err != nil {
				e = writeFailed("set_servings: unpin", err) // «как обычно» — держать больше нечего
			}
			if e != nil {
				return ref(e)
			}
			return s.mealAfter(w, t.ID, d)
		})

	tool(reg, menuRights, &mcp.Tool{Name: "swap_dish", Annotations: writes("Replace a dish", true),
		Description: "Replace one dish of a meal on its day with another recipe of the home (undo_swap returns it). missing at the new dish — equipment the kitchen doesn't have for it: the dish is set anyway, tell the user. If the dish is already cooked, its portion moves to the next fitting meal; when there is none, needs_confirmation returns orphan_ready with options (eat tomorrow instead of a dish, the day after, freezer, discard): pass the chosen kind as orphan_choice."},
		func(w *who, in swapInput) *mcp.CallToolResult {
			t, d, e := s.meal(w, in.TaskID, in.Version)
			if e != nil {
				return ref(e)
			}
			args := []any{in.TaskID, in.Version, in.From, in.To}
			// Готовое, которому после замены нет места (CR-05, дома пачки): спросить, куда его.
			o, err := batches.OrphanCheck(s.db, w.orgID, in.TaskID, in.From)
			if err != nil {
				return ref(writeFailed("swap: orphan", err))
			}
			if o != nil && o.Fit == nil {
				if in.ConfirmToken == "" || in.OrphanChoice == "" {
					details := map[string]any{"orphan_ready": o}
					if x := twiceOf(*t, in.From); x.cancels() { // приготовлено на несколько еды: и это сказать в том же вопросе
						details["warnings"] = []any{twiceWarning(dishName(*t, in.From), x)}
					}
					return s.needsConfirmation(w, "swap_dish", args, details,
						"The dish is already cooked and no other meal can take it. Ask the user which option to take and pass its kind as orphan_choice (with orphan_task_id for tomorrow or day_after); tell them about the warnings too.")
				}
				if !s.confirms.take(in.ConfirmToken, w.grantID, "swap_dish", args, time.Now()) {
					return errResult(confirmationExpired)
				}
			} else if r := s.askTwice(w, "swap_dish", args, *t, in.From, in.ConfirmToken); r != nil {
				return r
			}
			if o != nil && o.Fit == nil {
				body := map[string]any{"from_recipe_id": in.From, "to_recipe_id": in.To, "orphan_choice": in.OrphanChoice, "orphan_task_id": in.OrphanTaskID}
				if e = s.call(w, "POST", fmt.Sprintf("/admin/api/tasks/%d/swap", in.TaskID), body, nil); e != nil {
					return ref(e)
				}
			} else if e = s.swap(w, in.TaskID, in.From, in.To); e != nil {
				return ref(e)
			}
			return s.mealAfter(w, in.TaskID, d)
		})

	tool(reg, menuRights, &mcp.Tool{Name: "undo_swap", Annotations: writes("Return the replaced dish", true),
		Description: "Return the dish that stood there before it was replaced."},
		func(w *who, in undoSwapInput) *mcp.CallToolResult {
			t, d, e := s.meal(w, in.TaskID, in.Version)
			if e != nil {
				return ref(e)
			}
			if r := s.askTwice(w, "undo_swap", []any{in.TaskID, in.Version, in.RecipeID}, *t, in.RecipeID, in.ConfirmToken); r != nil {
				return r
			}
			if e == nil {
				e = s.call(w, "POST", fmt.Sprintf("/admin/api/tasks/%d/swap/undo", in.TaskID), map[string]any{"recipe_id": in.RecipeID}, nil)
			}
			if e != nil {
				return ref(e)
			}
			return s.mealAfter(w, in.TaskID, d)
		})

	tool(reg, menuRights, &mcp.Tool{Name: "set_menu", Annotations: writes("Set the menu", true),
		Description: "Set the dishes of meals by hand for the next 7 days: for each meal pass all its dishes (put, replace, add, remove). More than 5 meals: the first call returns needs_confirmation with what changes. The app keeps filling the rest (the random pick, or the week plan when autoplan is on; a meal set by hand stays pinned in the plan). missing in the answer: recipe id → equipment the kitchen doesn't have for that dish; it is set anyway, tell the user."},
		func(w *who, in setMenuInput) *mcp.CallToolResult { return s.setMenu(w, in) })

	tool(reg, menuRights, &mcp.Tool{Name: "delete_recipe", Annotations: writes("Delete a recipe", true),
		Description: "Delete one recipe of the home; it also leaves the menu. Can't be restored. The first call returns needs_confirmation: where it is used."},
		func(w *who, in deleteRecipeInput) *mcp.CallToolResult { return s.deleteRecipe(w, in) })
}

func (s *srv) swap(w *who, taskID, from, to uint) *toolError {
	if e := s.call(w, "POST", fmt.Sprintf("/admin/api/tasks/%d/swap", taskID), map[string]any{"from_recipe_id": from, "to_recipe_id": to}, nil); e != nil {
		return e
	}
	// Вернули исходное блюдо обычной заменой — возвращать больше нечего (иначе «Вернуть» убрало бы его).
	if err := s.db.Where("organization_id = ? AND task_id = ? AND original_recipe_id = current_recipe_id", w.orgID, taskID).
		Delete(&models.MealSwap{}).Error; err != nil {
		return writeFailed("swap: drop undo", err)
	}
	return nil
}

// pin — день приёма пищи составлен руками: пересборка дней его не трогает.
func (s *srv) pin(w *who, taskID uint, dishes bool) *toolError {
	if err := pinTx(s.db, w.orgID, taskID, dishes); err != nil {
		return writeFailed("pin", err)
	}
	return nil
}

// writeFailed — своя запись после вызова приложения не прошла: в журнал, а наружу — тот же server_error, что у call
// (текст базы ИИ-приложению не отдаём).
func writeFailed(step string, err error) *toolError {
	log.Printf("mcp: %s: %v", step, err)
	return &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
}

func pinTx(tx *gorm.DB, orgID, taskID uint, dishes bool) error {
	on := clause.OnConflict{DoNothing: true}
	if dishes {
		on = clause.OnConflict{Columns: []clause.Column{{Name: "task_id"}}, DoUpdates: clause.Assignments(map[string]any{"dishes": true})}
	}
	return tx.Clauses(on).Create(&models.MealPin{OrganizationID: orgID, TaskID: taskID, Dishes: dishes}).Error
}

func dishName(t models.ScheduleTask, id uint) string {
	for _, r := range menu.TaskRecipes(t) {
		if r.ID == id {
			return r.Name
		}
	}
	return ""
}

type mealChange struct {
	task         *models.ScheduleTask
	version      string
	date         string
	swaps        [][2]uint
	add, remove  []uint
	final        []uint
	batches      []uint // партии «на два раза», которые эта правка отменит
	before, want []string
}

func (s *srv) setMenu(w *who, in setMenuInput) *mcp.CallToolResult {
	if len(in.Meals) < 1 || len(in.Meals) > maxMenuMeals {
		return bad("meals: 1 to 21")
	}
	seen := map[uint]bool{}
	warnings := []map[string]any{}
	warned := map[uint]bool{}
	changes := []mealChange{}
	for _, x := range in.Meals {
		if seen[x.TaskID] {
			return bad("The same meal is listed twice.")
		}
		seen[x.TaskID] = true
		t, d, e := s.meal(w, x.TaskID, x.Version)
		if e != nil {
			return ref(e)
		}
		if len(x.RecipeIDs) > models.MaxRoutineDishes {
			return errResult(toolError{Code: "too_many_dishes", Message: "A meal has up to 5 dishes."})
		}
		names, e := s.recipeNames(w, x.RecipeIDs)
		if e != nil {
			return ref(e)
		}
		c := mealChange{task: t, version: x.Version, date: d.Format(dateFmt), final: x.RecipeIDs, before: []string{}, want: []string{}}
		have, want := map[uint]bool{}, map[uint]bool{}
		for _, r := range menu.TaskRecipes(*t) {
			have[r.ID] = true
			c.before = append(c.before, r.Name)
		}
		for _, id := range x.RecipeIDs {
			want[id] = true
			c.want = append(c.want, names[id])
			if !have[id] {
				c.add = append(c.add, id)
			}
		}
		for _, r := range menu.TaskRecipes(*t) {
			if want[r.ID] {
				continue
			}
			c.remove = append(c.remove, r.ID)
			for _, b := range twicesOf(*t, r.ID) {
				if !b.cancels() {
					continue
				}
				c.batches = append(c.batches, b.BatchID)
				if !warned[b.BatchID] {
					warned[b.BatchID] = true
					warnings = append(warnings, twiceWarning(r.Name, b))
				}
			}
		}
		c.diff(menu.TaskRecipes(*t))
		changes = append(changes, c)
	}
	if len(in.Meals) > askMenuMeals || len(warnings) > 0 {
		args := []any{in.Meals, warnings}
		if in.ConfirmToken == "" {
			list := []map[string]any{}
			for _, c := range changes {
				list = append(list, map[string]any{"date": c.date, "meal": menu.MealLabel(c.task.Title), "from": c.before, "to": c.want})
			}
			return s.needsConfirmation(w, "set_menu", args, map[string]any{"will_change": list, "warnings": warnings}, fmt.Sprintf("%d meals will change.", len(list)))
		}
		if !s.confirms.take(in.ConfirmToken, w.grantID, "set_menu", args, time.Now()) {
			return errResult(confirmationExpired)
		}
	}
	// Сначала отменяем партии, все вместе: второй день возвращает прежнее блюдо, и дальше правим то, что стоит на самом деле.
	affected, e := s.cancelBatches(w, changes)
	if e != nil {
		return ref(e)
	}
	out := []map[string]any{}
	for _, c := range changes {
		if b := affected[c.task.ID]; len(b) > 0 { // остальные приёмы пищи сверяются со своей исходной версией
			if e := s.rediff(w, &c, b); e != nil {
				out = append(out, map[string]any{"task_id": c.task.ID, "date": c.date, "status": "failed", "error": e})
				continue
			}
		}
		v := map[string]any{"task_id": c.task.ID, "date": c.date, "meal": menu.MealLabel(c.task.Title), "dishes": c.want, "status": "done"}
		if e := s.applyMeal(w, c); e != nil {
			v["status"], v["error"] = "failed", e
		} else if m := s.missingOf(w, c.final...); len(m) > 0 {
			v["missing"] = m
		}
		out = append(out, v)
	}
	res := map[string]any{"meals": out}
	if len(warned) > 0 {
		res["second_parts_cancelled"] = len(warned)
	}
	// План недели: по неделе — закреплены ли поставленные руками еды или нужна пересборка.
	weeks := map[string][]uint{}
	days := map[string]time.Time{}
	for _, c := range changes {
		d, _ := time.Parse(dateFmt, c.date)
		k := plans.Monday(d).Format(dateFmt)
		weeks[k], days[k] = append(weeks[k], c.task.ID), d
	}
	notes := []map[string]any{}
	for _, k := range sortedKeys(weeks) {
		if n := s.planNote(w, days[k], weeks[k]...); n != nil {
			n["week"] = k
			notes = append(notes, n)
		}
	}
	if len(notes) > 0 {
		res["week_plans"] = notes
	}
	if shop := s.shoppingHint(w); shop != "" {
		res["shopping"] = shop
	}
	return jsonResult(res)
}

// cancelBatches отменяет партии, которые заденут изменения, одной транзакцией (всё или ничего) и отвечает, какие приёмы
// пищи они держали.
func (s *srv) cancelBatches(w *who, changes []mealChange) (map[uint][]models.Batch, *toolError) {
	affected := map[uint][]models.Batch{}
	ids := []uint{}
	seen := map[uint]bool{}
	for _, c := range changes {
		for _, id := range c.batches {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return affected, nil
	}
	for _, c := range changes { // пока человек думал, меню могли поправить: ничего не отменяем зря
		if _, _, e := s.meal(w, c.task.ID, c.version); e != nil {
			return nil, e
		}
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := batches.Lock(tx, w.orgID); err != nil {
			return err
		}
		for _, id := range ids {
			var b models.Batch
			if err := tx.Where("organization_id = ?", w.orgID).First(&b, id).Error; err != nil {
				return err
			}
			var c models.Cook
			if err := tx.First(&c, b.CookID).Error; err != nil {
				return err
			}
			if _, err := batches.Cancel(tx, w.orgID, id); err != nil {
				return err
			}
			affected[c.TaskID] = append(affected[c.TaskID], b)
			affected[b.EatTaskID] = append(affected[b.EatTaskID], b)
		}
		if err := batches.SyncTx(tx, w.orgID); err != nil {
			return err
		}
		return shopping.SyncTx(tx, w.orgID, &w.userID)
	})
	if errors.Is(err, gorm.ErrRecordNotFound) { // партию тем временем отменили или съели
		return nil, &toolError{Code: "stale", Message: "The menu has changed since you read it. Nothing has changed, read it again."}
	}
	if err != nil {
		return nil, &toolError{Code: "server_error", Message: "Nothing has changed, try later.", Retry: true}
	}
	return affected, nil
}

// diff — чем заменить, что добавить и убрать, чтобы в еде были ровно final.
func (c *mealChange) diff(have []models.Recipe) {
	c.swaps, c.add, c.remove = nil, nil, nil
	there, want := map[uint]bool{}, map[uint]bool{}
	for _, r := range have {
		there[r.ID] = true
	}
	for _, id := range c.final {
		want[id] = true
		if !there[id] {
			c.add = append(c.add, id)
		}
	}
	for _, r := range have {
		if !want[r.ID] {
			c.remove = append(c.remove, r.ID)
		}
	}
	for len(c.add) > 0 && len(c.remove) > 0 { // заменили — «Вернуть» останется
		c.swaps = append(c.swaps, [2]uint{c.remove[0], c.add[0]})
		c.add, c.remove = c.add[1:], c.remove[1:]
	}
}

// rediff — после отмены партий еда уже другая, чем при сверке. Другая ровно на них: блюда прежние (на месте готового —
// то, что стояло до него), новых партий нет; иначе её тем временем поправили.
func (s *srv) rediff(w *who, c *mealChange, gone []models.Batch) *toolError {
	want := map[uint]bool{}
	for _, r := range menu.TaskRecipes(*c.task) {
		want[r.ID] = true
	}
	kept := map[uint]bool{}
	for _, b := range c.task.Batches {
		kept[b.ID] = true
	}
	for _, b := range gone {
		delete(kept, b.ID)
		if b.EatTaskID == c.task.ID {
			delete(want, b.RecipeID)
			if b.PrevRecipeID != nil {
				want[*b.PrevRecipeID] = true
			}
		}
	}
	var t models.ScheduleTask
	if s.db.Where("organization_id = ?", w.orgID).Preload("Recipes").Preload("Recipe").First(&t, c.task.ID).Error != nil {
		return &toolError{Code: "not_found", Message: "The meal is gone."}
	}
	list := []models.ScheduleTask{t}
	models.FillMealInfo(s.db, list)
	same := len(menu.TaskRecipes(list[0])) == len(want)
	for _, r := range menu.TaskRecipes(list[0]) {
		same = same && want[r.ID]
	}
	for _, b := range list[0].Batches {
		same = same && kept[b.ID]
	}
	if !same || list[0].Completed {
		return &toolError{Code: "stale", Message: "The meal has changed since you read it. Look at it again.", Details: map[string]any{"now": viewMeal(list[0], c.date)}}
	}
	c.task, c.version = &list[0], mealVersion(list[0])
	c.diff(menu.TaskRecipes(list[0]))
	return nil
}

func (s *srv) applyMeal(w *who, c mealChange) *toolError {
	// Пока шла очередь (и предыдущие приёмы пищи), этот могли отметить или поправить.
	if _, _, e := s.meal(w, c.task.ID, c.version); e != nil {
		return e
	}
	for _, x := range c.swaps {
		if e := s.swap(w, c.task.ID, x[0], x[1]); e != nil {
			return e
		}
	}
	if e := s.pin(w, c.task.ID, true); e != nil { // и когда выбрали то, что уже стояло: теперь это выбор человека
		return e
	}
	if len(c.add) == 0 && len(c.remove) == 0 {
		return nil
	}
	var t models.ScheduleTask
	if s.db.Where("organization_id = ?", w.orgID).First(&t, c.task.ID).Error != nil {
		return &toolError{Code: "not_found", Message: "The meal is gone."}
	}
	ids := c.final
	if ids == nil {
		ids = []uint{}
	}
	body := map[string]any{"time": t.Time, "end_time": t.EndTime, "title": t.Title, "description": t.Description,
		"task_category_id": t.TaskCategoryID, "assigned_to_user_id": t.AssignedToUserID, "recipe_ids": ids}
	if e := s.call(w, "PUT", fmt.Sprintf("/admin/api/tasks/%d", t.ID), body, nil); e != nil {
		return e
	}
	// Блюда по местам: убранное освобождает место, новое встаёт на свободное или следующим. Порции блюд берутся отсюда,
	// поэтому покупки сверяем ещё раз.
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := batches.Lock(tx, w.orgID); err != nil { // и список покупок, и партии — в том же порядке, что у приложения
			return err
		}
		if len(c.remove) > 0 {
			if err := tx.Model(&models.TaskDish{}).Where("task_id = ? AND recipe_id IN ?", t.ID, c.remove).Update("recipe_id", nil).Error; err != nil {
				return err
			}
			if err := tx.Where("task_id = ? AND current_recipe_id IN ?", t.ID, c.remove).Delete(&models.MealSwap{}).Error; err != nil {
				return err
			}
		}
		if t.RoutineID != nil {
			var places []models.TaskDish
			if err := tx.Where("task_id = ?", t.ID).Order("position").Find(&places).Error; err != nil {
				return err
			}
			next := 1
			for _, p := range places {
				next = max(next, p.Position+1)
			}
			for _, id := range c.add {
				id := id
				free, there := -1, false
				for i := range places {
					if places[i].RecipeID != nil && *places[i].RecipeID == id {
						there = true
					}
				}
				if there {
					continue
				}
				for i := range places {
					if places[i].RecipeID == nil {
						free = i
						break
					}
				}
				if free >= 0 {
					places[free].RecipeID = &id
					if err := tx.Model(&models.TaskDish{}).Where("id = ?", places[free].ID).Update("recipe_id", id).Error; err != nil {
						return err
					}
					continue
				}
				d := models.TaskDish{TaskID: t.ID, Position: next, RecipeID: &id}
				if err := tx.Create(&d).Error; err != nil {
					return err
				}
				next++
			}
		}
		if err := pinTx(tx, w.orgID, t.ID, true); err != nil {
			return err
		}
		return batches.SyncTx(tx, w.orgID)
	})
	if err != nil {
		return &toolError{Code: "server_error", Message: "Something went wrong, check the meal.", Retry: true}
	}
	s.freshShopping(w)
	return nil
}

// recipeNames — рецепты этого дома, без повторов.
func (s *srv) recipeNames(w *who, ids []uint) (map[uint]string, *toolError) {
	out := map[uint]string{}
	for _, id := range ids {
		if _, twice := out[id]; twice {
			return nil, &toolError{Code: "already_in_meal", Message: "The same dish is listed twice in one meal."}
		}
		out[id] = ""
	}
	if len(ids) == 0 {
		return out, nil
	}
	var rs []models.Recipe
	if s.db.Select("id", "name").Where("organization_id = ? AND id IN ?", w.orgID, ids).Find(&rs).Error != nil {
		return nil, &toolError{Code: "server_error", Message: "Something went wrong, try later.", Retry: true}
	}
	if len(rs) != len(ids) {
		return nil, &toolError{Code: "not_found", Message: "Some recipes are not in this home. See find_recipes."}
	}
	for _, r := range rs {
		out[r.ID] = r.Name
	}
	return out, nil
}

// recipeBatches — где рецепт готовят на два раза: удаление отменит и вторую часть.
func (s *srv) recipeBatches(w *who, recipe uint) []map[string]any {
	var list []models.Batch
	s.db.Where("organization_id = ? AND recipe_id = ? AND state IN ?", w.orgID, recipe, []string{models.BatchPlanned, models.BatchCooked}).
		Order("(SELECT c.date FROM cooks c WHERE c.id = batches.cook_id), id").Find(&list)
	cooks, _ := models.CooksOf(s.db, list)
	out := []map[string]any{}
	for _, b := range list {
		out = append(out, map[string]any{"id": b.ID, "cook_on": cooks[b.CookID].Date.Format(dateFmt), "second_part_on": b.EatDate.Format(dateFmt), "already_cooked": b.State == models.BatchCooked})
	}
	return out
}

func (s *srv) deleteRecipe(w *who, in deleteRecipeInput) *mcp.CallToolResult {
	var r models.Recipe
	res := s.db.Where("organization_id = ?", w.orgID).Limit(1).Find(&r, in.ID)
	if res.Error != nil {
		return dbError()
	}
	if res.RowsAffected == 0 {
		return notFound("recipe", in.ID)
	}
	if !recipestore.Editable(r) {
		return errResult(toolError{Code: "read_only", Message: "This is a shared recipe, it can only be viewed."})
	}
	if recipeVersion(r) != in.Version {
		return errResult(toolError{Code: "stale", Message: "The recipe has changed since you read it. Look at it again."})
	}
	parties := s.recipeBatches(w, r.ID)
	args := []any{in.ID, in.Version, parties}
	if in.ConfirmToken == "" {
		var used []struct {
			Title string
			Date  time.Time
		}
		s.db.Raw(`SELECT DISTINCT t.title, ds.date FROM schedule_tasks t JOIN daily_schedules ds ON ds.id = t.schedule_id
			LEFT JOIN meal_recipes mr ON mr.schedule_task_id = t.id
			WHERE t.organization_id = ? AND ds.date >= ? AND (mr.recipe_id = ? OR t.recipe_id = ?) ORDER BY ds.date LIMIT 30`,
			w.orgID, s.today(w), r.ID, r.ID).Scan(&used)
		where := []map[string]any{}
		for _, u := range used {
			where = append(where, map[string]any{"meal": menu.MealLabel(u.Title), "date": u.Date.Format(dateFmt)})
		}
		summary := map[string]any{"recipe": r.Name, "in_menu": where, "cooked_for_two_times": parties}
		msg := "The recipe will be deleted; this can't be undone. From tomorrow a similar dish takes its place in these meals, today's stays empty."
		if !w.seesMenu() {
			return s.needsConfirmation(w, "delete_recipe", args, summary, msg)
		}
		if used := s.planUses(w, r.ID); len(used) > 0 {
			summary["in_week_plans"] = used
			msg += " Week plans with it get a similar dish too."
		}
		var packs int64
		s.db.Model(&models.Batch{}).Where("organization_id = ? AND recipe_id = ? AND best_before IS NOT NULL AND state IN ?", w.orgID, r.ID,
			[]string{models.BatchInStock, models.BatchPlanned, models.BatchCooked, models.BatchBase}).Count(&packs)
		if packs > 0 {
			summary["packs_kept"] = packs
			msg += " Its packs stay in the stock under the same name."
		}
		return s.needsConfirmation(w, "delete_recipe", args, summary, msg)
	}
	if !s.confirms.take(in.ConfirmToken, w.grantID, "delete_recipe", args, time.Now()) {
		return errResult(confirmationExpired)
	}
	if b := s.limited(w, limitDeletes); b != nil {
		return b
	}
	if e := s.call(w, "DELETE", fmt.Sprintf("/admin/api/recipes/%d", r.ID), nil, nil); e != nil {
		return ref(e)
	}
	return jsonResult(map[string]any{"deleted": r.Name})
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
