package recipestore

import (
	"log"
	"sort"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/shopping"
)

// Убранные рецепты и правило оценок (docs/work/recipe-cleanup/PRD.md во фронте). Рецепт либо в доме, либо убран
// (is_active = false, removed_at, removed_reason). Убранный уходит из меню с завтрашнего дня: в заведённых днях и в
// плане недели на его место встаёт похожее блюдо того же типа (как при заведении дня). Сегодня и прошлое не меняются.

// Почему убран.
const (
	RemovedManual = "manual" // руками: «Убрать из моих рецептов», старое приложение, MCP
	RemovedRating = "rating" // сам: оценка 1–2
)

// Replaced — блюдо меню, которое сменилось: день, еда (как в дне), что теперь стоит.
type Replaced struct {
	Date       string `json:"date"`
	Meal       string `json:"meal"`
	RecipeID   uint   `json:"recipe_id"`
	RecipeName string `json:"recipe_name"`
}

// MenuUse — где рецепт стоит в меню.
type MenuUse struct {
	Date string `json:"date"`
	Meal string `json:"meal"`
}

const dayFormat = "2006-01-02"

// tomorrow — с этого дня убранный рецепт уходит из меню (день дома).
func tomorrow(db *gorm.DB, org uint) time.Time { return clock.OrgToday(db, org).AddDate(0, 0, 1) }

// Remove — убрать рецепт из дома (reason — RemovedManual или RemovedRating) и заменить его в меню с завтрашнего дня.
// Внутри транзакции вызывающего (подпись журнала — его; reason блюд — recipe_removed). Уже убранный — без изменений.
func Remove(tx *gorm.DB, r *models.Recipe, reason string) ([]Replaced, error) {
	if !r.IsActive {
		return []Replaced{}, nil
	}
	org := r.OrganizationID
	if err := batches.Lock(tx, org); err != nil {
		return nil, err
	}
	defer recipelog.Scope(tx, recipelog.ReasonRecipeRemoved)()
	now := clock.Now()
	if err := tx.Model(&models.Recipe{}).Where("id = ?", r.ID).UpdateColumns(map[string]any{
		"is_active": false, "removed_at": now, "removed_reason": reason}).Error; err != nil {
		return nil, err
	}
	r.IsActive, r.RemovedAt, r.RemovedReason = false, &now, reason
	return replaceFrom(tx, org, []uint{r.ID}, tomorrow(tx, org))
}

