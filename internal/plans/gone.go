package plans

import (
	"log"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Рецепт ушёл из дома (убран или удалён, docs/work/recipe-cleanup во фронте): в плане недели с завтрашнего дня его
// слоты получают похожее блюдо, как при сборке, а не пометку «нужно пересобрать». Сегодня и прошлое не меняются.

// ReasonRecipeRemoved — у слота: блюдо встало вместо рецепта, которого больше нет в доме ({from_recipe} — какого,
// {removed_at} — когда его убрали; экран недели получает и from_recipe_name). По ней новая оценка 3–5 возвращает
// рецепт, если слот с тех пор не трогали и замена — от того же убирания (removed_at совпадает).
const ReasonRecipeRemoved = "recipe_removed"

// removedStamp — removed_at рецепта в пометке слота: UTC с точностью базы (микросекунды). Пусто — времени нет.
func removedStamp(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

// removedAt — когда убрали рецепты ids (удалённого нет — пусто).
func removedAt(tx *gorm.DB, ids []uint) (map[uint]string, error) {
	out := map[uint]string{}
	if len(ids) == 0 {
		return out, nil
	}
	var rows []models.Recipe
	if err := tx.Select("id", "removed_at").Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ID] = removedStamp(r.RemovedAt)
	}
	return out, nil
}

// SlotChange — слот плана, где сменился рецепт. Made — день уже заведён (его блюдо меняет вызывающий, план следует).
type SlotChange struct {
	Slot      weekplan.SlotKey
	Date      time.Time
	RoutineID uint
	Made      bool
	Old, New  uint
}

// goneKeys — слоты плана с дня from, где стоит рецепт не из дома. Пакет запаса — настоящая еда: не трогаем.
func (p *Plan) goneKeys(active map[uint]bool, from time.Time) []weekplan.SlotKey {
	var out []weekplan.SlotKey
	for _, sp := range p.Core.Slots {
		if sp.RecipeID == 0 || active[sp.RecipeID] || sp.Source.Kind == weekplan.SourcePack || tdate(sp.Key.Date).Before(from) {
			continue
		}
		out = append(out, sp.Key)
	}
	return out
}

// replanGone — пересобрать слоты keys (остальное как было, weekplan.Replan). restore — слоты, куда вернуть рецепт
// (закрепляется). Блюда заведённых дней закреплены во входе (gather): план встаёт за ними. ok=false — не сошлось:
// план не меняется.
func (p *Plan) replanGone(tx *gorm.DB, org uint, keys []weekplan.SlotKey, restore map[weekplan.SlotKey]uint) ([]SlotChange, bool, error) {
	if len(keys) == 0 {
		return nil, true, nil
	}
	was := map[weekplan.SlotKey]uint{}
	for _, sp := range p.Core.Slots {
		was[sp.Key] = sp.RecipeID
	}
	pins := pinsOf(p)
	for _, k := range keys {
		delete(pins, k)
	}
	for k, r := range restore {
		pins[k] = r
	}
	g, err := gather(tx, org, p.Row.Week, p.Row.Version+1, pins, nil)
	if err != nil {
		return nil, false, err
	}
	core := weekplan.Replan(p.Core, g.in, keys...)
	if err := weekplan.Validate(g.in, core); err != nil {
		log.Printf("plans: replace gone recipes in plan %d of org %d: %v", p.Row.ID, org, err)
		return nil, false, nil
	}
	core.Warnings = append(core.Warnings, collected(tx, org, p.Row.Week)...)
	seed := map[weekplan.SlotKey]bool{}
	for _, k := range keys {
		seed[k] = true
	}
	var gone []uint
	if restore == nil {
		for _, k := range keys {
			if was[k] != 0 {
				gone = append(gone, was[k])
			}
		}
	}
	stamps, err := removedAt(tx, gone)
	if err != nil {
		return nil, false, err
	}
	var out []SlotChange
	for i := range core.Slots {
		sp := &core.Slots[i]
		old := was[sp.Key]
		if !seed[sp.Key] || sp.RecipeID == old {
			continue
		}
		if restore == nil && old != 0 {
			params := map[string]any{"from_recipe": old}
			if at := stamps[old]; at != "" {
				params["removed_at"] = at
			}
			sp.Reasons = append(sp.Reasons, weekplan.Reason{Code: ReasonRecipeRemoved, Params: params})
		}
		out = append(out, SlotChange{Slot: sp.Key, Date: tdate(sp.Key.Date), RoutineID: sp.Key.RoutineID,
			Made: g.days.made[sp.Key.Date], Old: old, New: sp.RecipeID})
	}
	p.Core = core
	p.Pinned = map[weekplan.SlotKey]bool{}
	for k := range pins {
		p.Pinned[k] = true
	}
	p.atOf = g.at
	// Пометки «рецепт удалили» по этим слотам больше не нужны: замена встала.
	keep := p.Rebuild[:0]
	for _, r := range p.Rebuild {
		if r.Code == RebuildRecipeGone && seedOf(r, seed) {
			continue
		}
		keep = append(keep, r)
	}
	p.Rebuild = keep
	return out, true, nil
}

