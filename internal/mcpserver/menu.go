package mcpserver

import (
	"fmt"
	"sort"
	"time"

	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/oauth"
	"podlevskikh/awesomeProject/internal/recipestore"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/shopping"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// «Рецепты и меню»: меню по дням, порции, замена блюда, меню руками, удаление рецепта. Кто готовит, здесь не видно.
// Случайный подбор не выключаем: он заполняет то, что не поставили руками.

var menuRights = []string{oauth.RightKitchen}

const instructionsMenu = `Menu: the app picks dishes itself; you can replace a dish for a day (swap_dish) or set the dishes of meals by hand (set_menu) for the next 7 days. Use recipes of the home (find_recipes). The shopping list adjusts itself.`

const (
	maxMenuMeals = 21
	askMenuMeals = 5
)

type dishView struct {
	RecipeID uint   `json:"recipe_id"`
	Name     string `json:"name"`
	Servings int    `json:"servings"`
	Instead  string `json:"instead_of,omitempty"` // что стояло до замены
}

type mealView struct {
	TaskID   uint       `json:"task_id"`
	Date     string     `json:"date"`
	Meal     string     `json:"meal"`
	Time     string     `json:"time,omitempty"`
	Servings int        `json:"servings"`
	Usual    int        `json:"usual_servings,omitempty"`
	Dishes   []dishView `json:"dishes"`
	Done     bool       `json:"done"`
	Version  string     `json:"version"`
}

func mealVersion(t models.ScheduleTask) string {
	ids := []uint{}
	for _, r := range menu.TaskRecipes(t) {
		ids = append(ids, r.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return hashOf(t.ID, t.ScheduleID, t.Completed, t.Servings, ids)[:12]
}

func viewMeal(t models.ScheduleTask, date string) mealView {
	v := mealView{TaskID: t.ID, Date: date, Meal: menu.MealLabel(t.Title), Time: t.Time, Servings: t.Servings, Usual: t.UsualServings,
		Done: t.Completed, Dishes: []dishView{}, Version: mealVersion(t)}
	if v.Servings <= 0 {
		v.Servings = t.UsualServings
	}
	own := map[uint]int{}
	for _, d := range t.Dishes {
		if d.RecipeID != nil {
			own[*d.RecipeID] = d.Servings
		}
	}
	for _, r := range menu.TaskRecipes(t) {
		d := dishView{RecipeID: r.ID, Name: r.Name, Servings: own[r.ID]}
		if d.Servings <= 0 {
			d.Servings = v.Servings
		}
		for _, sw := range t.Swaps {
			if sw.CurrentRecipeID == r.ID {
				d.Instead = sw.OriginalName
			}
		}
		v.Dishes = append(v.Dishes, d)
	}
	return v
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
	case d.After(s.lastMenuDay(w)):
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

func (s *srv) lastMenuDay(w *who) time.Time { return s.today(w).AddDate(0, 0, routines.Days-1) }

func (s *srv) mealNow(w *who, id uint, date string) *mcp.CallToolResult {
	var t models.ScheduleTask
	if s.db.Where("organization_id = ?", w.orgID).Preload("Recipes").Preload("Recipe").First(&t, id).Error != nil {
		return dbError()
	}
	list := []models.ScheduleTask{t}
	models.FillMealInfo(s.db, list)
	return jsonResult(viewMeal(list[0], date))
}

type menuInput struct {
	From string `json:"from" jsonschema:"YYYY-MM-DD, today or later; the menu is ready for the next 7 days"`
	Days int    `json:"days" jsonschema:"1 to 7"`
}

type servingsInput struct {
	TaskID   uint   `json:"task_id"`
	Version  string `json:"version"`
	Servings int    `json:"servings" jsonschema:"1 to 20; 0 — as usual"`
}

type swapInput struct {
	TaskID  uint   `json:"task_id"`
	Version string `json:"version"`
	From    uint   `json:"from_recipe_id"`
	To      uint   `json:"to_recipe_id"`
}

type undoSwapInput struct {
	TaskID   uint   `json:"task_id"`
	Version  string `json:"version"`
	RecipeID uint   `json:"recipe_id" jsonschema:"the dish that stands there now"`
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
		Description: "Meals of the next days with dishes and servings. Use task_id and version from here to change them."},
		func(w *who, in menuInput) *mcp.CallToolResult {
			from, e := s.day(w, in.From, false)
			if e != nil {
				return ref(e)
			}
			if in.Days < 1 || in.Days > 7 || from.AddDate(0, 0, in.Days-1).After(s.today(w).AddDate(0, 0, 6)) {
				return errResult(toolError{Code: "too_far", Message: "The menu is ready only for the next 7 days."})
			}
			out := []mealView{}
			for i := 0; i < in.Days; i++ {
				d := from.AddDate(0, 0, i)
				list, e := s.meals(w, d)
				if e != nil {
					return ref(e)
				}
				for _, t := range list {
					out = append(out, viewMeal(t, d.Format(dateFmt)))
				}
			}
			return jsonResult(map[string]any{"meals": out})
		})

	tool(reg, menuRights, &mcp.Tool{Name: "set_servings", Annotations: writes("Servings for a day", true),
		Description: "How many servings to cook for one meal on its day; 0 — as usual."},
		func(w *who, in servingsInput) *mcp.CallToolResult {
			t, d, e := s.meal(w, in.TaskID, in.Version)
			if e == nil {
				e = s.call(w, "PUT", fmt.Sprintf("/admin/api/tasks/%d/servings", in.TaskID), map[string]any{"servings": in.Servings}, nil)
			}
			if e != nil {
				return ref(e)
			}
			if in.Servings > 0 {
				s.pin(w, t.ID, false) // порции на день держатся и после правки «Распорядка»
			} else { // «как обычно» — держать больше нечего
				s.db.Where("task_id = ? AND dishes = ?", t.ID, false).Delete(&models.MealPin{})
			}
			return s.mealNow(w, t.ID, d.Format(dateFmt))
		})

	tool(reg, menuRights, &mcp.Tool{Name: "swap_dish", Annotations: writes("Replace a dish", true),
		Description: "Replace one dish of a meal on its day with another recipe of the home (undo_swap returns it)."},
		func(w *who, in swapInput) *mcp.CallToolResult {
			_, d, e := s.meal(w, in.TaskID, in.Version)
			if e == nil {
				e = s.swap(w, in.TaskID, in.From, in.To)
			}
			if e != nil {
				return ref(e)
			}
			return s.mealNow(w, in.TaskID, d.Format(dateFmt))
		})

	tool(reg, menuRights, &mcp.Tool{Name: "undo_swap", Annotations: writes("Return the replaced dish", true),
		Description: "Return the dish that stood there before it was replaced."},
		func(w *who, in undoSwapInput) *mcp.CallToolResult {
			_, d, e := s.meal(w, in.TaskID, in.Version)
			if e == nil {
				e = s.call(w, "POST", fmt.Sprintf("/admin/api/tasks/%d/swap/undo", in.TaskID), map[string]any{"recipe_id": in.RecipeID}, nil)
			}
			if e != nil {
				return ref(e)
			}
			return s.mealNow(w, in.TaskID, d.Format(dateFmt))
		})

	tool(reg, menuRights, &mcp.Tool{Name: "set_menu", Annotations: writes("Set the menu", true),
		Description: "Set the dishes of meals by hand for the next 7 days: for each meal pass all its dishes (put, replace, add, remove). More than 5 meals: the first call returns needs_confirmation with what changes. The random pick keeps filling the rest."},
		func(w *who, in setMenuInput) *mcp.CallToolResult { return s.setMenu(w, in) })

	tool(reg, menuRights, &mcp.Tool{Name: "delete_recipe", Annotations: writes("Delete a recipe", true),
		Description: "Delete one recipe of the home with its notes; it also leaves the menu. Can't be restored. The first call returns needs_confirmation: where it is used."},
		func(w *who, in deleteRecipeInput) *mcp.CallToolResult { return s.deleteRecipe(w, in) })
}

func (s *srv) swap(w *who, taskID, from, to uint) *toolError {
	if e := s.call(w, "POST", fmt.Sprintf("/admin/api/tasks/%d/swap", taskID), map[string]any{"from_recipe_id": from, "to_recipe_id": to}, nil); e != nil {
		return e
	}
	// Вернули исходное блюдо обычной заменой — возвращать больше нечего (иначе «Вернуть» убрало бы его).
	s.db.Where("organization_id = ? AND task_id = ? AND original_recipe_id = current_recipe_id", w.orgID, taskID).Delete(&models.MealSwap{})
	return nil
}

// pin — день приёма пищи составлен руками: пересборка дней его не трогает.
func (s *srv) pin(w *who, taskID uint, dishes bool) {
	_ = pinTx(s.db, w.orgID, taskID, dishes)
}

func pinTx(tx *gorm.DB, orgID, taskID uint, dishes bool) error {
	on := clause.OnConflict{DoNothing: true}
	if dishes {
		on = clause.OnConflict{Columns: []clause.Column{{Name: "task_id"}}, DoUpdates: clause.Assignments(map[string]any{"dishes": true})}
	}
	return tx.Clauses(on).Create(&models.MealPin{OrganizationID: orgID, TaskID: taskID, Dishes: dishes}).Error
}

type mealChange struct {
	task         *models.ScheduleTask
	version      string
	date         string
	swaps        [][2]uint
	add, remove  []uint
	final        []uint
	before, want []string
}

func (s *srv) setMenu(w *who, in setMenuInput) *mcp.CallToolResult {
	if len(in.Meals) < 1 || len(in.Meals) > maxMenuMeals {
		return bad("meals: 1 to 21")
	}
	seen := map[uint]bool{}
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
			if !want[r.ID] {
				c.remove = append(c.remove, r.ID)
			}
		}
		for len(c.add) > 0 && len(c.remove) > 0 { // заменили — «Вернуть» останется
			c.swaps = append(c.swaps, [2]uint{c.remove[0], c.add[0]})
			c.add, c.remove = c.add[1:], c.remove[1:]
		}
		changes = append(changes, c)
	}
	if len(in.Meals) > askMenuMeals {
		if in.ConfirmToken == "" {
			list := []map[string]any{}
			for _, c := range changes {
				list = append(list, map[string]any{"date": c.date, "meal": menu.MealLabel(c.task.Title), "from": c.before, "to": c.want})
			}
			return s.needsConfirmation(w, "set_menu", in.Meals, map[string]any{"will_change": list}, fmt.Sprintf("%d meals will change.", len(list)))
		}
		if !s.confirms.take(in.ConfirmToken, w.grantID, "set_menu", in.Meals, time.Now()) {
			return errResult(confirmationExpired)
		}
	}
	out := []map[string]any{}
	for _, c := range changes {
		v := map[string]any{"task_id": c.task.ID, "date": c.date, "meal": menu.MealLabel(c.task.Title), "dishes": c.want, "status": "done"}
		if e := s.applyMeal(w, c); e != nil {
			v["status"], v["error"] = "failed", e
		}
		out = append(out, v)
	}
	return jsonResult(map[string]any{"meals": out})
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
	if len(c.swaps) > 0 {
		s.pin(w, c.task.ID, true)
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
		if err := shopping.LockLive(tx, w.orgID); err != nil {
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
		return pinTx(tx, w.orgID, t.ID, true)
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
	args := []any{in.ID, in.Version}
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
		var notes int64
		s.db.Model(&models.RecipeComment{}).Where("recipe_id = ?", r.ID).Count(&notes)
		return s.needsConfirmation(w, "delete_recipe", args, map[string]any{"recipe": r.Name, "in_menu": where, "notes": notes},
			"The recipe will be deleted with its notes and will leave these meals; this can't be undone.")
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
