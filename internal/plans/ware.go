package plans

import (
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Посуда и техника в плане недели (Р11, Р23): рецепт, который в доме не приготовить, подбор не берёт (gather ставит
// weekplan.Recipe.NoWare). Здесь — что видно в плане и как черновики следуют за правкой посуды.

// EmptyWare — сколько мест плана пустые из-за посуды (no_kitchen_match).
func (p *Plan) EmptyWare() int {
	n := 0
	for _, sp := range p.Core.Slots {
		if emptyByWare(sp) {
			n++
		}
	}
	return n
}

func emptyByWare(sp weekplan.SlotPlan) bool {
	return sp.RecipeID == 0 && slices.ContainsFunc(sp.Reasons, func(r weekplan.Reason) bool { return r.Code == weekplan.ReasonNoKitchenMatch })
}

// SwapNoWare — черновики недель с текущей до горизонта после правки «Посуды и техники» (Р23): блюда, для которых
// посуды больше нет, меняются на похожие, а места, которые были пусты из-за посуды, заполняются, если рецепты
// появились. Остальные места те же. Не меняются: закреплённое, стоящее в заведённом дне, готовое из запаса, прошедшее,
// утверждённые недели и то, что черновик взял из утверждённой. Менять нечего — черновик не пишется и его версия та же,
// поэтому повторный вызов безопасен. Ответ — сколько черновиков изменилось.
//
// Звать после коммита своей транзакции, без замков: на каждую неделю здесь своя транзакция с замком недели (lockWeek).
// Черновик, который не сошёлся, остаётся как был (в журнале — почему).
func SwapNoWare(db *gorm.DB, org uint) (int, error) {
	if !LoadRules(db, org).Autoplan {
		return 0, nil
	}
	today := clock.OrgToday(db, org)
	var rows []models.WeekPlan
	if err := db.Select("id", "week").Where("organization_id = ? AND state = ? AND week BETWEEN ? AND ?", org, models.PlanDraft,
		Monday(today), Horizon(today)).Order("week").Find(&rows).Error; err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, r := range rows {
		changed := false
		err := db.Transaction(func(tx *gorm.DB) (err error) {
			changed, err = swapDraft(tx, org, r.ID, r.Week)
			return err
		})
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("draft %d: %w", r.ID, err))
		case changed:
			n++
		}
	}
	return n, errors.Join(errs...)
}

func swapDraft(tx *gorm.DB, org, id uint, week time.Time) (bool, error) {
	if err := lockWeek(tx, org, week); err != nil {
		return false, err
	}
	p, err := lockRow(tx, org, id)
	if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && p.Row.State != models.PlanDraft {
		return false, nil // пока ждали замок, черновик убрали или утвердили
	}
	if err != nil {
		return false, err
	}
	approved, err := find(tx, org, p.Row.Week, models.PlanApproved)
	if err != nil {
		return false, err
	}
	g, err := gather(tx, org, p.Row.Week, p.Row.Version+1, pinsOf(p), nil)
	if err != nil {
		return false, err
	}
	seeds, cooks := p.noWare(g.in, approved)
	if len(seeds) == 0 && len(cooks) == len(p.Core.Cooks) {
		return false, nil
	}
	next := *p
	next.Core.Cooks = cooks
	core, err := next.replan(tx, g, nil, seeds...)
	if errors.Is(err, ErrInvalid) {
		log.Printf("plans: swap without kitchenware, draft %d of org %d: %v", id, org, err)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if SameFrom(p.Core, core, 0) {
		return false, nil // пустые места пустыми и остались
	}
	core.Warnings = append(core.Warnings, collected(tx, org, p.Row.Week)...)
	next.Core = core
	if err := next.write(tx, 0, g.at); err != nil {
		return false, err
	}
	return true, nil
}

// noWare — что в черновике менять: места с рецептом, для которого нет посуды, и места, пустые из-за неё; cooks — готовки
// плана без тех, что не кормят своих мест (гарнир к готовому, запас впрок) и которые теперь не приготовить.
func (p *Plan) noWare(in weekplan.Input, approved *Plan) (seeds []weekplan.SlotKey, cooks []weekplan.Cook) {
	hidden := map[uint]bool{}
	for _, r := range in.Recipes {
		hidden[r.ID] = r.NoWare
	}
	shown := map[weekplan.SlotKey]uint{}
	for _, s := range in.Slots {
		shown[s.Key] = max(s.Pin, s.Prefer) // задан один из двух
	}
	held := func(sp weekplan.SlotPlan) bool {
		if sp.Fixed || p.Pinned[sp.Key] || passed(in, sp.Key) {
			return true
		}
		if approved == nil {
			return false
		}
		was := approved.slotPlan(sp.Key)
		return was != nil && was.RecipeID == sp.RecipeID
	}
	for _, sp := range p.Core.Slots {
		switch {
		case held(sp) || sp.Source.Kind == weekplan.SourcePack:
		case emptyByWare(sp), hidden[sp.RecipeID] && shown[sp.Key] != sp.RecipeID:
			seeds = append(seeds, sp.Key)
		}
	}
	db := map[string]bool{}
	for _, c := range in.Cooks {
		db[c.ID] = true
	}
	for _, c := range p.Core.Cooks {
		own := len(c.Parts) == 0 || strings.HasPrefix(c.ID, weekplan.SideCookPrefix)
		if own && hidden[c.RecipeID] && !c.Fixed && !db[c.ID] && !passed(in, cookMoment(c)) && (approved == nil || approved.cook(c.ID) == nil) {
			continue
		}
		cooks = append(cooks, c)
	}
	return seeds, cooks
}

// cookMoment — день и время готовки (в еде или в дне готовки впрок).
func cookMoment(c weekplan.Cook) weekplan.SlotKey {
	if c.Slot != nil {
		return *c.Slot
	}
	return weekplan.SlotKey{Date: c.Date, Time: c.Start}
}