func seedOf(r weekplan.Reason, seed map[weekplan.SlotKey]bool) bool {
	for k := range seed {
		if r.Params["slot"] == k.String() {
			return true
		}
	}
	return false
}

// plansFrom — планы дома (черновик и утверждённый) недель, где есть дни с from.
func plansFrom(tx *gorm.DB, org uint, from time.Time) ([]models.WeekPlan, error) {
	var rows []models.WeekPlan
	err := tx.Where("organization_id = ? AND state IN ? AND week >= ?", org, []string{models.PlanDraft, models.PlanApproved},
		Monday(from)).Order("week, id").Find(&rows).Error
	return rows, err
}

// ReplaceGone — во всех планах дома с дня from слоты с рецептом не из дома получают похожее блюдо. Заведённые дни
// вызывающий меняет раньше (их блюда план берёт как есть). Внутри транзакции вызывающего, после batches.Lock.
func ReplaceGone(tx *gorm.DB, org uint, from time.Time) ([]SlotChange, error) {
	rows, err := plansFrom(tx, org, from)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	active := activeRecipes(tx, org)
	var out []SlotChange
	for _, row := range rows {
		var n int64
		if err := tx.Model(&models.WeekPlanSlot{}).Where(`week_plan_id = ? AND date >= ? AND recipe_id IS NOT NULL AND source <> ?
			AND recipe_id NOT IN (SELECT id FROM recipes WHERE organization_id = ? AND is_active)`,
			row.ID, from, string(weekplan.SourcePack), org).Count(&n).Error; err != nil {
			return nil, err
		}
		if n == 0 {
			continue
		}
		if err := lockWeek(tx, org, row.Week); err != nil {
			return nil, err
		}
		p, err := lockRow(tx, org, row.ID)
		if err != nil {
			return nil, err
		}
		if p.Row.State == models.PlanSuperseded {
			continue
		}
		keys := p.goneKeys(active, from)
		ch, ok, err := p.replanGone(tx, org, keys, nil)
		if err != nil {
			return nil, err
		}
		if !ok {
			// Не сошлось — как раньше: утверждённому плану «нужно пересобрать» (у черновика пересборка и так впереди).
			if p.Row.State != models.PlanApproved {
				continue
			}
			for _, k := range keys {
				if !p.hasReason(RebuildRecipeGone, k) {
					p.Rebuild = append(p.Rebuild, weekplan.Reason{Code: RebuildRecipeGone,
						Params: map[string]any{"slot": k.String(), "recipe_id": p.slotPlan(k).RecipeID}})
				}
			}
		}
		if err := p.write(tx, 0, p.times(tx)); err != nil {
			return nil, err
		}
		out = append(out, ch...)
	}
	return out, nil
}

// RevertGone — рецепт recipe вернулся в дом (новая оценка 3–5): слоты с дня from, где его заменило убирание removed
// (пометка ReasonRecipeRemoved с тем же removed_at) и с тех пор не пересобирали, снова им. Замены от прежних убираний
// (убрали руками, вернули, снова убрали оценкой) не возвращаются. Внутри транзакции вызывающего, после batches.Lock.
func RevertGone(tx *gorm.DB, org, recipe uint, removed *time.Time, from time.Time) ([]SlotChange, error) {
	stamp := removedStamp(removed)
	if stamp == "" {
		return nil, nil
	}
	rows, err := plansFrom(tx, org, from)
	if err != nil {
		return nil, err
	}
	var out []SlotChange
	for _, row := range rows {
		var n int64
		if err := tx.Model(&models.WeekPlanSlot{}).Where("week_plan_id = ? AND date >= ? AND reasons LIKE ?", row.ID, from,
			"%"+ReasonRecipeRemoved+"%").Count(&n).Error; err != nil {
			return nil, err
		}
		if n == 0 {
			continue
		}
		if err := lockWeek(tx, org, row.Week); err != nil {
			return nil, err
		}
		p, err := lockRow(tx, org, row.ID)
		if err != nil {
			return nil, err
		}
		if p.Row.State == models.PlanSuperseded {
			continue
		}
		restore := map[weekplan.SlotKey]uint{}
		var keys []weekplan.SlotKey
		for _, sp := range p.Core.Slots {
			if tdate(sp.Key.Date).Before(from) || sp.RecipeID == recipe {
				continue
			}
			for _, r := range sp.Reasons {
				if id, ok := recipeParam(r.Params["from_recipe"]); r.Code == ReasonRecipeRemoved && ok && id == recipe &&
					r.Params["removed_at"] == stamp {
					restore[sp.Key] = recipe
					keys = append(keys, sp.Key)
					break
				}
			}
		}
		if len(keys) == 0 {
			continue
		}
		ch, ok, err := p.replanGone(tx, org, keys, restore)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if err := p.write(tx, 0, p.times(tx)); err != nil {
			return nil, err
		}
		out = append(out, ch...)
	}
	return out, nil
}

// tomorrow — завтрашний день дома: с него убранный рецепт уходит из меню.
func tomorrow(db *gorm.DB, org uint) time.Time { return clock.OrgToday(db, org).AddDate(0, 0, 1) }
