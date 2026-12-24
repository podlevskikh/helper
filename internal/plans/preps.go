package plans

import (
	"slices"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Строка «Готовка впрок: 2 блюда» в дне плана недели (P1). Утверждённая неделя: день заведён — живая задача (в ней
// меняют количество, переносят, убирают блюда), не заведён — готовки плана. Черновик: то, что уже стоит в днях, плюс
// готовки черновика; только для чтения, поэтому без номера задачи, зато со всем, что нужно экрану просмотра (Р1).

// PrepDayView — готовка впрок одного дня.
type PrepDayView struct {
	Date   string `json:"date"`
	Time   string `json:"time"`    // пусто — «в течение дня»
	TaskID *uint  `json:"task_id"` // нет — черновик или день ещё не заведён
	// Visible — false: задача этому человеку не видна (MarkHiddenPreps); иначе поля нет.
	Visible   *bool          `json:"visible,omitempty"`
	ActiveMin int            `json:"active_min,omitempty"` // только у черновика
	Cooks     []PrepDishView `json:"cooks"`

	assignee *uint
}

// PrepDishView — блюдо готовки впрок; PrepDraft — только у черновика.
type PrepDishView struct {
	RecipeID uint          `json:"recipe_id"`
	Name     string        `json:"name"`
	Servings models.Halves `json:"servings"` // всего: заготовки вместе с частями на еду
	*PrepDraft
}

// PrepDraft — что показывает просмотр черновика кроме названия и порций.
type PrepDraft struct {
	ActiveMin    int            `json:"active_min"`
	Batch        *kitchen.Batch `json:"batch"`
	Fit          *draftFit      `json:"fit"`
	Packs        int            `json:"packs"`
	PackServings models.Halves  `json:"pack_servings,omitempty"`
	Place        string         `json:"place,omitempty"`
}

// draftFit — расчёт посуды без вариантов: решают после утверждения.
type draftFit struct {
	*kitchen.Fit
	Options *struct{} `json:"options,omitempty"` // закрывает Fit.Options
}

// MarkHiddenPreps — готовки впрок, чья задача поручена не user, ему не видны: строка есть, но не нажимается.
func (v *View) MarkHiddenPreps(user uint) {
	hidden := false
	for i := range v.Preps {
		if a := v.Preps[i].assignee; a != nil && *a != user {
			v.Preps[i].Visible = &hidden
		}
	}
}

// prepDish — готовка дня до ответа: из живой задачи или из плана.
type prepDish struct {
	recipe       uint
	name         string
	total, packs models.Halves // всего порций и из них заготовками
	n            int           // заготовок
	size         models.Halves
	place        string
	min          int
}

func livePrep(v *models.PrepView) []prepDish {
	var out []prepDish
	for _, c := range v.Cooks {
		d := prepDish{recipe: c.RecipeID, name: c.RecipeName, total: c.Total, min: c.ActiveMin}
		for _, x := range c.Parts {
			if x.Kind == models.PrepPartPack && x.State != models.BatchCancelled {
				d.addPack(x.Servings, x.Place)
			}
		}
		out = append(out, d)
	}
	return out
}

func planPrep(c weekplan.Cook) prepDish {
	d := prepDish{recipe: c.RecipeID, total: models.Halves(c.Total), min: c.ActiveMin}
	for _, x := range c.Packs {
		d.addPack(models.Halves(x.Halves), string(x.Place))
	}
	return d
}

func (d *prepDish) addPack(size models.Halves, place string) {
	if d.n == 0 {
		d.size, d.place = size, place
	}
	d.n++
	d.packs += size
}

// prepDays — готовки впрок недели плана, ds — её заведённые дни.
func (p *Plan) prepDays(db *gorm.DB, ds *days, ware kitchen.Kitchen) ([]PrepDayView, error) {
	org, draft := p.Row.OrganizationID, p.Row.State == models.PlanDraft
	out := []PrepDayView{}
	plan := map[weekplan.Date][]weekplan.Cook{}
	var ids []uint
	for _, c := range p.Core.Cooks {
		if c.Slot == nil {
			plan[c.Date] = append(plan[c.Date], c)
			ids = append(ids, c.RecipeID)
		}
	}
	var approved *Plan
	if draft && len(ids) > 0 {
		var err error
		if approved, err = find(db, org, p.Row.Week, models.PlanApproved); err != nil {
			return nil, err
		}
	}
	live := map[weekplan.Date][]prepDish{} // черновик: что в днях уже стоит
	for d := p.Core.Week; d < p.Core.Week+7; d++ {
		for _, t := range ds.preps[d] {
			v, err := models.PrepViewOf(db, t)
			if err != nil {
				return nil, err
			}
			dishes := livePrep(v)
			if draft {
				live[d] = append(live[d], dishes...)
				for _, x := range dishes {
					ids = append(ids, x.recipe)
				}
				continue
			}
			if len(dishes) > 0 {
				id := t.ID
				day := PrepDayView{Date: d.String(), Time: t.Time, TaskID: &id, assignee: t.AssignedToUserID}
				for _, x := range dishes {
					day.Cooks = append(day.Cooks, PrepDishView{RecipeID: x.recipe, Name: x.name, Servings: x.total})
				}
				out = append(out, day)
			}
		}
	}
	recipes := map[uint]models.Recipe{}
	var recs []models.Recipe
	if err := db.Select("id", "name", "needs", "batch").Where("organization_id = ? AND id IN ?", org, ids).Find(&recs).Error; err != nil {
		return nil, err
	}
	for _, r := range recs {
		recipes[r.ID] = r
	}
	for d := p.Core.Week; d < p.Core.Week+7; d++ {
		if ds.made[d] && !draft {
			continue // день заведён: правда в нём, даже если готовку из него убрали
		}
		dishes := live[d]
		at := ""
		if len(plan[d]) > 0 && plan[d][0].Start != 0 { // полночь — готовка без времени
			at = plan[d][0].Start.String()
		}
		if ts := ds.preps[d]; len(ts) > 0 {
			at = ts[0].Time
		}
		for _, c := range plan[d] {
			if slices.ContainsFunc(dishes, func(x prepDish) bool { return x.recipe == c.RecipeID }) || ds.made[d] && approved.cooksAhead(d, c.RecipeID) {
				continue // уже в дне; или была в утверждённой неделе, и из дня её убрали
			}
			dishes = append(dishes, planPrep(c))
		}
		if len(dishes) == 0 {
			continue
		}
		day := PrepDayView{Date: d.String(), Time: at}
		for _, x := range dishes {
			r := recipes[x.recipe]
			if x.name == "" {
				x.name = r.Name
			}
			v := PrepDishView{RecipeID: x.recipe, Name: x.name, Servings: x.total}
			if draft {
				v.PrepDraft = x.draft(r, ware)
				day.ActiveMin += v.ActiveMin
			}
			day.Cooks = append(day.Cooks, v)
		}
		out = append(out, day)
	}
	slices.SortStableFunc(out, func(a, b PrepDayView) int {
		if a.Date < b.Date {
			return -1
		}
		if a.Date > b.Date {
			return 1
		}
		return 0
	})
	return out, nil
}

// draft — минуты на это количество, данные партии и посуда (по нынешней кухне, P9-AC8).
func (d prepDish) draft(r models.Recipe, ware kitchen.Kitchen) *PrepDraft {
	v := &PrepDraft{ActiveMin: d.min, Batch: r.Batch, Packs: d.n, PackServings: d.size, Place: d.place}
	if m := r.Batch.ActiveFor(kitchen.Halves(d.total)); m != nil {
		v.ActiveMin = *m
	}
	if f := ware.Fit(kitchen.Portion{Batch: r.Batch, Needs: r.Needs, Total: kitchen.Halves(d.total),
		Meals: kitchen.Halves(d.total - d.packs), PackServings: kitchen.Halves(d.size)}); f != nil {
		v.Fit = &draftFit{Fit: f}
	}
	return v
}

// cooksAhead — в плане (nil — нет плана) рецепт готовят впрок в этот день.
func (p *Plan) cooksAhead(d weekplan.Date, recipe uint) bool {
	return p != nil && slices.ContainsFunc(p.Core.Cooks, func(c weekplan.Cook) bool {
		return c.Slot == nil && c.Date == d && c.RecipeID == recipe
	})
}

// FewRecipes — из-за посуды у места осталось 1–2 рецепта: «{Завтраки}: осталось 2 рецепта. Ещё для 3 нет посуды».
type FewRecipes struct {
	DishTypeID uint `json:"dish_type_id"`
	Left       int  `json:"left"`
	Hidden     int  `json:"hidden"`
}

// fewRecipes — места плана с сегодняшнего дня, на которые мало рецептов под эту кухню (8.9): по одному на основной тип
// блюда, где меньше осталось. Отбор — как у подбора (weekplan.fits), без «Не ела». Ни одного — это no_kitchen_match.
func (p *Plan) fewRecipes(db *gorm.DB, ware kitchen.Kitchen) ([]FewRecipes, error) {
	if !ware.Filled {
		return nil, nil
	}
	org := p.Row.OrganizationID
	today := wdate(clock.OrgToday(db, org))
	type place struct {
		routine uint
		pos     int
	}
	ahead := map[place]bool{}
	ids := []uint{}
	for _, sp := range p.Core.Slots {
		if sp.Key.Date >= today {
			ahead[place{sp.Key.RoutineID, sp.Key.Position}] = true
			ids = append(ids, sp.Key.RoutineID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var routines []models.Routine
	if err := db.Preload("Dishes", func(q *gorm.DB) *gorm.DB { return q.Order("position, id") }).
		Where("organization_id = ? AND id IN ? AND (feed_mode = '' OR feed_mode = ?)", org, ids, models.FeedCook).
		Order("id").Find(&routines).Error; err != nil {
		return nil, err
	}
	var recipes []models.Recipe
	if err := db.Select("id", "dish_type_id", "needs", "audience").
		Where("organization_id = ? AND is_active AND dish_type_id IS NOT NULL AND (rating = 0 OR rating > 2)", org).
		Find(&recipes).Error; err != nil {
		return nil, err
	}
	var out []FewRecipes
	for _, r := range routines {
		for _, dish := range r.Dishes {
			if !ahead[place{r.ID, dish.Position}] {
				continue
			}
			f := FewRecipes{DishTypeID: dish.DishTypeID}
			types := dish.DishTypes()
			for _, rec := range recipes {
				switch {
				case !slices.Contains(types, *rec.DishTypeID), !r.ForKid && rec.Audience == string(weekplan.Child):
				case ware.Cookable(rec.Needs):
					f.Left++
				default:
					f.Hidden++
				}
			}
			if f.Left < 1 || f.Left > 2 || f.Hidden == 0 {
				continue
			}
			if i := slices.IndexFunc(out, func(x FewRecipes) bool { return x.DishTypeID == f.DishTypeID }); i < 0 {
				out = append(out, f)
			} else if f.Left < out[i].Left {
				out[i] = f
			}
		}
	}
	return out, nil
}
