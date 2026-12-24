package plans

import (
	"slices"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// View — план недели для экрана, MCP и задач 10–12. Порции — в порциях (½ = 0.5), как везде в API.
type View struct {
	ID           uint              `json:"id"`
	Week         string            `json:"week"`
	State        string            `json:"state"`
	Version      int               `json:"version"`
	BuiltAt      time.Time         `json:"built_at"`
	ApprovedAt   *time.Time        `json:"approved_at,omitempty"`
	AutoApproved bool              `json:"auto_approved,omitempty"`
	NeedsRebuild bool              `json:"needs_rebuild"`
	Rebuild      []weekplan.Reason `json:"rebuild"`
	Pending      []Pending         `json:"pending"`
	Warnings     []weekplan.Reason `json:"warnings"`
	Minutes      []MinutesView     `json:"minutes"`
	Slots        []SlotView        `json:"slots"`
	Cooks        []CookView        `json:"cooks"`
	// Preps — готовки впрок недели (P1); день без блюд не входит.
	Preps []PrepDayView `json:"preps"`
	// FewRecipes — типы блюд, где из-за посуды осталось 1–2 рецепта (8.9).
	FewRecipes []FewRecipes `json:"few_recipes,omitempty"`
}

// SlotView — слот плана. Key — как его передают обратно в правку; At — время, как в задаче дня ("" — без времени).
type SlotView struct {
	Key        weekplan.SlotKey  `json:"key"`
	At         string            `json:"at"`
	Title      string            `json:"title"` // название еды (рутины): экрану недели и помощнице, у которой нет права читать рутины
	Servings   models.Halves     `json:"servings"`
	ForKid     bool              `json:"for_kid"`
	RecipeID   uint              `json:"recipe_id,omitempty"`
	RecipeName string            `json:"recipe_name,omitempty"`
	Source     weekplan.Source   `json:"source"`
	Fixed      bool              `json:"fixed"`
	Pinned     bool              `json:"pinned"`
	TaskID     uint              `json:"task_id,omitempty"` // еда уже в дне: правят там
	Reasons    []weekplan.Reason `json:"reasons"`
}

// CookView — готовка плана.
type CookView struct {
	ID         string            `json:"id"`
	RecipeID   uint              `json:"recipe_id"`
	RecipeName string            `json:"recipe_name"`
	Mode       weekplan.Mode     `json:"mode"`
	Slot       *weekplan.SlotKey `json:"slot,omitempty"`
	Date       weekplan.Date     `json:"date"`
	Start      string            `json:"start,omitempty"`
	ReadyBy    weekplan.Clock    `json:"ready_by"`
	Total      models.Halves     `json:"total"`
	ActiveMin  int               `json:"active_min"`
	PersonID   uint              `json:"person_id"`
	Parts      []PartView        `json:"parts"`
	Packs      []PackView        `json:"packs"`
	Fixed      bool              `json:"fixed"`
	Reasons    []weekplan.Reason `json:"reasons"`
}

// PartView — часть готовки в чужой еде.
type PartView struct {
	Slot       weekplan.SlotKey `json:"slot"`
	Servings   models.Halves    `json:"servings"`
	Place      weekplan.Place   `json:"place"`
	BeforeSalt bool             `json:"before_salt,omitempty"`
}

// PackView — пакет, который готовка кладёт в запас.
type PackView struct {
	Servings   models.Halves  `json:"servings"`
	Place      weekplan.Place `json:"place"`
	BestBefore weekplan.Date  `json:"best_before"`
	BeforeSalt bool           `json:"before_salt,omitempty"`
}

// MinutesView — минуты готовки человека в день против бюджета.
type MinutesView struct {
	Date      weekplan.Date `json:"date"`
	PersonID  uint          `json:"person_id"`
	CookMin   int           `json:"cook_min"`
	PrepMin   int           `json:"prep_min"`
	BudgetMin int           `json:"budget_min"`
}

// ViewOf — план для ответа: названия рецептов и задачи дней, где еда уже заведена.
func ViewOf(db *gorm.DB, p *Plan) (*View, error) {
	week := p.Row.Week.UTC()
	ds, err := loadDays(db, p.Row.OrganizationID, week, week.AddDate(0, 0, 6))
	if err != nil {
		return nil, err
	}
	ids := []uint{}
	for _, sp := range p.Core.Slots {
		ids = append(ids, sp.RecipeID)
	}
	for _, c := range p.Core.Cooks {
		ids = append(ids, c.RecipeID)
	}
	for _, sp := range p.Core.Slots {
		ids = append(ids, fromRecipes(sp.Reasons)...)
	}
	for _, c := range p.Core.Cooks {
		ids = append(ids, fromRecipes(c.Reasons)...)
	}
	names := map[uint]string{}
	var recs []models.Recipe
	db.Select("id", "name").Where("organization_id = ? AND id IN ?", p.Row.OrganizationID, ids).Find(&recs)
	for _, r := range recs {
		names[r.ID] = r.Name
	}
	titles := map[uint]string{}
	rids := []uint{}
	for _, sp := range p.Core.Slots {
		rids = append(rids, sp.Key.RoutineID)
	}
	var rts []models.Routine
	if err := db.Select("id", "title").Where("organization_id = ? AND id IN ?", p.Row.OrganizationID, rids).Find(&rts).Error; err != nil {
		return nil, err
	}
	for _, r := range rts {
		titles[r.ID] = r.Title
	}
	warnings := p.Core.Warnings
	if slices.ContainsFunc(warnings, func(r weekplan.Reason) bool { return r.Code == weekplan.WarnApproveForFridge }) &&
		approvedWeek(db, p.Row.OrganizationID, week.AddDate(0, 0, 7)) {
		// CR-16: меню следующей недели с тех пор утвердили — строка «Утвердите меню…» больше не про что.
		warnings = slices.DeleteFunc(slices.Clone(warnings), func(r weekplan.Reason) bool { return r.Code == weekplan.WarnApproveForFridge })
	}
	v := &View{ID: p.Row.ID, Week: week.Format(dateFormat), State: p.Row.State, Version: p.Row.Version,
		BuiltAt: p.Row.BuiltAt, ApprovedAt: p.Row.ApprovedAt, AutoApproved: p.Row.AutoApproved,
		NeedsRebuild: p.Row.NeedsRebuild, Rebuild: orNone(p.Rebuild), Pending: p.Pending, Warnings: orNone(warnings),
		Minutes: []MinutesView{}, Slots: []SlotView{}, Cooks: []CookView{}}
	if v.Pending == nil {
		v.Pending = []Pending{}
	}
	for _, m := range p.Core.Minutes {
		v.Minutes = append(v.Minutes, MinutesView(m))
	}
	for _, sp := range p.Core.Slots {
		s := SlotView{Key: sp.Key, At: p.at(sp.Key), Servings: models.Halves(sp.Servings), ForKid: sp.ForKid,
			RecipeID: sp.RecipeID, RecipeName: names[sp.RecipeID], Title: titles[sp.Key.RoutineID], Source: sp.Source, Fixed: sp.Fixed,
			Pinned: p.Pinned[sp.Key], Reasons: withRecipeNames(sp.Reasons, names)}
		if m := ds.meals[mealKey{sp.Key.RoutineID, sp.Key.Date, s.At}]; m != nil {
			s.TaskID = m.task.ID
		}
		v.Slots = append(v.Slots, s)
	}
	for _, c := range p.Core.Cooks {
		cv := CookView{ID: c.ID, RecipeID: c.RecipeID, RecipeName: names[c.RecipeID], Mode: c.Mode, Slot: c.Slot,
			Date: c.Date, ReadyBy: c.ReadyBy, Total: models.Halves(c.Total), ActiveMin: c.ActiveMin, PersonID: c.PersonID,
			Parts: []PartView{}, Packs: []PackView{}, Fixed: c.Fixed, Reasons: withRecipeNames(c.Reasons, names)}
		if c.Slot == nil {
			cv.Start = c.Start.String()
		}
		for _, part := range c.Parts {
			cv.Parts = append(cv.Parts, PartView{Slot: part.Slot, Servings: models.Halves(part.Halves), Place: part.Place, BeforeSalt: part.BeforeSalt})
		}
		for _, pk := range c.Packs {
			cv.Packs = append(cv.Packs, PackView{Servings: models.Halves(pk.Halves), Place: pk.Place, BestBefore: pk.BestBefore, BeforeSalt: pk.BeforeSalt})
		}
		v.Cooks = append(v.Cooks, cv)
	}
	ware := models.LoadKitchen(db, p.Row.OrganizationID)
	if v.Preps, err = p.prepDays(db, ds, ware); err != nil {
		return nil, err
	}
	if v.FewRecipes, err = p.fewRecipes(db, ware); err != nil {
		return nil, err
	}
	return v, nil
}

// fromRecipes — рецепты, которые причины называют заменёнными («вместо …»): их в плане уже нет.
func fromRecipes(rs []weekplan.Reason) []uint {
	var ids []uint
	for _, r := range rs {
		if id, ok := recipeParam(r.Params["from_recipe"]); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

// withRecipeNames — копия причин, где у «вместо …» есть from_recipe_name: экрану недели и MCP не по чему иначе
// назвать заменённый рецепт. Причины ядра не меняются.
func withRecipeNames(rs []weekplan.Reason, names map[uint]string) []weekplan.Reason {
	out := orNone(nil)
	for _, r := range rs {
		if id, ok := recipeParam(r.Params["from_recipe"]); ok && names[id] != "" {
			params := make(map[string]any, len(r.Params)+1)
			for k, v := range r.Params {
				params[k] = v
			}
			params["from_recipe_name"] = names[id]
			r.Params = params
		}
		out = append(out, r)
	}
	return out
}

// recipeParam — номер рецепта из параметра причины: uint у свежего плана, float64 у прочитанного из JSON.
func recipeParam(v any) (uint, bool) {
	switch x := v.(type) {
	case uint:
		return x, x > 0
	case float64:
		return uint(x), x > 0
	case int:
		return uint(x), x > 0
	}
	return 0, false
}

func orNone(r []weekplan.Reason) []weekplan.Reason {
	if r == nil {
		return []weekplan.Reason{}
	}
	return r
}