// replaceFrom — рецепты ids (уже не в доме) уходят из меню с дня from: заведённые дни, потом планы недель.
func replaceFrom(tx *gorm.DB, org uint, ids []uint, from time.Time) ([]Replaced, error) {
	out := []Replaced{}
	for _, id := range ids {
		got, err := replaceInDays(tx, org, id, from)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	slots, err := plans.ReplaceGone(tx, org, from)
	if err != nil {
		return nil, err
	}
	out = append(out, slotsReplaced(tx, org, slots)...)
	if err := batches.SyncTx(tx, org); err != nil {
		return nil, err
	}
	if err := shopping.SyncTx(tx, org, nil); err != nil {
		return nil, err
	}
	return dedupe(sortReplaced(out)), nil
}

// futureMeals — задачи еды с рецептом id с дня from, не сделанные.
func futureMeals(tx *gorm.DB, org, id uint, from time.Time) ([]struct {
	ID    uint
	Date  time.Time
	Title string
}, error) {
	var rows []struct {
		ID    uint
		Date  time.Time
		Title string
	}
	err := tx.Raw(`SELECT st.id, ds.date, st.title FROM schedule_tasks st JOIN daily_schedules ds ON ds.id = st.schedule_id
		WHERE st.organization_id = ? AND st.task_type = 'meal' AND st.completed = false AND ds.date >= ?
		  AND (st.recipe_id = ? OR EXISTS (SELECT 1 FROM meal_recipes mr WHERE mr.schedule_task_id = st.id AND mr.recipe_id = ?)
		       OR EXISTS (SELECT 1 FROM task_dishes td WHERE td.task_id = st.id AND td.recipe_id = ?))
		ORDER BY ds.date, st.time, st.id`, org, from, id, id, id).Scan(&rows).Error
	return rows, err
}

// replaceInDays — рецепт id уходит из заведённых дней с from. Готовки дня заготовки с ним отменяются (в еды
// возвращается своё). Еда, которую кормит уже приготовленное (часть готовки до from или пакет запаса), остаётся:
// еда настоящая. Готовка «на несколько раз» в самой еде отменяется, как при замене блюда руками.
func replaceInDays(tx *gorm.DB, org, id uint, from time.Time) ([]Replaced, error) {
	var preps []uint
	if err := tx.Model(&models.Cook{}).Where("organization_id = ? AND recipe_id = ? AND prep = ? AND state = ? AND date >= ?",
		org, id, true, models.CookPlanned, from).Pluck("id", &preps).Error; err != nil {
		return nil, err
	}
	for _, c := range preps {
		if err := batches.RemovePrepCook(tx, org, c); err != nil {
			return nil, err
		}
	}
	rows, err := futureMeals(tx, org, id, from)
	if err != nil {
		return nil, err
	}
	var out []Replaced
	for _, row := range rows {
		cooked, err := fedByCooked(tx, row.ID, id, from)
		if err != nil {
			return nil, err
		}
		if cooked {
			continue
		}
		if _, _, err := batches.BeforeReplace(tx, row.ID, id); err != nil {
			return nil, err
		}
		task, err := mealTask(tx, row.ID)
		if err != nil {
			return nil, err
		}
		if !hasDish(task, id) {
			continue // блюдо было частью отменённой готовки: в еде снова своё
		}
		sub, err := substitute(tx, org, task, id, clock.Day(row.Date.UTC()))
		if err != nil {
			return nil, err
		}
		if sub == nil {
			// Похожего нет: блюдо остаётся пустым (появится рецепт этого типа — встанет сам, routines.FillRecipes).
			for _, q := range []string{
				"DELETE FROM meal_recipes WHERE schedule_task_id = ? AND recipe_id = ?",
				"UPDATE task_dishes SET recipe_id = NULL WHERE task_id = ? AND recipe_id = ?",
				"UPDATE schedule_tasks SET recipe_id = NULL WHERE id = ? AND recipe_id = ?",
			} {
				if err := tx.Exec(q, row.ID, id).Error; err != nil {
					return nil, err
				}
			}
			continue
		}
		if err := batches.ReplaceDish(tx, task, id, *sub); err != nil {
			return nil, err
		}
		if err := moveSwaps(tx, row.ID, id, sub.ID); err != nil {
			return nil, err
		}
		out = append(out, Replaced{Date: row.Date.UTC().Format(dayFormat), Meal: row.Title, RecipeID: sub.ID, RecipeName: sub.Name})
	}
	// «Вернуть» к убранному рецепту в будущих днях не нужно: замена на день, где он был исходным, забывается.
	if err := tx.Exec(`DELETE FROM meal_swaps WHERE original_recipe_id = ? AND task_id IN (SELECT st.id FROM schedule_tasks st
		JOIN daily_schedules ds ON ds.id = st.schedule_id WHERE st.organization_id = ? AND st.completed = false AND ds.date >= ?)`,
		id, org, from).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// moveSwaps — замена дня («Вернуть» к исходному) теперь от нового блюда; вернулось исходное — замены нет.
func moveSwaps(tx *gorm.DB, task, from, to uint) error {
	if err := tx.Model(&models.MealSwap{}).Where("task_id = ? AND current_recipe_id = ?", task, from).
		Update("current_recipe_id", to).Error; err != nil {
		return err
	}
	return tx.Where("task_id = ? AND original_recipe_id = current_recipe_id", task).Delete(&models.MealSwap{}).Error
}

// fedByCooked — еду task кормит рецептом id уже настоящая еда: пакет запаса или часть готовки до from (или уже
// приготовленной).
func fedByCooked(tx *gorm.DB, task, id uint, from time.Time) (bool, error) {
	var n int64
	err := tx.Raw(`SELECT count(*) FROM batches b LEFT JOIN cooks c ON c.id = b.cook_id
		WHERE b.eat_task_id = ? AND b.recipe_id = ? AND b.state IN ?
		  AND (b.best_before IS NOT NULL OR b.state = ? OR c.date < ? OR c.state <> ?)`,
		task, id, []string{models.BatchPlanned, models.BatchCooked}, models.BatchCooked, from, models.CookPlanned).Scan(&n).Error
	return n > 0, err
}

func mealTask(tx *gorm.DB, id uint) (*models.ScheduleTask, error) {
	var t models.ScheduleTask
	if err := tx.Preload("Recipes").Preload("Recipe").First(&t, id).Error; err != nil {
		return nil, err
	}
	return &t, nil
}

func hasDish(t *models.ScheduleTask, id uint) bool {
	for _, r := range menu.TaskRecipes(*t) {
		if r.ID == id {
			return true
		}
	}
	return false
}

// substitute — похожее блюдо вместо рецепта id в еде task: тот же тип блюда (и совместимые у блюда распорядка), по
// кругу, как при заведении дня (routines.PickRecipe), без повторов в этой еде. Для кого — как у плана недели
// (weekplan): еде малыша — только «малышу можно» или детский (FeedsKid), взрослой — не детский. nil — подходящего нет.
func substitute(tx *gorm.DB, org uint, task *models.ScheduleTask, id uint, day time.Time) (*models.Recipe, error) {
	var dish models.TaskDish
	if err := tx.Where("task_id = ? AND recipe_id = ?", task.ID, id).Order("position, id").Limit(1).Find(&dish).Error; err != nil {
		return nil, err
	}
	typ := dish.DishTypeID
	if typ == nil {
		var r models.Recipe
		if err := tx.Select("id", "dish_type_id").First(&r, id).Error; err != nil {
			return nil, err
		}
		typ = r.DishTypeID
	}
	if typ == nil {
		return nil, nil
	}
	used := map[uint]bool{id: true}
	for _, r := range menu.TaskRecipes(*task) {
		used[r.ID] = true
	}
	rt := models.Routine{OrganizationID: org}
	if task.RoutineID != nil {
		if err := tx.Select("id", "for_kid").Where("organization_id = ?", org).Limit(1).Find(&rt, *task.RoutineID).Error; err != nil {
			return nil, err
		}
		rt.ID = *task.RoutineID
	}
	// Не для этой еды: взрослым — детские (малышу подходит любое блюдо, FeedsKid).
	q := tx.Model(&models.Recipe{}).Where("organization_id = ? AND is_active", org)
	if rt.ForKid {
		q = q.Where("false")
	} else {
		q = q.Where("audience = ?", "child")
	}
	var other []uint
	if err := q.Pluck("id", &other).Error; err != nil {
		return nil, err
	}
	for _, x := range other {
		used[x] = true
	}
	pos := dish.Position
	if pos == 0 {
		pos = 1
	}
	return routines.PickRecipe(tx, rt, models.RoutineDish{Position: pos, DishTypeID: *typ}, day, used), nil
}

// slotsReplaced — замены в плане незаведённых дней (заведённые уже в списке дней): еда — название регулярной.
func slotsReplaced(tx *gorm.DB, org uint, slots []plans.SlotChange) []Replaced {
	var out []Replaced
	titles, names := map[uint]string{}, map[uint]string{}
	for _, s := range slots {
		if s.Made || s.New == 0 {
			continue
		}
		if _, ok := titles[s.RoutineID]; !ok {
			var rt models.Routine
			tx.Select("id", "title").Where("organization_id = ?", org).Limit(1).Find(&rt, s.RoutineID)
			titles[s.RoutineID] = rt.Title
		}
		if _, ok := names[s.New]; !ok {
			var r models.Recipe
			tx.Select("id", "name").Where("organization_id = ?", org).Limit(1).Find(&r, s.New)
			names[s.New] = r.Name
		}
		out = append(out, Replaced{Date: s.Date.Format(dayFormat), Meal: titles[s.RoutineID], RecipeID: s.New, RecipeName: names[s.New]})
	}
	return out
}

// sortReplaced — по дню и еде, без повторов (у дня в черновике и в утверждённом плане — одна строка).
func sortReplaced(l []Replaced) []Replaced {
	sort.SliceStable(l, func(i, j int) bool {
		if l[i].Date != l[j].Date {
			return l[i].Date < l[j].Date
		}
		return l[i].Meal < l[j].Meal
	})
	return l
}

func dedupe(l []Replaced) []Replaced {
	seen := map[Replaced]bool{}
	out := l[:0]
	for _, x := range l {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// Uses — где рецепт стоит в меню с завтрашнего дня (для вопроса «Убрать?»): заведённые дни и план недели (утверждённый,
// а у недели без него — черновик). Еда — как в дне (задача), в плане — название регулярной.
func Uses(db *gorm.DB, r models.Recipe) ([]MenuUse, error) {
	org, from := r.OrganizationID, tomorrow(db, r.OrganizationID)
	out := []MenuUse{}
	seen := map[MenuUse]bool{}
	add := func(u MenuUse) {
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	rows, err := futureMeals(db, org, r.ID, from)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		// Еду кормит уже приготовленное (пакет запаса, готовка раньше) — убирание её не тронет (replaceInDays).
		cooked, err := fedByCooked(db, row.ID, r.ID, from)
		if err != nil {
			return nil, err
		}
		if !cooked {
			add(MenuUse{Date: row.Date.UTC().Format(dayFormat), Meal: row.Title})
		}
	}
	var slots []struct {
		Date  time.Time
		Title string
	}
	if err := db.Raw(`SELECT s.date, rt.title FROM week_plan_slots s JOIN week_plans p ON p.id = s.week_plan_id
		JOIN routines rt ON rt.id = s.routine_id
		WHERE p.organization_id = ? AND s.recipe_id = ? AND s.date >= ? AND s.source <> 'pack'
		  AND (p.state = 'approved' OR (p.state = 'draft' AND NOT EXISTS (SELECT 1 FROM week_plans a
		       WHERE a.organization_id = p.organization_id AND a.week = p.week AND a.state = 'approved')))
		  AND NOT EXISTS (SELECT 1 FROM schedule_tasks st JOIN daily_schedules ds ON ds.id = st.schedule_id
		       WHERE ds.organization_id = p.organization_id AND ds.date = s.date AND st.routine_id = s.routine_id)
		ORDER BY s.date`, org, r.ID, from).Scan(&slots).Error; err != nil {
		return nil, err
	}
	for _, s := range slots {
		add(MenuUse{Date: s.Date.UTC().Format(dayFormat), Meal: s.Title})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return out[i].Meal < out[j].Meal
	})
	return out, nil
}

// Restore — «Вернуть в мои рецепты»: рецепт снова в доме, оценка снимается (как до оценки). Меню само не меняется:
// рецепт снова может попасть в подбор. Внутри транзакции вызывающего. В доме — без изменений.
func Restore(tx *gorm.DB, r *models.Recipe) error {
	if r.IsActive {
		return nil
	}
	defer recipelog.Scope(tx, recipelog.ReasonRecipeRestored)()
	if err := tx.Model(&models.Recipe{}).Where("id = ?", r.ID).UpdateColumns(map[string]any{
		"is_active": true, "removed_at": nil, "removed_reason": "", "rating": 0, "rated_at": nil}).Error; err != nil {
		return err
	}
	r.IsActive, r.RemovedAt, r.RemovedReason, r.Rating, r.RatedAt = true, nil, "", 0, nil
	return nil
}

// SetInHome — is_active из правки (старое приложение, MCP): false — убрать руками (с заменой в меню с завтра), true —
// вернуть убранный. nil или то же состояние — ничего. Внутри транзакции вызывающего.
func SetInHome(tx *gorm.DB, r *models.Recipe, in *bool) error {
	switch {
	case in == nil:
	case !*in && r.IsActive:
		_, err := Remove(tx, r, RemovedManual)
		return err
	case *in && !r.IsActive:
		return Restore(tx, r)
	}
	return nil
}

// MarkFixed — текст рецепта поправили (название, описание, состав, способ, порции, время, ккал, теги): он уходит
// из «Поправить» (fix_done_at). Оценка, фото и поля меню — не правка текста. true — поставил fix_done_at.
func MarkFixed(before models.Recipe, after *models.Recipe) bool {
	if before.Name == after.Name && before.ShortName == after.ShortName && before.Description == after.Description &&
		before.Ingredients == after.Ingredients && before.Instructions == after.Instructions && before.Servings == after.Servings &&
		before.PrepTime == after.PrepTime && before.CookTime == after.CookTime && before.Kcal == after.Kcal && before.Tags == after.Tags {
		return false
	}
	now := clock.Now()
	after.FixDoneAt = &now
	return true
}

// SetTextLang — текст рецепта (название, короткое название, описание, состав, способ, теги) написали заново: он на
// языке того, кто правил (models/lang.go). Числа, оценка, фото и поля меню язык не меняют.
func SetTextLang(db *gorm.DB, before models.Recipe, after *models.Recipe, userID uint) {
	if before.Name == after.Name && before.ShortName == after.ShortName && before.Description == after.Description &&
		before.Ingredients == after.Ingredients && before.Instructions == after.Instructions && before.Tags == after.Tags {
		return
	}
	after.Lang = models.AuthorLang(db, userID)
}

// KeepState — состояние рецепта (в доме или убран, оценка, «Поправить») и данные, которых форма не показывает (что
// нужно, партия, основа: их пишет ИИ-приложение и разметка), из свежей строки cur, взятой под замок в
// транзакции правки: правка прочла рецепт раньше, и Save всех колонок затёр бы то, что поменяли между чтением и
// записью (вечерняя оценка 1, «Убрать», пачка меток). Присланное в правке — SetKitchen, после. fixed — правка сама поставила fix_done_at (MarkFixed): его оставляем.
func KeepState(r *models.Recipe, cur models.Recipe, fixed bool) {
	r.IsActive, r.RemovedAt, r.RemovedReason = cur.IsActive, cur.RemovedAt, cur.RemovedReason
	r.Rating, r.RatedAt = cur.Rating, cur.RatedAt
	r.Needs, r.Batch, r.MadeFrom = cur.Needs, cur.Batch, cur.MadeFrom
	if !fixed {
		r.FixDoneAt = cur.FixDoneAt
	}
}

// RateResult — что сделала оценка: убрала рецепт (Replaced — что встало вместо) или вернула (Reverted — какие
// блюда снова им).
type RateResult struct {
	Removed  bool
	Replaced []Replaced
	Restored bool
	Reverted []Replaced
}

// Rate — поставить оценку (0–5, проверена вызывающим) и время оценки; правило: 1–2 убирает рецепт из дома, 3–5 или 0
// у рецепта, убранного оценкой, возвращает его (и блюда, которые из-за него заменили и с тех пор не трогали).
// Убранный руками оценка не возвращает. Внутри транзакции вызывающего.
func Rate(tx *gorm.DB, r *models.Recipe, rating float64) (RateResult, error) {
	var res RateResult
	var at *time.Time
	if rating > 0 {
		now := clock.Now()
		at = &now
	}
	if err := tx.Model(&models.Recipe{}).Where("id = ?", r.ID).UpdateColumns(map[string]any{"rating": rating, "rated_at": at}).Error; err != nil {
		return res, err
	}
	r.Rating, r.RatedAt = rating, at
	switch {
	case rating >= 1 && rating <= 2 && r.IsActive:
		rep, err := Remove(tx, r, RemovedRating)
		if err != nil {
			return res, err
		}
		res.Removed, res.Replaced = true, rep
	case (rating == 0 || rating >= 3) && !r.IsActive && r.RemovedReason == RemovedRating:
		rev, err := restoreAfterRating(tx, r)
		if err != nil {
			return res, err
		}
		res.Restored, res.Reverted = true, rev
	}
	return res, nil
}

// restoreAfterRating — рецепт, убранный оценкой, снова в доме с новой оценкой; блюда, которые его последнее убирание
// заменило (журнал recipe_removed) и с тех пор никто не трогал (стоит та же замена, еда не сделана, день с завтра),
// снова им; в плане недели — так же (пометка plans.ReasonRecipeRemoved).
func restoreAfterRating(tx *gorm.DB, r *models.Recipe) ([]Replaced, error) {
	org := r.OrganizationID
	if err := batches.Lock(tx, org); err != nil {
		return nil, err
	}
	defer recipelog.Scope(tx, recipelog.ReasonRecipeRestored)()
	removedAt := r.RemovedAt // по нему план недели отличает замены этого убирания от прежних
	if err := tx.Model(&models.Recipe{}).Where("id = ?", r.ID).UpdateColumns(map[string]any{
		"is_active": true, "removed_at": nil, "removed_reason": ""}).Error; err != nil {
		return nil, err
	}
	r.IsActive, r.RemovedAt, r.RemovedReason = true, nil, ""
	from := tomorrow(tx, org)
	var rows []struct {
		TaskID      uint
		NewRecipeID uint
		Date        time.Time
		Title       string
	}
	if err := tx.Raw(`SELECT rc.task_id, rc.new_recipe_id, ds.date, st.title FROM recipe_changes rc
		JOIN schedule_tasks st ON st.id = rc.task_id JOIN daily_schedules ds ON ds.id = st.schedule_id
		WHERE rc.organization_id = ? AND rc.reason = ? AND rc.action = 'replaced' AND rc.old_recipe_id = ?
		  AND rc.new_recipe_id IS NOT NULL AND st.completed = false AND ds.date >= ?
		  AND rc.tx_id = (SELECT max(tx_id) FROM recipe_changes WHERE organization_id = ? AND reason = ? AND old_recipe_id = ?)
		ORDER BY ds.date, st.time, st.id`, org, recipelog.ReasonRecipeRemoved, r.ID, from,
		org, recipelog.ReasonRecipeRemoved, r.ID).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := []Replaced{}
	for _, row := range rows {
		task, err := mealTask(tx, row.TaskID)
		if err != nil {
			return nil, err
		}
		if !hasDish(task, row.NewRecipeID) || hasDish(task, r.ID) {
			continue // замену уже поменяли
		}
		var n int64
		if err := tx.Model(&models.Batch{}).Where("state IN ? AND recipe_id = ? AND (eat_task_id = ? OR "+models.CookedIn+")",
			[]string{models.BatchPlanned, models.BatchCooked}, row.NewRecipeID, row.TaskID, []uint{row.TaskID}).Count(&n).Error; err != nil {
			return nil, err
		}
		if n > 0 {
			continue // замену уже готовят на несколько раз: её трогали
		}
		if err := batches.ReplaceDish(tx, task, row.NewRecipeID, *r); err != nil {
			return nil, err
		}
		if err := moveSwaps(tx, row.TaskID, row.NewRecipeID, r.ID); err != nil {
			return nil, err
		}
		out = append(out, Replaced{Date: row.Date.UTC().Format(dayFormat), Meal: row.Title, RecipeID: r.ID, RecipeName: r.Name})
	}
	slots, err := plans.RevertGone(tx, org, r.ID, removedAt, from)
	if err != nil {
		return nil, err
	}
	out = append(out, slotsReplaced(tx, org, slots)...)
	if err := batches.SyncTx(tx, org); err != nil {
		return nil, err
	}
	if err := shopping.SyncTx(tx, org, nil); err != nil {
		return nil, err
	}
	return dedupe(sortReplaced(out)), nil
}

// SweepID — отметка в schema_migrations: замена убранных рецептов в меню после переноса уже сделана.
const SweepID = "2026-12-removed-recipes-sweep"

// SweepRemoved — один раз после миграции 2026-12-removed-recipes (ведущий сервер, при старте): убранные рецепты
// (бывшие выключенные и с оценкой 1–2) уходят из меню с завтрашнего дня тем же путём, что Remove. Дом, где не
// вышло, — в журнал; отметка ставится, только когда вышло везде (иначе — снова при следующем старте).
func SweepRemoved(db *gorm.DB) {
	sweepOnce(db, SweepID, "SELECT DISTINCT organization_id FROM recipes WHERE is_active = false ORDER BY 1",
		func(tx *gorm.DB, org uint, from time.Time) ([]Replaced, error) {
			var ids []uint
			if err := tx.Raw(`SELECT r.id FROM recipes r WHERE r.organization_id = ? AND r.is_active = false AND EXISTS (
				SELECT 1 FROM schedule_tasks st JOIN daily_schedules ds ON ds.id = st.schedule_id
				WHERE st.organization_id = r.organization_id AND st.task_type = 'meal' AND st.completed = false AND ds.date >= ?
				  AND (st.recipe_id = r.id OR EXISTS (SELECT 1 FROM meal_recipes mr WHERE mr.schedule_task_id = st.id AND mr.recipe_id = r.id)
				       OR EXISTS (SELECT 1 FROM task_dishes td WHERE td.task_id = st.id AND td.recipe_id = r.id)))
				ORDER BY r.id`, org, from).Scan(&ids).Error; err != nil {
				return nil, err
			}
			return replaceFrom(tx, org, ids, from)
		})
}

// SweepPlansID — отметка в schema_migrations: убранные рецепты, оставшиеся в планах недели, заменены.
const SweepPlansID = "2026-12-removed-recipes-sweep-plans"

// SweepRemovedPlans — один раз после SweepRemoved (ведущий сервер, при старте): там, где план недели разошёлся с
// днями, замена в плане не сходилась, и убранный рецепт оставался в черновике и утверждённом плане (прод 12.12.2026:
// любая правка такой недели — 500). Теперь план пересобирает разошедшееся вместе с заменой (plans.ReplaceGone):
// черновики и утверждённые планы недель с завтрашнего дня получают похожее блюдо. Дни не трогаем — их заменил
// SweepRemoved.
func SweepRemovedPlans(db *gorm.DB) {
	sweepOnce(db, SweepPlansID, `SELECT DISTINCT organization_id FROM week_plans WHERE state IN ('draft', 'approved') ORDER BY 1`,
		func(tx *gorm.DB, org uint, from time.Time) ([]Replaced, error) {
			return replaceFrom(tx, org, nil, from)
		})
}

// sweepOnce — шаг переноса id один раз: для каждого дома из orgsSQL — each в своей транзакции под замками, как у
// Remove (журнал замен — системный, batches.Lock). Дом, где не вышло, — в журнал; отметка ставится, только когда вышло
// везде (иначе — снова при следующем старте).
func sweepOnce(db *gorm.DB, id, orgsSQL string, each func(tx *gorm.DB, org uint, from time.Time) ([]Replaced, error)) {
	var n int64
	if err := db.Raw("SELECT count(*) FROM schema_migrations WHERE id = ?", id).Scan(&n).Error; err != nil || n > 0 {
		return
	}
	var orgs []uint
	if err := db.Raw(orgsSQL).Scan(&orgs).Error; err != nil {
		log.Printf("recipestore: %s: %v", id, err)
		return
	}
	ok := true
	for _, org := range orgs {
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := recipelog.TagAs(tx, recipelog.Actor{Kind: recipelog.ActorSystem, Cause: recipelog.CauseRecipeEdit},
				recipelog.ReasonRecipeRemoved); err != nil {
				return err
			}
			if err := batches.Lock(tx, org); err != nil {
				return err
			}
			got, err := each(tx, org, tomorrow(tx, org))
			if err == nil && len(got) > 0 {
				log.Printf("recipestore: %s: org %d, %d dishes replaced", id, org, len(got))
			}
			return err
		})
		if err != nil {
			ok = false
			log.Printf("recipestore: %s for org %d: %v", id, org, err)
		}
	}
	if ok {
		if err := db.Exec("INSERT INTO schema_migrations (id) VALUES (?) ON CONFLICT DO NOTHING", id).Error; err != nil {
			log.Printf("recipestore: %s mark: %v", id, err)
		}
	}
}
