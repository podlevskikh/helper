package plans

import (
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"time"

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
		if err := syncDraft(db, org, id, false); err != nil {
			log.Printf("plans: sync draft %d of org %d: %v", id, org, err)
		}
	}
}

func syncDraft(db *gorm.DB, org, id uint, force bool) error {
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
		approved, err := find(tx, org, p.Row.Week, models.PlanApproved)
		if err != nil {
			return err
		}
		if approved != nil {
			return syncBeside(tx, org, approved, p)
		}
		pins := pinsOf(p)
		g, err := gather(tx, org, p.Row.Week, p.Row.Version+1, pins, nil)
		if err != nil {
			return err
		}
		if !force && sameSlots(p.Core, g.in) && samePrep(p.Row.PrepDays, g.in) {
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

// syncBeside — черновик рядом с утверждённым планом (CR-20): собирается заново от утверждённого (его блюда, новая
// еда, закреплённое в черновике); ничего не меняет с сегодняшнего дня — уходит; вышло то же, что было, — не пишем
// (версия не растёт, правка владелицы в эту минуту не получит 409).
func syncBeside(tx *gorm.DB, org uint, approved, p *Plan) error {
	g, core, pins, err := besideApproved(tx, org, approved, p, true)
	if errors.Is(err, ErrInvalid) {
		log.Printf("plans: sync draft %d of org %d: %v", p.Row.ID, org, err)
		return nil
	}
	if err != nil {
		return err
	}
	if SameFrom(approved.Core, core, wdate(clock.OrgToday(tx, org))) {
		return dropDraft(tx, p.Row.ID)
	}
	same := SameFrom(p.Core, core, 0) && len(pins) == len(pinsOf(p)) && p.Row.PrepDays == prepSig(g.in)
	for k, r := range pins {
		same = same && p.Pinned[k] && p.slotPlan(k) != nil && p.slotPlan(k).RecipeID == r
	}
	if same {
		return nil
	}
	p.Row.PrepDays = prepSig(g.in)
	p.Core = core
	p.Pinned = map[weekplan.SlotKey]bool{}
	for k := range pins {
		p.Pinned[k] = true
	}
	if err := p.write(tx, 0, g.at); err != nil {
		return err
	}
	p.atOf = g.at
	return nil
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

// prepSig — дни готовки впрок входа: «дата начало минуты кто» через «;» (без Busy: его считает соседняя неделя).
// Только у домов пачки: у остальных пусто, и сверка их не трогает.
func prepSig(in weekplan.Input) string {
	if !in.PrepLink {
		return ""
	}
	out := make([]string, 0, len(in.PrepDays))
	for _, d := range in.PrepDays {
		out = append(out, fmt.Sprintf("%s %s %d %d", d.Date, d.Start, d.DurationMin, d.PersonID))
	}
	sort.Strings(out)
	return strings.Join(out, ";")
}

// samePrep — дни готовки впрок те же, с которыми собран план. Старый план (пусто) — те же.
func samePrep(was string, in weekplan.Input) bool {
	return was == "" || was == prepSig(in)
}

// prepDiff — дни, у которых готовка впрок появилась, ушла или сдвинулась.
func prepDiff(was, now string) []string {
	by := func(sig string) map[string]string {
		m := map[string]string{}
		for _, e := range strings.Split(sig, ";") {
			if e != "" {
				m[strings.SplitN(e, " ", 2)[0]] = e
			}
		}
		return m
	}
	a, b := by(was), by(now)
	var out []string
	for d, e := range a {
		if b[d] != e {
			out = append(out, d)
		}
	}
	for d := range b {
		if _, ok := a[d]; !ok {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

// PrepChanged — в день date завели, убрали или перенесли разовую готовку впрок (NEW-07). Черновик недели
// дособирается сразу; в утверждённом плане — «нужно пересобрать» prep_changed {date}.
func PrepChanged(db *gorm.DB, org uint, date time.Time) {
	date = clock.Day(date)
	if !LoadRules(db, org).Autoplan || date.Before(clock.OrgToday(db, org)) {
		return
	}
	checkPrep(db, org, Monday(date), date.Format(dateFormat))
}

// CheckPrepDays — после правки «Ритма дома» (CR-17): у утверждённых планов с сегодня до горизонта сменились дни
// готовки впрок — «нужно пересобрать» prep_changed {date} на каждый такой день (черновики дособирает SyncDrafts).
func CheckPrepDays(db *gorm.DB, org uint) {
	if !LoadRules(db, org).Autoplan {
		return
	}
	today := clock.OrgToday(db, org)
	var weeks []time.Time
	db.Model(&models.WeekPlan{}).Where("organization_id = ? AND state = ? AND week BETWEEN ? AND ?", org, models.PlanApproved,
		Monday(today), Horizon(today)).Order("week").Pluck("week", &weeks)
	for _, w := range weeks {
		checkPrep(db, org, w, "")
	}
}

// checkPrep — план недели week сверяется с днями готовки впрок; day — день, который точно поменялся (разовая).
func checkPrep(db *gorm.DB, org uint, week time.Time, day string) {
	var row models.WeekPlan
	db.Where("organization_id = ? AND week = ? AND state IN ?", org, week, []string{models.PlanDraft, models.PlanApproved}).
		Order("id DESC").Limit(1).Find(&row)
	if row.ID == 0 {
		return
	}
	if row.State == models.PlanDraft {
		if err := syncDraft(db, org, row.ID, day != ""); err != nil {
			log.Printf("plans: prep changed, draft %d of org %d: %v", row.ID, org, err)
		}
		return
	}
	today := clock.OrgToday(db, org).Format(dateFormat)
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := lockWeek(tx, org, row.Week); err != nil {
			return err
		}
		p, err := lockRow(tx, org, row.ID)
		if err != nil || p.Row.State != models.PlanApproved {
			return err
		}
		g, err := gather(tx, org, p.Row.Week, p.Row.Version+1, pinsOf(p), nil)
		if err != nil {
			return err
		}
		sig := prepSig(g.in)
		var days []string
		if p.Row.PrepDays != "" {
			days = prepDiff(p.Row.PrepDays, sig)
		}
		if day != "" && !slices.Contains(days, day) {
			days = append(days, day)
		}
		if sig == p.Row.PrepDays && len(days) == 0 {
			return nil
		}
		have := map[string]bool{}
		for _, r := range p.Rebuild {
			if r.Code == RebuildPrepChanged {
				have[fmt.Sprint(r.Params["date"])] = true
			}
		}
		for _, d := range days {
			if d >= today && !have[d] {
				p.Rebuild = append(p.Rebuild, weekplan.Reason{Code: RebuildPrepChanged, Params: map[string]any{"date": d}})
			}
		}
		p.Row.PrepDays = sig
		return p.write(tx, 0, p.atOf)
	})
	if err != nil {
		log.Printf("plans: prep changed, plan %d of org %d: %v", row.ID, org, err)
	}
}
