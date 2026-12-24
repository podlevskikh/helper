package plans

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Черновик рядом с утверждённым планом той же недели (CR-20, прод 14.12.2026). «Обновить меню» у утверждённой недели
// собирало черновик заново: он менял блюда утверждённого плана (и прошедших дней), а плашка «В меню есть изменения»
// висела до конца недели. Теперь такой черновик — утверждённый план плюс то, что правда поменялось:
//   - новая еда (слота в утверждённом нет), еда в новое время или с другими порциями, рецепт ушёл из дома;
//   - закреплённое человеком в черновике («Заменить», ⟳, «Оставить»).
// Остальные блюда, готовки и прошедшие дни — как в утверждённом (weekplan.Replan от утверждённого). Ничего не
// отличается с сегодняшнего дня — черновика нет: сборка его не пишет, сверка и обход планировщика убирают.
// «Оставить как было» (Discard) убирает черновик руками.

// besideApproved — ядро черновика недели рядом с утверждённым approved. draft — прежний черновик (nil — нет): его
// закреплённое остаётся. keepNew — новые слоты держат блюдо прежнего черновика (сверка: черновик не перемешивается
// при каждой правке распорядка); «Обновить меню» подбирает их заново.
func besideApproved(tx *gorm.DB, org uint, approved, draft *Plan, keepNew bool) (*gathered, weekplan.Plan, map[weekplan.SlotKey]uint, error) {
	base := &Plan{Row: approved.Row, Core: approved.Core, Pinned: maps.Clone(approved.Pinned), atOf: approved.atOf}
	base.Core.Slots = slices.Clone(approved.Core.Slots)
	base.Core.Cooks = slices.Clone(approved.Core.Cooks)
	pins := pinsOf(approved)
	var changed []weekplan.SlotKey
	hold := map[weekplan.SlotKey]uint{} // новые слоты с блюдом прежнего черновика: держим, не закрепляя
	active := activeRecipes(tx, org)
	if draft != nil {
		for k, r := range pinsOf(draft) {
			if !active[r] {
				continue // рецепт ушёл из дома после закрепления: слот как в утверждённом (или похожее блюдо, goneKeys)
			}
			if sp := approved.slotPlan(k); sp == nil || sp.RecipeID != r {
				changed = append(changed, k)
			}
			pins[k] = r
			base.Pinned[k] = true
		}
		if keepNew {
			for _, sp := range draft.Core.Slots {
				if approved.slotPlan(sp.Key) == nil && sp.RecipeID != 0 && pins[sp.Key] == 0 {
					hold[sp.Key] = sp.RecipeID
				}
			}
		}
	}
	gone := base.goneKeys(active, tomorrow(tx, org))
	for _, k := range gone {
		delete(pins, k)
		delete(base.Pinned, k)
		delete(hold, k)
	}
	version := 0
	if draft != nil {
		version = draft.Row.Version
	}
	in := maps.Clone(pins)
	for k, r := range hold {
		if active[r] {
			in[k] = r
		}
	}
	g, err := gather(tx, org, approved.Row.Week, version+1, in, nil)
	if err != nil {
		return nil, weekplan.Plan{}, nil, err
	}
	core, err := base.replan(tx, g, gone, changed...)
	if errors.Is(err, ErrInvalid) {
		// Не сошлось от утверждённого — неделя заново, как при утверждении: закреплённое и стоящее в днях остаётся.
		log.Printf("plans: draft beside approved plan %d of org %d: %v", approved.Row.ID, org, err)
		core = weekplan.Build(g.in)
		if verr := weekplan.Validate(g.in, core); verr != nil {
			return nil, weekplan.Plan{}, nil, fmt.Errorf("%w: %v", ErrInvalid, verr)
		}
		carryReasons(approved.Core, &core)
	} else if err != nil {
		return nil, weekplan.Plan{}, nil, err
	}
	core.Warnings = append(core.Warnings, collected(tx, org, approved.Row.Week)...)
	return g, core, pins, nil
}

