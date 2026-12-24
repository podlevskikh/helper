package models

import (
	"slices"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/kitchen"
)

// Посуда и техника в дне: у блюда — чего для него не хватает (TaskDishView.Missing), у еды — почему блюдо пустое
// (ScheduleTask.EmptyReason). Только в ответе; прошедшее, отмеченное и готовое из запаса не помечаем.

// EmptyNoKitchen — на пустое место рецепты есть, но ни для одного нет посуды.
const EmptyNoKitchen = "no_kitchen_match"

// OrgToday — сегодняшняя дата дома; ставит пакет clock (он зависит от models).
var OrgToday func(db *gorm.DB, org uint) time.Time

// fillKitchen — Missing и EmptyReason задач еды ids (idx — их места в tasks; Dishes уже заполнены). Ответ дополняется по
// возможности: не прочли — задача без пометок.
func fillKitchen(db *gorm.DB, tasks []ScheduleTask, ids []uint, idx map[uint]int) {
	org := tasks[idx[ids[0]]].OrganizationID
	ware := LoadKitchen(db, org)
	if !ware.Filled || OrgToday == nil {
		return
	}
	sids := []uint{}
	for _, id := range ids {
		sids = append(sids, tasks[idx[id]].ScheduleID)
	}
	var future []uint
	if db.Model(&DailySchedule{}).Where("id IN ? AND date >= ?", sids, OrgToday(db, org)).Pluck("id", &future).Error != nil {
		return
	}
	open := []uint{}
	recipeIDs, routineIDs := []uint{}, []uint{}
	for _, id := range ids {
		t := tasks[idx[id]]
		if t.Completed || !slices.Contains(future, t.ScheduleID) || len(t.Dishes) == 0 {
			continue
		}
		open = append(open, id)
		if t.RoutineID != nil {
			routineIDs = append(routineIDs, *t.RoutineID)
		}
		for _, d := range t.Dishes {
			if d.RecipeID != nil {
				recipeIDs = append(recipeIDs, *d.RecipeID)
			}
		}
	}
	if len(open) == 0 {
		return
	}
	// Блюдо кормит пакет, часть другой готовки — здесь его не готовят; из основы — нужна посуда только для сборки.
	var packs []Batch
	if db.Where("(eat_task_id IN ? OR base_task_id IN ?) AND state <> ?", open, open, BatchCancelled).Find(&packs).Error != nil {
		return
	}
	fed := func(task uint, d TaskDishView) bool {
		return d.BatchID != nil || slices.ContainsFunc(packs, func(b Batch) bool {
			if b.EatTaskID != task {
				return false
			}
			if b.Position != nil {
				return *b.Position == d.Position
			}
			return d.RecipeID != nil && b.RecipeID == *d.RecipeID
		})
	}
	based := func(task, recipe uint) bool {
		return slices.ContainsFunc(packs, func(b Batch) bool {
			return b.BaseTaskID != nil && *b.BaseTaskID == task && b.BaseRecipeID != nil && *b.BaseRecipeID == recipe
		})
	}
	var recipes []Recipe
	if db.Select("id", "needs", "made_from").Where("organization_id = ? AND id IN ?", org, recipeIDs).Find(&recipes).Error != nil {
		return
	}
	byID := map[uint]Recipe{}
	for _, r := range recipes {
		byID[r.ID] = r
	}
	empty := []uint{}
	for _, id := range open {
		t := &tasks[idx[id]]
		for i := range t.Dishes {
			d := &t.Dishes[i]
			switch {
			case fed(id, *d):
			case d.RecipeID != nil:
				r := byID[*d.RecipeID]
				needs := r.Needs
				if r.MadeFrom != nil && based(id, r.ID) {
					needs = r.MadeFrom.Needs
				}
				if m := ware.Missing(needs); len(m) > 0 {
					d.Missing = m
				}
			case d.DishTypeID != nil && !slices.Contains(empty, id):
				empty = append(empty, id)
			}
		}
	}
	if len(empty) == 0 {
		return
	}
	fillEmptyReason(db, org, ware, tasks, empty, routineIDs, idx, fed)
}

// fillEmptyReason — почему у еды empty есть пустое блюдо: под его типы рецепты есть, но посуды нет ни для одного.
func fillEmptyReason(db *gorm.DB, org uint, ware kitchen.Kitchen, tasks []ScheduleTask, empty, routineIDs []uint, idx map[uint]int,
	fed func(uint, TaskDishView) bool) {
	var routines []Routine
	var dishes []RoutineDish
	var recipes []Recipe
	if db.Select("id", "for_kid", "feed_mode").Where("id IN ?", routineIDs).Find(&routines).Error != nil ||
		db.Where("routine_id IN ?", routineIDs).Find(&dishes).Error != nil ||
		// 1–2★ подбор не берёт и при полной посуде.
		db.Select("id", "dish_type_id", "needs", "audience", "batch").
			Where("organization_id = ? AND is_active AND dish_type_id IS NOT NULL AND (rating = 0 OR rating > 2)", org).Find(&recipes).Error != nil {
		return
	}
	for _, id := range empty {
		t := &tasks[idx[id]]
		r := Routine{FeedMode: FeedCook}
		if t.RoutineID != nil {
			i := slices.IndexFunc(routines, func(r Routine) bool { return r.ID == *t.RoutineID })
			if i < 0 {
				continue
			}
			r = routines[i]
		}
		if r.FeedMode != "" && r.FeedMode != FeedCook {
			continue
		}
		for _, d := range t.Dishes {
			if d.RecipeID != nil || d.DishTypeID == nil || fed(id, d) {
				continue
			}
			types := []uint{*d.DishTypeID}
			for _, rd := range dishes {
				if rd.RoutineID == r.ID && rd.Position == d.Position && rd.DishTypeID == *d.DishTypeID {
					types = rd.DishTypes()
				}
			}
			left, hidden := false, false
			for _, rec := range recipes {
				switch {
				case !slices.Contains(types, *rec.DishTypeID), rec.IsBase(): // основу подбор не берёт
				case ware.Cookable(rec.Needs):
					left = true
				case r.ForKid || rec.Audience != "child":
					hidden = true
				}
			}
			if hidden && !left {
				t.EmptyReason = EmptyNoKitchen
			}
		}
	}
}
