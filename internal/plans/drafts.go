package plans

import (
	"errors"
	"log"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// SyncDrafts — черновики недель с текущей до горизонта после правки распорядка: еды стало больше или меньше, время
// сдвинули — черновик дособирается сам (replan: новое и ушедшее, остальные слоты как были), а не ждёт первой правки.
// Иначе в «Проверке меню» новых еды нет, а удалённые ещё стоят (QA релиза 20, A6). Не сошлось — черновик как был:
// при утверждении его всё равно дособерут.
func SyncDrafts(db *gorm.DB, org uint) {
	if !LoadRules(db, org).Autoplan {
		return
	}
	today := clock.OrgToday(db, org)
	var ids []uint
	db.Model(&models.WeekPlan{}).Where("organization_id = ? AND state = ? AND week BETWEEN ? AND ?", org, models.PlanDraft,
		Monday(today), Horizon(today)).Order("week").Pluck("id", &ids)
	for _, id := range ids {
		if err := syncDraft(db, org, id); err != nil {
			log.Printf("plans: sync draft %d of org %d: %v", id, org, err)
		}
	}
}

func syncDraft(db *gorm.DB, org, id uint) error {
	row, err := Load(db, org, id)
	if err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := lockWeek(tx, org, row.Row.Week); err != nil {
			return err
		}
		p, err := lockRow(tx, org, id)
		if err != nil || p.Row.State != models.PlanDraft {
			return err
		}
		pins := pinsOf(p)
		g, err := gather(tx, org, p.Row.Week, p.Row.Version+1, pins, nil)
		if err != nil {
			return err
		}
		if sameSlots(p.Core, g.in) {
			return nil
		}
		core, err := p.replan(tx, g, nil)
		if errors.Is(err, ErrInvalid) {
			log.Printf("plans: sync draft %d of org %d: %v", id, org, err)
			return nil
		}
		if err != nil {
			return err
		}
		core.Warnings = append(core.Warnings, collected(tx, org, p.Row.Week)...)
		p.Core = core
		for k := range p.Pinned {
			if p.slotPlan(k) == nil {
				delete(p.Pinned, k)
			}
		}
		if err := p.write(tx, 0, g.at); err != nil {
			return err
		}
		p.atOf = g.at
		return nil
	})
}

// sameSlots — в черновике те же слоты, что даёт распорядок сейчас.
func sameSlots(core weekplan.Plan, in weekplan.Input) bool {
	if len(core.Slots) != len(in.Slots) {
		return false
	}
	have := make(map[weekplan.SlotKey]bool, len(core.Slots))
	for _, sp := range core.Slots {
		have[sp.Key] = true
	}
	for _, s := range in.Slots {
		if !have[s.Key] {
			return false
		}
	}
	return true
}
