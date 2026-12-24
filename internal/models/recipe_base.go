package models

import (
	"slices"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/kitchen"
)

// IsBase — рецепт готовят как основу для других блюд (данные о партии: kind = base).
func (r *Recipe) IsBase() bool { return r.Batch != nil && r.Batch.Kind == kitchen.KindBase }

// MadeOf — связь блюда с основой base (made_from) действует. Основу убрали из дома, удалили или она перестала быть
// основой — нет: блюдо снова обычное, а сама связь в рецепте лежит, пока основа не вернётся.
func (r *Recipe) MadeOf(base *Recipe) bool {
	return r.MadeFrom != nil && base != nil && base.ID == r.MadeFrom.BaseRecipeID && base.ID != r.ID &&
		base.OrganizationID == r.OrganizationID && base.IsActive && base.IsBase() && base.MadeFrom == nil
}

// BaseRecipes — рецепты дома, которые готовят как основу.
func BaseRecipes(db *gorm.DB, org uint) (map[uint]bool, error) {
	var list []Recipe
	if err := db.Select("id", "batch").Where("organization_id = ? AND batch IS NOT NULL", org).Find(&list).Error; err != nil {
		return nil, err
	}
	out := map[uint]bool{}
	for _, r := range list {
		if r.IsBase() {
			out[r.ID] = true
		}
	}
	return out, nil
}

// MealBase — основа, отложенная для блюда этой еды: блюдо из неё собирают, продукты Replaces не нужны, время меньше.
type MealBase struct {
	ForRecipeID  uint   `json:"for_recipe_id"`
	BaseRecipeID uint   `json:"base_recipe_id"`
	Name         string `json:"name"`
	Packs        int    `json:"packs"`
	Servings     Halves `json:"servings"`
	Place        string `json:"place"`
	// CookedOn — дни готовки приготовленных заготовок по возрастанию; Planned — часть ещё только в готовке впрок PrepDate.
	CookedOn  []string `json:"cooked_on"`
	Planned   bool     `json:"planned"`
	PrepDate  string   `json:"prep_date,omitempty"`
	ActiveMin int      `json:"active_min"`
	TotalMin  *int     `json:"total_min,omitempty"`
	Reheat    string   `json:"reheat,omitempty"`
	Steps     string   `json:"steps"`
	Replaces  []string `json:"replaces"` // названия как в составе блюда
}

// Minutes — сколько собирать блюдо в день еды.
func (b MealBase) Minutes() int {
	if b.TotalMin != nil {
		return *b.TotalMin
	}
	return b.ActiveMin
}

// ReplacedNames — продукты из состава блюда, которые заменяет основа; ставит пакет menu (он зависит от models).
var ReplacedNames func(r Recipe) []string

// BaseDishes — блюда еды, для которых отложена основа: task_id → recipe_id.
func BaseDishes(db *gorm.DB, taskIDs []uint) map[uint]map[uint]bool {
	out := map[uint]map[uint]bool{}
	for _, b := range basePacks(db, taskIDs) {
		if out[*b.BaseTaskID] == nil {
			out[*b.BaseTaskID] = map[uint]bool{}
		}
		out[*b.BaseTaskID][*b.BaseRecipeID] = true
	}
	return out
}

func basePacks(db *gorm.DB, taskIDs []uint) []Batch {
	var list []Batch
	if len(taskIDs) > 0 {
		db.Where("base_task_id IN ? AND base_recipe_id IS NOT NULL AND state <> ?", taskIDs, BatchCancelled).Order("id").Find(&list)
	}
	return list
}

// FillBases дописывает задачам еды отложенные основы (в ответе и для «начать готовить»).
func FillBases(db *gorm.DB, tasks []ScheduleTask) {
	ids := []uint{}
	idx := map[uint]int{}
	for i, t := range tasks {
		if t.TaskType == "meal" {
			ids, idx[t.ID] = append(ids, t.ID), i
		}
	}
	packs := basePacks(db, ids)
	if len(packs) == 0 {
		return
	}
	rids := []uint{}
	for _, b := range packs {
		rids = append(rids, b.RecipeID, *b.BaseRecipeID)
	}
	var recipes []Recipe
	if db.Where("id IN ?", rids).Find(&recipes).Error != nil {
		return
	}
	cooks, err := CooksOf(db, packs)
	if err != nil {
		return
	}
	rec := map[uint]Recipe{}
	for _, r := range recipes {
		rec[r.ID] = r
	}
	for _, b := range packs {
		dish, base := rec[*b.BaseRecipeID], rec[b.RecipeID]
		if dish.MadeFrom == nil || dish.MadeFrom.BaseRecipeID != base.ID {
			continue
		}
		t := &tasks[idx[*b.BaseTaskID]]
		i := slices.IndexFunc(t.Bases, func(x MealBase) bool { return x.ForRecipeID == dish.ID })
		if i < 0 {
			m := dish.MadeFrom
			v := MealBase{ForRecipeID: dish.ID, BaseRecipeID: base.ID, Name: base.Name, Place: b.Place, CookedOn: []string{},
				ActiveMin: m.ActiveMin, TotalMin: m.TotalMin, Reheat: m.Reheat, Steps: m.Steps, Replaces: m.Replaces}
			if v.Reheat == "" && base.Batch != nil {
				v.Reheat = base.Batch.Reheat
			}
			if ReplacedNames != nil {
				v.Replaces = ReplacedNames(dish)
			}
			t.Bases, i = append(t.Bases, v), len(t.Bases)
		}
		v := &t.Bases[i]
		v.Packs++
		v.Servings += b.Servings
		if b.Place == PlaceFreezer { // лежат в разных местах — важнее то, что размораживать
			v.Place = b.Place
		}
		day := cooks[b.CookID].Date.UTC().Format(time.DateOnly)
		if b.State == BatchPlanned {
			v.Planned, v.PrepDate = true, max(v.PrepDate, day)
		} else if !slices.Contains(v.CookedOn, day) {
			v.CookedOn = append(v.CookedOn, day)
			slices.Sort(v.CookedOn)
		}
	}
}