// SameFrom — у планов с дня from те же еды, блюда, порции, источники и готовки, включая того, кто готовит (CR-20:
// черновик ничего не меняет). Прошедшие дни не в счёт: их план уже не трогает. Причины и минуты не в счёт; закрепление
// того же блюда (Pinned) и вопросы (Pending) — не в ядре и не в счёт.
func SameFrom(a, b weekplan.Plan, from weekplan.Date) bool {
	return slices.Equal(planSig(a, from), planSig(b, from))
}

func planSig(p weekplan.Plan, from weekplan.Date) []string {
	var out []string
	for _, sp := range p.Slots {
		if sp.Key.Date < from {
			continue
		}
		out = append(out, fmt.Sprintf("s %s %d %d %s %d", sp.Key, sp.RecipeID, sp.Servings, sp.Source.Kind, sp.Source.PackID))
	}
	based := map[string]bool{}
	for _, c := range p.Cooks {
		if c.Base != nil && c.Base.PrepCookID != "" {
			based[c.Base.PrepCookID] = true
		}
	}
	for _, c := range p.Cooks {
		// Из чего собирают блюдо, решают запас и сверка, а не человек: само по себе это не «изменения в меню».
		if c.Date < from || c.Fixed || based[c.ID] {
			continue
		}
		c.Reasons, c.ActiveMin, c.Base = nil, 0, nil
		b, _ := json.Marshal(c)
		out = append(out, "c "+string(b))
	}
	slices.Sort(out)
	return out
}

// dropDraft — убрать черновик (строки слотов и готовок с ним). В дни черновик не шёл: убирать там нечего.
func dropDraft(tx *gorm.DB, id uint) error {
	for _, m := range []any{&models.WeekPlanSlot{}, &models.WeekPlanCook{}} {
		if err := tx.Where("week_plan_id = ?", id).Delete(m).Error; err != nil {
			return err
		}
	}
	return tx.Where("id = ? AND state = ?", id, models.PlanDraft).Delete(&models.WeekPlan{}).Error
}

// Discard — «Оставить как было»: черновик рядом с утверждённым планом уходит, утверждённый остаётся как был.
// Черновик без утверждённого плана (неделю ещё не утверждали) — ErrState: его утверждают или пересобирают.
func Discard(db *gorm.DB, org, id uint, expect int) (*Plan, error) {
	row, err := Load(db, org, id)
	if err != nil {
		return nil, err
	}
	var approvedID uint
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := lockWeek(tx, org, row.Row.Week); err != nil {
			return err
		}
		p, err := lockRow(tx, org, id)
		if err != nil {
			return err
		}
		if p.Row.State != models.PlanDraft {
			return ErrState
		}
		if expect != p.Row.Version {
			return ErrVersion
		}
		approved, err := find(tx, org, p.Row.Week, models.PlanApproved)
		if err != nil {
			return err
		}
		if approved == nil {
			return ErrState
		}
		approvedID = approved.Row.ID
		return dropDraft(tx, id)
	})
	if err != nil {
		return nil, err
	}
	return Load(db, org, approvedID)
}

// TidyDraft — обход планировщика: черновик рядом с утверждённым планом, который с сегодняшнего дня ничего не меняет
// (новая еда прошла, правку сделали в днях), уходит сам. true — убрали.
func TidyDraft(db *gorm.DB, org uint, week time.Time) bool {
	week = Monday(week)
	today := wdate(clock.OrgToday(db, org))
	var dropped bool
	err := db.Transaction(func(tx *gorm.DB) error {
		draft, approved, err := Week(tx, org, week)
		if err != nil || draft == nil || approved == nil || !SameFrom(approved.Core, draft.Core, today) {
			return err
		}
		if err := lockWeek(tx, org, week); err != nil {
			return err
		}
		p, err := lockRow(tx, org, draft.Row.ID)
		if err != nil || p.Row.State != models.PlanDraft || p.Row.Version != draft.Row.Version {
			return err // поправили в эту минуту: посмотрим на следующем обходе
		}
		dropped = true
		return dropDraft(tx, p.Row.ID)
	})
	if err != nil {
		log.Printf("plans: tidy draft of org %d week %s: %v", org, week.Format(dateFormat), err)
		return false
	}
	return dropped
}
