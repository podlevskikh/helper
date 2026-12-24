package plans

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/shopping"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Сверка план ↔ задачи дней — одна функция (Sync), по образцу batches.SyncTx. Зовётся при утверждении, при заведении
// дня (routines.ProjectDay), после событий 6.6 и часовым обходом. Делает две вещи:
//   - проекция: блюдо дня без рецепта, которому план дал источник, получает его (готовка здесь, часть «на несколько
//     раз» или дня заготовки, пакет запаса);
//   - сверка: расхождение не отменяется молча. Ручная правка дня закрепляет слот в плане; еды, которой больше нет
//     (рутину удалили или поставили на паузу, «Не делать», блюдо убрали), нет и в плане. Готовки, связанные с такими
//     слотами (часть, пакет, готовка на несколько раз), план пересобирает сам (heal): остальные слоты остаются как
//     были (у перенесённой еды — свой слот в новое время). «Нужно пересобрать» — только если так не сошлось.

// Коды причин «нужно пересобрать» (тексты — на клиенте).
const (
	RebuildSlotMoved   = "slot_moved"   // {slot, to}: время еды в распорядке сменили
	RebuildSlotGone    = "slot_gone"    // {slot}: еды больше нет (пауза, удалили, «Не делать», блюдо убрали), а убрать слот не сошлось
	RebuildSlotNew     = "slot_new"     // {routine_id, date, time, position}: новая еда, в плане её нет
	RebuildSlotEdited  = "slot_edited"  // {slot, recipe_id}: блюдо поменяли руками, а оно было частью готовки
	RebuildRecipeGone  = "recipe_gone"  // {slot, recipe_id}: рецепт удалили или выключили
	RebuildProjectFail = "project_fail" // {slot, error}: план не встал в день (пакет уже взяли, день заготовки прошёл)
	RebuildPrepMissed  = "prep_missed"  // {date}: день заготовки не состоялся, пересобрали
	RebuildPrepChanged = "prep_changed" // {date}: готовку впрок завели, убрали или перенесли (дом с флагом пачки, CR-17)
)

// waitHours — меньше стольких часов до дня, а плана нет — блюда ставит PickRecipe, как раньше (PRD 6.1).
const waitHours = 48

func init() {
	routines.PlanWait = wait
	routines.PrepMoved = func(db *gorm.DB, org uint, date time.Time) {
		if features.PrepLink(org) && !routines.InTx(db) { // внутри чужой транзакции — порядок замков; досверит правка плана
			PrepChanged(db, org, date)
		}
	}
	batches.HeldPrep = heldPrep
	batches.PlanDay = Active
	shopping.PlanWaiting = Waiting
	routines.ProjectDay = func(db *gorm.DB, org uint, date time.Time) {
		if err := Sync(db, org, date); err != nil {
			log.Printf("plans: sync %s for org %d: %v", date.Format(dateFormat), org, err)
		}
	}
}

// wait — день в неделе автоплана: блюда дня ставит план, а не PickRecipe. Утверждённый план есть — ждём проекцию;
// плана нет — ждём его («соберётся в чт»), если до дня не меньше 48 часов.
func wait(db *gorm.DB, org uint, date time.Time) bool {
	if !LoadRules(db, org).Autoplan {
		return false
	}
	if row, err := Covering(db, org, date); err == nil && row != nil {
		return true
	}
	return !soon(db, org, date)
}

// soon — до начала дня меньше 48 часов по часам дома.
func soon(db *gorm.DB, org uint, date time.Time) bool {
	loc := clock.OrgLocation(db, org)
	start := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, loc)
	return start.Sub(clock.Now()) < waitHours*time.Hour
}

// Waiting — день ждёт план недели (для «Взять из меню», причина waiting_plan).
func Waiting(db *gorm.DB, org uint, date time.Time) bool {
	if !LoadRules(db, org).Autoplan {
		return false
	}
	row, err := Covering(db, org, date)
	return err == nil && row == nil && !soon(db, org, date)
}

// SyncWeek — сверка всех заведённых дней недели, по дню за раз.
func SyncWeek(db *gorm.DB, org uint, week time.Time) error {
	week = Monday(week)
	var errs []error
	for i := 0; i < 7; i++ {
		if err := syncDate(db, org, week.AddDate(0, 0, i)); err != nil {
			errs = append(errs, err)
		}
	}
	settleBases(db, org, week, week.AddDate(0, 0, 6))
	return errors.Join(errs...)
}

// SyncDates — сверка дней (после событий: правка рутины, решение на день, замена блюда).
func SyncDates(db *gorm.DB, org uint, dates ...time.Time) {
	syncDates(db, org, dates)
	settleBases(db, org, dates...)
}

func syncDates(db *gorm.DB, org uint, dates []time.Time) {
	seen := map[string]bool{}
	for _, d := range dates {
		k := d.Format(dateFormat)
		if seen[k] {
			continue
		}
		seen[k] = true
		if err := syncDate(db, org, d); err != nil {
			log.Printf("plans: sync %s for org %d: %v", k, org, err)
		}
	}
}

// SyncFrom — сверка утверждённых недель с сегодняшнего дня (правка распорядка, удаление рецепта).
func SyncFrom(db *gorm.DB, org uint) {
	today := clock.OrgToday(db, org)
	var weeks []time.Time
	db.Model(&models.WeekPlan{}).Where("organization_id = ? AND state = ? AND week BETWEEN ? AND ?", org, models.PlanApproved,
		Monday(today), Horizon(today)).Order("week").Pluck("week", &weeks)
	var dates []time.Time
	for _, w := range weeks {
		for i := 0; i < 7; i++ {
			if d := clock.Day(w.UTC()).AddDate(0, 0, i); !d.Before(today) {
				dates = append(dates, d)
			}
		}
	}
	syncDates(db, org, dates)
	settleBases(db, org, dates...)
}

// Sync — сверка утверждённого плана с днём date. Сначала без замков: нечего делать — выходим (зовётся часто).
func Sync(db *gorm.DB, org uint, date time.Time) error {
	err := syncDate(db, org, date)
	if err == nil {
		settleBases(db, org, clock.Day(date))
	}
	return err
}

func syncDate(db *gorm.DB, org uint, date time.Time) error {
	date = clock.Day(date)
	err := syncDay(db, org, date)
	if err == nil {
		openEaters(db, org, date)
	}
	return err
}

// openEaters — день заготовки date заведён, а готовки плана в нём нет: она встаёт вместе с частью, когда заводят день
// еды, которая её ест. День заготовки, открытый заранее, был пустым («Готовок пока нет»), хотя план пишет «готовится
// в день заготовки» (QA релиза 20, S1). Заводим дни этих еды (их сверка ставит часть и саму готовку), заведённые —
// досверяем. Дни еды позже дня заготовки (H1), так что цепочка дней заготовки кончается в неделе плана.
func openEaters(db *gorm.DB, org uint, date time.Time) {
	if routines.InTx(db) || date.Before(clock.OrgToday(db, org)) || !LoadRules(db, org).Autoplan {
		return // внутри чужой транзакции (порядок замков), прошедший день (H8), автоплан выключен — как syncDay
	}
	var preps []uint
	db.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("ds.organization_id = ? AND ds.date = ? AND schedule_tasks.task_type = ?", org, date, models.TaskPrep).
		Pluck("schedule_tasks.id", &preps)
	if len(preps) == 0 {
		return
	}
	row, err := Covering(db, org, date)
	if err != nil || row == nil {
		return
	}
	p, err := read(db, *row)
	if err != nil {
		return
	}
	wd := wdate(date)
	seen := map[weekplan.Date]bool{}
	var eaters []weekplan.Date
	for _, c := range p.Core.Cooks {
		if c.Slot != nil || c.Date != wd {
			continue
		}
		var n int64
		db.Model(&models.Cook{}).Where("task_id IN ? AND recipe_id = ? AND prep = ? AND state <> ?", preps, c.RecipeID, true,
			models.CookCancelled).Count(&n)
		if n > 0 {
			continue
		}
		for _, part := range c.Parts {
			if d := part.Slot.Date; d > wd && !seen[d] {
				seen[d] = true
				eaters = append(eaters, d)
			}
		}
	}
	slices.Sort(eaters)
	for _, d := range eaters {
		day := tdate(d)
		s, err := models.EnsureDailySchedule(db, org, day, false)
		if err != nil {
			log.Printf("plans: eaters of prep %s for org %d: %v", date.Format(dateFormat), org, err)
			continue
		}
		if !routines.MaterializeDay(db, org, &s, day) { // заведён раньше: сверка (новый день сверяет MaterializeDay)
			if err := Sync(db, org, day); err != nil {
				log.Printf("plans: sync %s for org %d: %v", d, org, err)
			}
		}
	}
}

// syncDay — Sync без дней еды дня заготовки.
func syncDay(db *gorm.DB, org uint, date time.Time) error {
	row, err := Covering(db, org, date)
	if err != nil || row == nil {
		return err
	}
	if date.Before(clock.OrgToday(db, org)) || !LoadRules(db, org).Autoplan {
		return nil // прошедшие дни не трогаем (H8); автоплан выключили — дни живут сами, план не навязываем
	}
	p, err := read(db, *row)
	if err != nil {
		return err
	}
	ds, err := loadDays(db, org, date, date)
	if err != nil {
		return err
	}
	if len(diff(db, org, p, ds, date)) == 0 {
		return nil
	}
	var raised bool
	var grew []weekplan.Date
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := shopping.LockLive(tx, org); err != nil {
			return err
		}
		if err := batches.Lock(tx, org); err != nil {
			return err
		}
		if err := lockWeek(tx, org, Monday(date)); err != nil {
			return err
		}
		p, err := lockRow(tx, org, row.ID)
		if err != nil {
			return err
		}
		if p.Row.State != models.PlanApproved {
			return nil
		}
		if err := routines.LockDay(tx, org, date); err != nil {
			return err
		}
		before := p.Row.NeedsRebuild
		var changed bool
		changed, grew, err = apply(tx, org, p, date)
		if err != nil || !changed {
			return err
		}
		if err := p.write(tx, 0, p.times(tx)); err != nil {
			return err
		}
		raised = !before && p.Row.NeedsRebuild
		return shopping.SyncTx(tx, org, nil) // список только уменьшается (SHOP-48)
	})
	if err == nil && raised {
		notifyRebuild(db, org, p.Row.Week)
	}
	if err == nil {
		notifyGuests(db, org, grew)
	}
	return err
}

// notifyGuests — порций стало больше после утверждения (гости, PRD 6.6), а продукты дня готовки уже в списке: список
// сам не растёт (SHOP-48), владелице — добавить продукты «Взять из меню». Не собирали — «Взять из меню» и так покажет.
func notifyGuests(db *gorm.DB, org uint, days []weekplan.Date) {
	seen := map[weekplan.Date]bool{}
	for _, d := range days {
		if seen[d] {
			continue
		}
		seen[d] = true
		var n int64
		db.Model(&models.ShoppingMenuDish{}).Where("organization_id = ? AND date = ?", org, d.String()).Count(&n)
		if n > 0 {
			notify.PlanGuests(db, org, d.String())
		}
	}
}

// action — что сверка сделает со слотом.
type action struct {
	kind string // fill | prep | pin | servings | rebuild | pick | drop | absorb | add | unflag
	slot weekplan.SlotKey
	meal *dayMeal
	why  weekplan.Reason
	got  uint // рецепт в дне (pin)
	sv   models.Halves
}

// diff — расхождения плана с днём date (только чтение).
func diff(db *gorm.DB, org uint, p *Plan, ds *days, date time.Time) []action {
	wd := wdate(date)
	var out []action
	if !ds.made[wd] {
		return ahead(db, org, p, date)
	}
	recipes := activeRecipes(db, org)
	now := weekplan.Input{Now: clock.Now(), Location: clock.OrgLocation(db, org)}
	past := func(k weekplan.SlotKey) bool { return passed(now, k) }
	inPlan := map[weekplan.SlotKey]bool{}
	settled := map[string]bool{} // слоты, где день совпадает с планом: пометки про них ни о чём
	for _, sp := range p.Core.Slots {
		if sp.Key.Date != wd {
			continue
		}
		inPlan[sp.Key] = true
		at := p.at(sp.Key)
		m := ds.meals[mealKey{sp.Key.RoutineID, wd, at}]
		if m == nil {
			if past(sp.Key) {
				continue // еда сегодня уже прошла: это история дня, план её не трогает (H8)
			}
			// Слот уходит из плана (у еды, которую перенесли, — свой слот в новое время); не сошлось — эта пометка.
			why := weekplan.Reason{Code: RebuildSlotGone, Params: map[string]any{"slot": sp.Key.String()}}
			for k := range ds.meals {
				if k.routine == sp.Key.RoutineID && k.date == wd && k.at != at {
					why = weekplan.Reason{Code: RebuildSlotMoved, Params: map[string]any{"slot": sp.Key.String(), "to": k.at}}
				}
			}
			out = append(out, action{kind: "drop", slot: sp.Key, why: why})
			continue
		}
		dish := m.dishes[sp.Key.Position]
		if dish == nil {
			out = append(out, action{kind: "drop", slot: sp.Key, meal: m,
				why: weekplan.Reason{Code: RebuildSlotGone, Params: map[string]any{"slot": sp.Key.String()}}})
			continue
		}
		if p.hasReason(RebuildSlotEdited, sp.Key) {
			out = append(out, action{kind: "absorb", slot: sp.Key, meal: m}) // правку дня план ещё не принял: принять
		}
		got := uint(0)
		if dish.RecipeID != nil {
			got = *dish.RecipeID
		} else if b := m.eats[sp.Key.Position]; b != nil {
			got = b.RecipeID
		}
		free := dish.RecipeID == nil && dish.BatchID == nil && m.eats[sp.Key.Position] == nil
		if sv := m.servings(sp.Key.Position); weekplan.Halves(sv) != sp.Servings && !m.task.Completed {
			out = append(out, action{kind: "servings", slot: sp.Key, meal: m, sv: sv})
		}
		owed := got == sp.RecipeID && p.prepOwed(db, org, sp, m, past(sp.Key))
		// NEW-06: покупное без рецепта по плану в этом блюде, а блюдо пустое — его ещё надо поставить.
		bought := free && boughtPack(sp) && !past(sp.Key) && !m.hasBatch(sp.Source.PackID)
		if got == sp.RecipeID && (sp.RecipeID == 0 || recipes[sp.RecipeID]) && !owed && !bought {
			settled[sp.Key.String()] = true
		}
		switch {
		case bought:
			out = append(out, action{kind: "fill", slot: sp.Key, meal: m})
		case owed && recipes[sp.RecipeID] && !p.hasReason(RebuildProjectFail, sp.Key):
			out = append(out, action{kind: "prep", slot: sp.Key, meal: m})
		case got == sp.RecipeID:
		case free && p.prepRemoved(db, org, sp, m):
			if !m.task.Completed && !past(sp.Key) {
				out = append(out, action{kind: "replace", slot: sp.Key, meal: m})
			}
		case free && sp.RecipeID != 0 && !recipes[sp.RecipeID]:
			out = append(out, gone(db, org, sp, date, m))
		case free && sp.RecipeID != 0:
			out = append(out, action{kind: "fill", slot: sp.Key, meal: m})
		case free:
			// План здесь не готовит (без готовки, нет источника) — блюдо ждёт, предупреждение в плане.
		case !p.Pinned[sp.Key] && (sp.RecipeID != 0 && recipes[sp.RecipeID] || boughtPack(sp)) && changedFrom(sp) == got &&
			dish.BatchID == nil && m.eats[sp.Key.Position] == nil && !m.task.Completed && !past(sp.Key):
			// CR-02: план недели (до утверждения) сменил блюдо, которое уже стояло в дне, — ставим в день план, а не
			// закрепляем старое как правку человека.
			out = append(out, action{kind: "swap", slot: sp.Key, meal: m, got: got})
		case !p.Pinned[sp.Key] || sp.RecipeID != got:
			out = append(out, action{kind: "pin", slot: sp.Key, meal: m, got: got})
		}
	}
	// Еды дня, которых в плане нет (новая рутина или новое время): план берёт их сам (add, heal); не сошлось — «нужно
	// пересобрать»; меньше 48 часов — PickRecipe.
	planned := map[uint]map[int]bool{}
	wanted := map[string]bool{} // слоты дня, которые план мог бы взять
	keys := make([]mealKey, 0, len(ds.meals))
	for k := range ds.meals {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].routine < keys[j].routine || (keys[i].routine == keys[j].routine && keys[i].at < keys[j].at)
	})
	for _, k := range keys {
		m := ds.meals[k]
		if m.task.Completed || m.task.TaskType == models.TaskPrep {
			continue
		}
		poss := make([]int, 0, len(m.dishes))
		for pos := range m.dishes {
			poss = append(poss, pos)
		}
		sort.Ints(poss)
		for _, pos := range poss {
			sk := k.slot(pos)
			if inPlan[sk] {
				continue
			}
			if _, ok := planned[k.routine]; !ok {
				planned[k.routine] = plannedDishes(db, org, k.routine, date)
			}
			if planned[k.routine][pos] {
				out = append(out, action{kind: "add", slot: sk, meal: m})
				wanted[sk.String()] = true
			}
			d := m.dishes[pos]
			if d.RecipeID == nil && d.BatchID == nil && d.DishTypeID != nil && soon(db, org, date) {
				out = append(out, action{kind: "pick", slot: sk, meal: m})
			}
			// Еду, которую план не возьмёт и при пересборке (регулярной нет, блюдо добавлено руками), «новой едой» не
			// помечаем: «Обновить меню» эту пометку не сняло бы (QA 12.12.2026, A10).
			if planned[k.routine][pos] && !p.hasReason(RebuildSlotNew, sk) {
				out = append(out, action{kind: "rebuild", slot: sk, meal: m, why: weekplan.Reason{Code: RebuildSlotNew,
					Params: map[string]any{"slot": sk.String()}}})
			}
		}
	}
	// Повтор пометки, которая уже стоит, — не действие (и замена, которая уже не сошлась: пометка стоит). Слот, которого
	// нет, — действие и с пометкой: план убирает его сам (так лечатся планы, помеченные раньше).
	keep := out[:0]
	for _, a := range out {
		if (a.kind == "rebuild" || a.kind == "replan") && p.hasReason(a.why.Code, a.slot) {
			continue
		}
		keep = append(keep, a)
	}
	// «Новая еда» этого дня, которой больше нет (убрали из дня, удалили регулярную) или которую план не возьмёт, —
	// пометка ни о чём.
	for _, r := range p.Rebuild {
		if r.Code != RebuildSlotNew {
			continue
		}
		slot := fmt.Sprint(r.Params["slot"])
		if parts := strings.Split(slot, "/"); len(parts) == 4 && parts[1] == wd.String() && !wanted[slot] && !inPlanStr(inPlan, slot) {
			keep = append(keep, action{kind: "forget", why: r})
		}
	}
	keep = append(keep, settle(p, settled, settledDay)...)
	if len(p.stale()) > 0 {
		keep = append(keep, action{kind: "unflag"})
	}
	return keep
}

// settledDay — пометки, которые снимаются, когда слот в заведённом дне совпал с планом: еда на месте, в своё время,
// с блюдом плана, рецепт в доме. «Блюдо поменяли руками» не снимается: его снимает только принятие правки (absorb).
var settledDay = map[string]bool{RebuildSlotGone: true, RebuildSlotMoved: true, RebuildRecipeGone: true,
	RebuildProjectFail: true}

// settledAhead — то же для незаведённого дня (проекции там не было: «не встал в день» не про него).
var settledAhead = map[string]bool{RebuildSlotGone: true, RebuildSlotMoved: true, RebuildRecipeGone: true}

// settle — снять пометки codes про слоты settled: день с планом сошёлся, а пометка осталась (поставлена раньше, день
// потом завели заново). Иначе красная плашка висит, а «Обновить меню» её не уберёт (прод 13.12.2026, план 4).
func settle(p *Plan, settled map[string]bool, codes map[string]bool) []action {
	var out []action
	for _, r := range p.Rebuild {
		if codes[r.Code] && settled[fmt.Sprint(r.Params["slot"])] {
			out = append(out, action{kind: "forget", why: r})
		}
	}
	return out
}

func inPlanStr(in map[weekplan.SlotKey]bool, slot string) bool {
	for k := range in {
		if k.String() == slot {
			return true
		}
	}
	return false
}

// ahead — день ещё не заведён: рецепт плана выключили или удалили, еды больше нет (пауза, удаление, другие дни
// рутины, «Не делать», некому готовить) — слот уходит из плана сразу, а не когда день заведётся (PRD 6.6).
func ahead(db *gorm.DB, org uint, p *Plan, date time.Time) []action {
	wd := wdate(date)
	var recipes map[uint]activeRecipe
	var meals map[uint]plannedMeal
	var out []action
	settled := map[string]bool{}
	for _, sp := range p.Core.Slots {
		if sp.Key.Date != wd || sp.Fixed {
			continue
		}
		if meals == nil {
			meals = plannedOn(db, org, p, date)
		}
		m, ok := meals[sp.Key.RoutineID]
		d, has := m.dishes[sp.Key.Position]
		// Удалили, пауза, не по правилу, «Не делать», блюдо убрали, время поменяли — слот уходит (у еды в новое время
		// свой слот, с тем же блюдом: keepRecipes).
		if !ok || !has || !m.times[p.at(sp.Key)] {
			out = append(out, action{kind: "drop", slot: sp.Key,
				why: weekplan.Reason{Code: RebuildSlotGone, Params: map[string]any{"slot": sp.Key.String()}}})
			continue
		}
		if recipes == nil {
			recipes = activeRecipeTypes(db, org)
		}
		types := d.DishTypes()
		if p.fedByOtherMeal(sp) {
			// Часть готовки другой еды (обед — остаток ужина): тип блюда — той еды, ядро это проверило (Validate).
			if r, ok := recipes[sp.RecipeID]; ok {
				types = append(slices.Clone(types), r.dishType)
			}
		}
		if r, active := recipes[sp.RecipeID]; sp.RecipeID == 0 || (active && slices.Contains(types, r.dishType)) {
			settled[sp.Key.String()] = true
		}
		switch r, active := recipes[sp.RecipeID]; {
		case sp.RecipeID == 0:
			// Блюда нет (рецептов этого типа не было), а теперь подходящие есть (добавили тип блюда, рецепты): план
			// подбирает сам (QA 12.12.2026: «Полдник» в незаведённые дни — «нет подходящего рецепта»).
			if sp.Source.Kind == weekplan.SourceNone && m.cook && anyOfTypes(recipes, types, m.kid) {
				out = append(out, action{kind: "absorb", slot: sp.Key})
			}
		case !active:
			if sp.Source.Kind != weekplan.SourcePack {
				out = append(out, gone(db, org, sp, date, nil))
			}
		case !slices.Contains(types, r.dishType) && sp.Source.Kind != weekplan.SourcePack:
			out = append(out, action{kind: "absorb", slot: sp.Key}) // тип блюда у еды поменяли
		}
	}
	keep := out[:0]
	for _, a := range out {
		if a.kind == "drop" || a.kind == "absorb" || !p.hasReason(a.why.Code, a.slot) {
			keep = append(keep, a)
		}
	}
	keep = append(keep, settle(p, settled, settledAhead)...)
	if len(p.stale()) > 0 {
		keep = append(keep, action{kind: "unflag"})
	}
	return keep
}

// plannedMeal — еда регулярной в незаведённый день, как её возьмёт gather: блюда по номеру и времена.
type plannedMeal struct {
	dishes map[int]models.RoutineDish
	times  map[string]bool
	cook   bool // готовим в этой еде (не из запаса, не часть другой еды, не без готовки)
	kid    bool
}

// plannedOn — еды регулярных слотов плана в день date (незаведённый): регулярная на ходу, по правилу в этот день, не
// «Не делать», не перенесена (как gather). Несколько запросов на день, а не на регулярную: сверка зовётся после
// каждой правки.
func plannedOn(db *gorm.DB, org uint, p *Plan, date time.Time) map[uint]plannedMeal {
	out := map[uint]plannedMeal{}
	wd := wdate(date)
	var ids []uint
	for _, sp := range p.Core.Slots {
		if sp.Key.Date == wd && !slices.Contains(ids, sp.Key.RoutineID) {
			ids = append(ids, sp.Key.RoutineID)
		}
	}
	if len(ids) == 0 {
		return out
	}
	var list []models.Routine
	db.Preload("Dishes", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).
		Where("organization_id = ? AND id IN ? AND active = ? AND kind = ? AND start_date <= ?", org, ids, true, models.RoutineFood, date).
		Find(&list)
	off := map[uint]bool{}
	var skipped []uint
	db.Model(&models.RoutineSkip{}).Where("routine_id IN ? AND date = ?", ids, date).Pluck("routine_id", &skipped)
	var decided []uint
	db.Model(&models.RoutineDayDecision{}).Where("routine_id IN ? AND date = ? AND action IN ?", ids, date,
		[]string{models.DecisionSkip, models.DecisionMove}).Pluck("routine_id", &decided)
	for _, id := range append(skipped, decided...) {
		off[id] = true
	}
	for _, r := range list {
		if off[r.ID] || !routines.DueByRule(r, date) {
			continue
		}
		m := plannedMeal{dishes: map[int]models.RoutineDish{}, times: map[string]bool{}, kid: r.ForKid,
			cook: r.FeedMode == "" || r.FeedMode == models.FeedCook}
		for _, d := range r.DishesOn(r.Dishes, date) {
			m.dishes[d.Position] = d
		}
		for _, at := range routines.SlotTimes(r, date) {
			m.times[at] = true
		}
		out[r.ID] = m
	}
	return out
}

type activeRecipe struct {
	dishType uint
	kidOK    bool
	noWare   bool // посуды для него нет или это основа для других блюд: стоящее не трогаем, на пустое место не зовём
}

// activeRecipeTypes — рецепты дома, которые можно ставить, с типом блюда.
func activeRecipeTypes(db *gorm.DB, org uint) map[uint]activeRecipe {
	var rows []struct {
		ID         uint
		DishTypeID uint
		KidOK      bool
		Needs      kitchen.Needs  `gorm:"type:text"` // без тега gorm поле не разбирает
		Batch      *kitchen.Batch `gorm:"type:text"`
	}
	ware := models.LoadKitchen(db, org)
	db.Model(&models.Recipe{}).Select("id, dish_type_id, kid_ok, needs, batch").Where("organization_id = ? AND is_active = ?", org, true).Scan(&rows)
	out := make(map[uint]activeRecipe, len(rows))
	for _, r := range rows {
		out[r.ID] = activeRecipe{dishType: r.DishTypeID, kidOK: models.Recipe{KidOK: r.KidOK}.FeedsKid(),
			noWare: !ware.Cookable(r.Needs) || (&models.Recipe{Batch: r.Batch}).IsBase()}
	}
	return out
}

// anyOfTypes — есть что поставить на пустое место: рецепт этих типов, для которого хватает посуды.
func anyOfTypes(recipes map[uint]activeRecipe, types []uint, kid bool) bool {
	for _, r := range recipes {
		if !r.noWare && slices.Contains(types, r.dishType) && (!kid || r.kidOK) {
			return true
		}
	}
	return false
}

// gone — рецепта слота нет в доме (убран или удалён): с завтрашнего дня слот получает похожее блюдо (replan, без
// «нужно пересобрать», recipe-cleanup); сегодня — пометка, как раньше (сегодня блюда не меняем сами).
func gone(db *gorm.DB, org uint, sp weekplan.SlotPlan, date time.Time, m *dayMeal) action {
	why := weekplan.Reason{Code: RebuildRecipeGone, Params: map[string]any{"slot": sp.Key.String(), "recipe_id": sp.RecipeID}}
	if !date.Before(tomorrow(db, org)) {
		return action{kind: "replan", slot: sp.Key, meal: m, why: why}
	}
	return action{kind: "rebuild", slot: sp.Key, meal: m, why: why}
}

// activeRecipes — рецепты дома, которые можно ставить (в доме, не убранные).
func activeRecipes(db *gorm.DB, org uint) map[uint]bool {
	var ids []uint
	db.Model(&models.Recipe{}).Where("organization_id = ? AND is_active = ?", org, true).Pluck("id", &ids)
	out := make(map[uint]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func (p *Plan) hasReason(code string, k weekplan.SlotKey) bool {
	for _, r := range p.Rebuild {
		if r.Code == code && fmt.Sprint(r.Params["slot"]) == k.String() {
			return true
		}
	}
	return false
}

func (p *Plan) slotPlan(k weekplan.SlotKey) *weekplan.SlotPlan {
	for i := range p.Core.Slots {
		if p.Core.Slots[i].Key == k {
			return &p.Core.Slots[i]
		}
	}
	return nil
}

// fedByOtherMeal — слот ест часть готовки, которая готовится к другой еде (остаток ужина на обед, «на два раза»).
func (p *Plan) fedByOtherMeal(sp weekplan.SlotPlan) bool {
	if sp.Source.Kind != weekplan.SourcePart {
		return false
	}
	c := p.cook(sp.Source.CookID)
	return c != nil && c.Slot != nil && *c.Slot != sp.Key
}

func (p *Plan) cook(id string) *weekplan.Cook {
	for i := range p.Core.Cooks {
		if p.Core.Cooks[i].ID == id {
			return &p.Core.Cooks[i]
		}
	}
	return nil
}

// at — время слота, как его пишет задача дня (из строк плана).
func (p *Plan) at(k weekplan.SlotKey) string {
	if s, ok := p.atOf[k]; ok {
		return s
	}
	return k.Time.String()
}

// times — времена слотов для записи (из строк плана).
func (p *Plan) times(*gorm.DB) times {
	return times(p.atOf)
}

// apply — сверка дня под замками. changed — план изменился (закрепили слот, пометили, порции); grew — дни готовок,
// у которых порций стало больше (для уведомления о гостях).
func apply(tx *gorm.DB, org uint, p *Plan, date time.Time) (changed bool, grew []weekplan.Date, err error) {
	ds, err := loadDays(tx, org, date, date)
	if err != nil {
		return false, nil, err
	}
	acts := diff(tx, org, p, ds, date)
	// Рецепта слота нет в доме: сначала замена (пересборка этих слотов), потом сверка дня с новым планом.
	var gone []action
	for _, a := range acts {
		if a.kind == "replan" {
			gone = append(gone, a)
		}
	}
	if len(gone) > 0 {
		keys := make([]weekplan.SlotKey, len(gone))
		for i, a := range gone {
			keys[i] = a.slot
		}
		_, ok, err := p.replanGone(tx, org, keys, nil)
		if err != nil {
			return false, nil, err
		}
		changed = true
		if !ok { // не сошлось — как раньше, «нужно пересобрать»
			for _, a := range gone {
				p.Rebuild = append(p.Rebuild, a.why)
			}
		}
		acts = diff(tx, org, p, ds, date)
	}
	// План сменил блюдо, которое стояло в дне (CR-02): сначала они, чтобы пересборка ниже видела день уже по плану.
	swapped := false
	for _, a := range acts {
		if a.kind != "swap" {
			continue
		}
		if err := tx.Transaction(func(sp *gorm.DB) error { return swapDish(sp, org, p, a.meal, a.slot, a.got, date) }); err != nil {
			log.Printf("plans: swap %s for org %d: %v", a.slot, org, err)
			if !p.hasReason(RebuildProjectFail, a.slot) {
				p.Rebuild = append(p.Rebuild, weekplan.Reason{Code: RebuildProjectFail,
					Params: map[string]any{"slot": a.slot.String(), "error": errCode(err)}})
			}
		} else {
			p.markSwapped(a.slot) // замена сделана один раз: старое блюдо, которое человек вернёт потом, — его правка
		}
		swapped, changed = true, true
	}
	if swapped {
		if ds, err = loadDays(tx, org, date, date); err != nil {
			return false, nil, err
		}
		acts = diff(tx, org, p, ds, date)
	}
	// Блюдо убрали из готовки впрок, а место в еде кормила она: обычное блюдо вместо него.
	replaced := false
	for _, a := range acts {
		if a.kind != "replace" {
			continue
		}
		if err := p.replacePrep(tx, org, a.meal, a.slot, date); err != nil {
			return false, nil, err
		}
		replaced, changed = true, true
	}
	if replaced {
		if ds, err = loadDays(tx, org, date, date); err != nil {
			return false, nil, err
		}
		acts = diff(tx, org, p, ds, date)
	}
	// Еды больше нет, правка дня задела готовку (часть, пакет, готовка на несколько раз): план пересобирает связанное
	// сам, остальные слоты — как были. Не сошлось — «нужно пересобрать», как раньше.
	var heal, linked []weekplan.SlotKey
	for _, a := range acts {
		switch a.kind {
		case "drop", "absorb", "add":
			heal = append(heal, a.slot)
		case "pin":
			if p.pin(a.slot, a.got, a.meal) {
				heal = append(heal, a.slot)
				linked = append(linked, a.slot)
			}
			changed = true
		}
	}
	if len(heal) > 0 {
		ok, moved, err := p.heal(tx, org, heal)
		if err != nil {
			return false, nil, err
		}
		changed = changed || moved
		if !ok {
			for _, k := range linked {
				if !p.hasReason(RebuildSlotEdited, k) {
					p.Rebuild = append(p.Rebuild, weekplan.Reason{Code: RebuildSlotEdited,
						Params: map[string]any{"slot": k.String(), "recipe_id": p.slotPlan(k).RecipeID}})
				}
			}
		}
		acts = diff(tx, org, p, ds, date)
	}
	for _, a := range acts {
		switch a.kind {
		case "drop": // не сошлось — «нужно пересобрать»
			if !p.hasReason(a.why.Code, a.slot) {
				p.Rebuild = append(p.Rebuild, a.why)
				changed = true
			}
		case "unflag":
			if p.unflag() {
				changed = true
			}
		case "forget":
			if p.forget(a.why) {
				changed = true
			}
		case "servings":
			if sp := p.slotPlan(a.slot); sp != nil {
				if weekplan.Halves(a.sv) > sp.Servings {
					day := sp.Key.Date
					if c := p.cook(sp.Source.CookID); c != nil {
						day = c.Date // продукты покупают к дню готовки
					}
					grew = append(grew, day)
				}
				sp.Servings = weekplan.Halves(a.sv)
				changed = true
			}
		case "rebuild":
			p.Rebuild = append(p.Rebuild, a.why)
			changed = true
		case "pin":
			if p.pin(a.slot, a.got, a.meal) && !p.hasReason(RebuildSlotEdited, a.slot) {
				p.Rebuild = append(p.Rebuild, weekplan.Reason{Code: RebuildSlotEdited,
					Params: map[string]any{"slot": a.slot.String(), "recipe_id": a.got}})
			}
			changed = true
		case "pick":
			if err := pick(tx, a.meal, a.slot, date); err != nil {
				return false, nil, err
			}
		case "fill", "prep":
			// Каждый слот — своя точка сохранения: не встал (пакет взяли, день заготовки отмечен) — остальное встаёт,
			// а этот слот виден в «нужно пересобрать».
			put := func(sp *gorm.DB) error { return fill(sp, org, p, a.meal, a.slot, date) }
			if a.kind == "prep" {
				put = func(sp *gorm.DB) error { return owePrep(sp, org, p, a.meal, a.slot) }
			}
			if err := tx.Transaction(put); err != nil {
				log.Printf("plans: project %s for org %d: %v", a.slot, org, err)
				if !p.hasReason(RebuildProjectFail, a.slot) { // сверка идёт часто: одна пометка на слот, а не по разу на заход
					p.Rebuild = append(p.Rebuild, weekplan.Reason{Code: RebuildProjectFail,
						Params: map[string]any{"slot": a.slot.String(), "error": errCode(err)}})
					changed = true
				}
			}
		}
	}
	return changed, grew, nil
}

// changedFrom — рецепт, который стоял в дне до того, как план его сменил (причина dish_changed, CR-02) и который сверка
// ещё не заменила в дне; 0 — нет.
func changedFrom(sp weekplan.SlotPlan) uint {
	for _, r := range sp.Reasons {
		if r.Code == weekplan.ReasonDishChanged && r.Params["synced"] != true {
			if id, ok := recipeParam(r.Params["from_recipe"]); ok {
				return id
			}
		}
	}
	return 0
}

// markSwapped — день слота k уже по плану: причина dish_changed остаётся для экрана («Блюдо поменялось»), но с
// synced, и следующая сверка старое блюдо в дне считает правкой человека (pin), а не заменяет его снова.
func (p *Plan) markSwapped(k weekplan.SlotKey) {
	for i := range p.Core.Slots {
		if p.Core.Slots[i].Key != k {
			continue
		}
		for j, r := range p.Core.Slots[i].Reasons {
			if r.Code == weekplan.ReasonDishChanged {
				params := maps.Clone(r.Params)
				if params == nil {
					params = map[string]any{}
				}
				params["synced"] = true
				p.Core.Slots[i].Reasons[j].Params = params
			}
		}
	}
}

// swapDish — блюдо pos еды m — рецепт old, который план сменил (CR-02): блюдо освобождается и встаёт по плану, как
// пустое (fill). Подпись еды, если её не правили руками, — по новым блюдам. Блюдо уже другое — ничего.
func swapDish(tx *gorm.DB, org uint, p *Plan, m *dayMeal, k weekplan.SlotKey, old uint, date time.Time) error {
	d := m.dishes[k.Position]
	if d == nil {
		return nil
	}
	if err := recipelog.Tag(tx, recipelog.CauseDayBuild, recipelog.ReasonAutoPick); err != nil {
		return err
	}
	before := mealNames(tx, m.task.ID)
	res := tx.Model(&models.TaskDish{}).Where("id = ? AND recipe_id = ? AND batch_id IS NULL", d.ID, old).Update("recipe_id", nil)
	if res.Error != nil || res.RowsAffected == 0 {
		return res.Error
	}
	d.RecipeID = nil
	var n int64
	if err := tx.Model(&models.TaskDish{}).Where("task_id = ? AND recipe_id = ?", m.task.ID, old).Count(&n).Error; err != nil {
		return err
	}
	if n == 0 {
		if err := tx.Exec("DELETE FROM meal_recipes WHERE schedule_task_id = ? AND recipe_id = ?", m.task.ID, old).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.ScheduleTask{}).Where("id = ? AND recipe_id = ?", m.task.ID, old).Update("recipe_id", nil).Error; err != nil {
			return err
		}
	}
	if err := fill(tx, org, p, m, k, date); err != nil {
		return err
	}
	var r models.Routine
	if m.task.RoutineID != nil && tx.Select("id", "description").First(&r, *m.task.RoutineID).Error == nil && r.Description == "" {
		return tx.Model(&models.ScheduleTask{}).Where("id = ? AND description = ?", m.task.ID, before).
			Update("description", mealNames(tx, m.task.ID)).Error
	}
	return nil
}

// errCode — код ошибки проекции для клиента (без текста базы).
func errCode(err error) string {
	msg := err.Error()
	if len(msg) > 40 || strings.ContainsAny(msg, " :") {
		return "error"
	}
	return msg
}

// pin — ручная правка дня закрепляет слот (PRD 6.1): в плане теперь то, что стоит в дне, готовится здесь. true — слот
// был частью готовки или пакетом, и рецепт сменился: связанное с ним вызывающий пересобирает (heal), сверка сама ничего
// в днях не отменяет.
func (p *Plan) pin(k weekplan.SlotKey, got uint, m *dayMeal) bool {
	sp := p.slotPlan(k)
	if sp == nil {
		return false
	}
	linked := sp.Source.Kind == weekplan.SourcePart || sp.Source.Kind == weekplan.SourcePack
	if c := p.cook(sp.Source.CookID); c != nil && len(c.Parts) > 1 {
		linked = true
	}
	linked = linked && sp.RecipeID != got
	p.Pinned[k] = true
	if sp.RecipeID != got {
		sp.RecipeID = got
		sp.Source = weekplan.Source{Kind: weekplan.SourceCook}
		if b := m.eats[k.Position]; b != nil {
			sp.Source = weekplan.Source{Kind: weekplan.SourcePart, Place: weekplan.Place(b.Place), BeforeSalt: b.BeforeSalt}
			if b.BestBefore != nil {
				sp.Source = weekplan.Source{Kind: weekplan.SourcePack, PackID: b.ID, Place: weekplan.Place(b.Place), BeforeSalt: b.BeforeSalt}
			}
		}
		sp.Reasons = []weekplan.Reason{{Code: weekplan.ReasonPinned}}
	}
	return linked
}

// setDish — рецепт в блюдо без рецепта (как fillEmptyDishes): блюдо, приём пищи, подпись еды.
func setDish(tx *gorm.DB, m *dayMeal, pos int, rec uint) error {
	d := m.dishes[pos]
	if d == nil {
		return nil
	}
	before := mealNames(tx, m.task.ID)
	res := tx.Model(&models.TaskDish{}).Where("id = ? AND recipe_id IS NULL AND batch_id IS NULL", d.ID).Update("recipe_id", rec)
	if res.Error != nil || res.RowsAffected == 0 {
		return res.Error
	}
	d.RecipeID = &rec
	if m.task.BaseOff { // «Вернуть в запас» было про прежнее блюдо
		if err := batches.NewDish(tx, m.task.ID); err != nil {
			return err
		}
		m.task.BaseOff = false
	}
	if err := tx.Exec("INSERT INTO meal_recipes (schedule_task_id, recipe_id) VALUES (?, ?) ON CONFLICT DO NOTHING", m.task.ID, rec).Error; err != nil {
		return err
	}
	if err := tx.Model(&models.ScheduleTask{}).Where("id = ? AND recipe_id IS NULL", m.task.ID).Update("recipe_id", rec).Error; err != nil {
		return err
	}
	// Подпись еды — названия блюд, если её не правили руками и у рутины нет своего описания.
	var r models.Routine
	if m.task.RoutineID != nil && tx.Select("id", "description").First(&r, *m.task.RoutineID).Error == nil && r.Description == "" {
		return tx.Model(&models.ScheduleTask{}).Where("id = ? AND description = ?", m.task.ID, before).
			Update("description", mealNames(tx, m.task.ID)).Error
	}
	return nil
}

func mealNames(tx *gorm.DB, taskID uint) string {
	var ns []string
	tx.Model(&models.TaskDish{}).Select("recipes.name").Joins("JOIN recipes ON recipes.id = task_dishes.recipe_id").
		Where("task_dishes.task_id = ?", taskID).Order("task_dishes.position").Pluck("recipes.name", &ns)
	return strings.Join(ns, " · ")
}

// pick — еды нет в плане, а до дня меньше 48 часов: блюдо ставит PickRecipe, как без автоплана (PRD 6.1).
func pick(tx *gorm.DB, m *dayMeal, k weekplan.SlotKey, date time.Time, not ...uint) error {
	d := m.dishes[k.Position]
	var r models.Routine
	if d == nil || d.DishTypeID == nil || tx.First(&r, k.RoutineID).Error != nil {
		return nil
	}
	used := map[uint]bool{}
	for _, x := range m.dishes {
		if x.RecipeID != nil {
			used[*x.RecipeID] = true
		}
	}
	for _, id := range not {
		used[id] = true
	}
	rec := routines.PickRecipe(tx, r, models.RoutineDish{Position: k.Position, DishTypeID: *d.DishTypeID}, date, used)
	if rec == nil {
		return nil
	}
	if err := recipelog.Tag(tx, recipelog.CauseDayBuild, recipelog.ReasonAutoPick); err != nil {
		return err
	}
	return setDish(tx, m, k.Position, rec.ID)
}

// fill — проекция слота k в день: источник по плану.
func fill(tx *gorm.DB, org uint, p *Plan, m *dayMeal, k weekplan.SlotKey, date time.Time) error {
	sp := p.slotPlan(k)
	if sp == nil {
		return nil
	}
	if err := recipelog.Tag(tx, recipelog.CauseDayBuild, recipelog.ReasonAutoPick); err != nil {
		return err
	}
	switch sp.Source.Kind {
	case weekplan.SourceCook:
		if err := setDish(tx, m, k.Position, sp.RecipeID); err != nil {
			return err
		}
		c := p.cook(sp.Source.CookID)
		if c == nil || len(c.Parts) < 2 {
			return nil
		}
		return placeParts(tx, org, p, c, m)
	case weekplan.SourcePart:
		c := p.cook(sp.Source.CookID)
		if c == nil {
			return nil
		}
		if c.Slot == nil {
			return prepPart(tx, org, p, c, m)
		}
		cookDay, err := loadDays(tx, org, tdate(c.Slot.Date), tdate(c.Slot.Date))
		if err != nil {
			return err
		}
		own := cookDay.meals[mealKey{c.Slot.RoutineID, c.Slot.Date, p.at(*c.Slot)}]
		if own == nil {
			return nil // день готовки ещё не заведён: часть встанет, когда заведут его
		}
		if d := own.dishes[c.Slot.Position]; d == nil || d.RecipeID == nil || *d.RecipeID != c.RecipeID {
			return nil // готовку в своей еде заменили руками: сверка своего дня это пометит
		}
		return placeParts(tx, org, p, c, own)
	case weekplan.SourcePack:
		if err := batches.PutPack(tx, org, sp.Source.PackID, m.task.ID, 0); err != nil {
			return err
		}
		return addSide(tx, p, m, k)
	}
	return nil
}

// boughtPack — слот плана — покупное без рецепта из запаса (NEW-06).
func boughtPack(sp weekplan.SlotPlan) bool {
	return sp.RecipeID == 0 && sp.Source.Kind == weekplan.SourcePack && sp.Source.PackID != 0
}

// addSide — свежий гарнир плана к готовому в еде m (NEW-06, «Нужен гарнир»): блюдо в конце еды, продукты — в покупки
// (покупки собираются по блюдам дней). Гарнир уже стоит в еде — ничего.
func addSide(tx *gorm.DB, p *Plan, m *dayMeal, k weekplan.SlotKey) error {
	c := p.cook(weekplan.SideCookID(k))
	if c == nil {
		return nil
	}
	var n int64
	if err := tx.Model(&models.TaskDish{}).Where("task_id = ? AND recipe_id = ?", m.task.ID, c.RecipeID).Count(&n).Error; err != nil || n > 0 {
		return err
	}
	var rec models.Recipe
	if err := tx.Select("id", "dish_type_id").First(&rec, c.RecipeID).Error; err != nil {
		return nil // рецепт гарнира удалили: в еде только готовое
	}
	var last models.TaskDish
	if err := tx.Where("task_id = ?", m.task.ID).Order("position DESC").Limit(1).Find(&last).Error; err != nil {
		return err
	}
	before := mealNames(tx, m.task.ID)
	id := c.RecipeID
	row := models.TaskDish{TaskID: m.task.ID, Position: last.Position + 1, RecipeID: &id, DishTypeID: rec.DishTypeID}
	if err := tx.Create(&row).Error; err != nil {
		return err
	}
	m.dishes[row.Position] = &row
	if err := tx.Exec("INSERT INTO meal_recipes (schedule_task_id, recipe_id) VALUES (?, ?) ON CONFLICT DO NOTHING", m.task.ID, id).Error; err != nil {
		return err
	}
	var r models.Routine
	if m.task.RoutineID != nil && tx.Select("id", "description").First(&r, *m.task.RoutineID).Error == nil && r.Description == "" {
		return tx.Model(&models.ScheduleTask{}).Where("id = ? AND description = ?", m.task.ID, before).
			Update("description", mealNames(tx, m.task.ID)).Error
	}
	return nil
}

// placeParts — части готовки в еде (на несколько раз, детская «сразу»): во все заведённые еды частей (batches.Set ставит
// новые и не трогает уже стоящие). Готовка помечается планом недели.
func placeParts(tx *gorm.DB, org uint, p *Plan, c *weekplan.Cook, own *dayMeal) error {
	var eats []uint
	for _, part := range c.Parts {
		if part.Slot == *c.Slot {
			continue
		}
		pd, err := loadDays(tx, org, tdate(part.Slot.Date), tdate(part.Slot.Date))
		if err != nil {
			return err
		}
		if m := pd.meals[mealKey{part.Slot.RoutineID, part.Slot.Date, p.at(part.Slot)}]; m != nil {
			eats = append(eats, m.task.ID)
		}
	}
	if len(eats) == 0 {
		return nil
	}
	// Остаток большой кастрюли (NEW-09) — заготовки в морозилку из этой же готовки (NEW-04); нет — заготовки не трогаем.
	var packs []models.Halves
	for _, pk := range c.Packs {
		if pk.Place == weekplan.Freezer && !pk.BeforeSalt {
			packs = append(packs, models.Halves(pk.Halves))
		}
	}
	if err := batches.SetPacks(tx, org, own.task.ID, c.RecipeID, eats, packs, nil); err != nil {
		return err
	}
	return tx.Model(&models.Cook{}).Where("task_id = ? AND recipe_id = ? AND state = ? AND week_plan_id IS NULL",
		own.task.ID, c.RecipeID, models.CookPlanned).Update("week_plan_id", p.Row.ID).Error
}

// prepPart — часть готовки дня заготовки в еду m: готовка в задаче дня заготовки (заводится один раз, с пакетами в
// запас), часть — к ней.
func prepPart(tx *gorm.DB, org uint, p *Plan, c *weekplan.Cook, m *dayMeal) error {
	pd, err := loadDays(tx, org, tdate(c.Date), tdate(c.Date))
	if err != nil {
		return err
	}
	var prep *models.ScheduleTask
	for i, t := range pd.preps[c.Date] {
		if t.Time == "" || wclock(t.Time) == c.Start || prep == nil {
			prep = &pd.preps[c.Date][i]
		}
	}
	if prep == nil {
		return nil // день заготовки не заведён (или убран): сверка его дня это пометит
	}
	var have models.Cook
	tx.Where("task_id = ? AND recipe_id = ? AND prep = ? AND state <> ?", prep.ID, c.RecipeID, true, models.CookCancelled).
		Limit(1).Find(&have)
	if have.ID == 0 {
		in := batches.PrepCookIn{RecipeID: c.RecipeID, Eats: []uint{m.task.ID}}
		if len(c.Packs) > 0 {
			in.Packs, in.PackServings, in.Place, in.BeforeSalt = len(c.Packs), models.Halves(c.Packs[0].Halves),
				string(c.Packs[0].Place), c.Packs[0].BeforeSalt
		}
		made, err := batches.AddPrepCook(tx, org, prep.ID, in, nil)
		if err != nil {
			return err
		}
		return tx.Model(&models.Cook{}).Where("id = ?", made.ID).Update("week_plan_id", p.Row.ID).Error
	}
	return batches.AddPrepPart(tx, org, have.ID, m.task.ID)
}

// prepOwed — слот плана — часть готовки дня заготовки, а блюдо этим рецептом уже стояло в дне своей готовкой: день
// заполнили раньше, чем завели день заготовки (или разовую, NEW-07), и проекция (fill) ставит часть только в пустое
// блюдо. Части нет — готовки в дне заготовки нет, он пустой и скрыт (DropEmptyPrep). Закреплённое человеком, прошедшее
// (H8), отмеченное, день заготовки в прошлом или не заведён, часть плана к еде уже убирали — не трогаем.
func (p *Plan) prepOwed(db *gorm.DB, org uint, sp weekplan.SlotPlan, m *dayMeal, past bool) bool {
	if sp.Source.Kind != weekplan.SourcePart || sp.RecipeID == 0 || p.Pinned[sp.Key] || past || m.task.Completed {
		return false
	}
	c := p.cook(sp.Source.CookID)
	if c == nil || c.Slot != nil || c.Fixed || c.RecipeID != sp.RecipeID {
		return false
	}
	d := m.dishes[sp.Key.Position]
	if d == nil || d.RecipeID == nil || *d.RecipeID != sp.RecipeID || d.BatchID != nil || m.eats[sp.Key.Position] != nil {
		return false
	}
	day := tdate(c.Date)
	if day.Before(clock.OrgToday(db, org)) {
		return false
	}
	var n int64
	db.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("ds.organization_id = ? AND ds.date = ? AND schedule_tasks.task_type = ? AND NOT schedule_tasks.completed",
			org, day, models.TaskPrep).Count(&n)
	if n == 0 {
		return false
	}
	// Часть этого плана к этой еде уже убрали (убрали готовку из дня заготовки, поменяли блюдо): еда готовит своё, план
	// её не навязывает снова.
	db.Model(&models.Batch{}).Joins("JOIN cooks ON cooks.id = batches.cook_id").
		Where("batches.eat_task_id = ? AND batches.recipe_id = ? AND batches.state = ? AND cooks.prep AND cooks.week_plan_id = ?",
			m.task.ID, sp.RecipeID, models.BatchCancelled, p.Row.ID).Count(&n)
	return n == 0
}

// prepRemoved — слот ждёт часть готовки впрок, а готовку этого плана из дня убрали (или убрали её часть к этой еде):
// убранное человеком сверка не возвращает ни в эту еду, ни из дней, которые заведут потом.
func (p *Plan) prepRemoved(db *gorm.DB, org uint, sp weekplan.SlotPlan, m *dayMeal) bool {
	if sp.Source.Kind != weekplan.SourcePart || sp.RecipeID == 0 {
		return false
	}
	c := p.cook(sp.Source.CookID)
	if c == nil || c.Slot != nil {
		return false
	}
	if id, ok := strings.CutPrefix(c.ID, "db:"); ok && c.Fixed { // план уже пересобирали: готовка дня в нём как факт
		var row models.Cook
		return db.Where("organization_id = ? AND prep AND state = ?", org, models.CookCancelled).
			Limit(1).Find(&row, "id = ?", id).RowsAffected > 0 && !p.prepLives(db, org, c)
	}
	cooks := func() *gorm.DB {
		return db.Model(&models.Cook{}).Where("organization_id = ? AND prep AND recipe_id = ? AND date = ?", org, c.RecipeID, tdate(c.Date))
	}
	var gone int64
	if !p.prepLives(db, org, c) {
		cooks().Where("state = ? AND week_plan_id = ?", models.CookCancelled, p.Row.ID).Count(&gone)
		return gone > 0
	}
	db.Model(&models.Batch{}).Joins("JOIN cooks ON cooks.id = batches.cook_id").
		Where("batches.eat_task_id = ? AND batches.recipe_id = ? AND batches.state = ? AND cooks.prep AND cooks.week_plan_id = ? AND cooks.date = ?",
			m.task.ID, c.RecipeID, models.BatchCancelled, p.Row.ID, tdate(c.Date)).Count(&gone)
	return gone > 0
}

// prepLives — готовка впрок c стоит в дне: её задумали или уже приготовили.
func (p *Plan) prepLives(db *gorm.DB, org uint, c *weekplan.Cook) bool {
	var n int64
	db.Model(&models.Cook{}).Where("organization_id = ? AND prep AND recipe_id = ? AND date = ? AND state <> ?",
		org, c.RecipeID, tdate(c.Date), models.CookCancelled).Count(&n)
	return n > 0
}

// replacePrep — на место слота k, которое кормила убранная готовка впрок (prepRemoved), — обычное блюдо этого типа, и в
// дне, и в плане. Подходящего нет — место пустое, план его не ждёт.
func (p *Plan) replacePrep(tx *gorm.DB, org uint, m *dayMeal, k weekplan.SlotKey, date time.Time) error {
	sp := p.slotPlan(k)
	if sp == nil {
		return nil
	}
	if err := pick(tx, m, k, date, sp.RecipeID); err != nil {
		return err
	}
	if c := p.cook(sp.Source.CookID); c != nil {
		p.dropPart(c.ID, k, !p.prepLives(tx, org, c))
	}
	got := uint(0)
	if d := m.dishes[k.Position]; d != nil && d.RecipeID != nil {
		got = *d.RecipeID
	}
	if got == 0 {
		sp.RecipeID, sp.Source, sp.Reasons = 0, weekplan.Source{Kind: weekplan.SourceNone}, nil
		p.Core.Warnings = append(p.Core.Warnings, weekplan.Reason{Code: weekplan.WarnNoSource, Params: map[string]any{"slot": k.String()}})
		return nil
	}
	sp.RecipeID = got
	if ok, _, err := p.heal(tx, org, []weekplan.SlotKey{k}); err != nil || ok {
		return err
	}
	if sp = p.slotPlan(k); sp != nil { // план не сошёлся целиком: слот всё равно по дню
		sp.Source, sp.Reasons = weekplan.Source{Kind: weekplan.SourceCook}, nil
	}
	return nil
}

// dropPart — готовка id больше не кормит слот k: порций в ней меньше, а без частей и заготовок её в плане нет. gone —
// готовку убрали целиком: заготовок в запас из неё тоже не будет.
func (p *Plan) dropPart(id string, k weekplan.SlotKey, gone bool) {
	for i := range p.Core.Cooks {
		c := &p.Core.Cooks[i]
		if c.ID != id {
			continue
		}
		c.Parts = slices.DeleteFunc(slices.Clone(c.Parts), func(x weekplan.Part) bool {
			if x.Slot == k {
				c.Total -= x.Halves
			}
			return x.Slot == k
		})
		if gone {
			for _, pk := range c.Packs {
				c.Total -= pk.Halves
			}
			c.Packs = nil
		}
		if len(c.Parts) == 0 && len(c.Packs) == 0 {
			p.Core.Cooks = slices.Delete(slices.Clone(p.Core.Cooks), i, i+1)
		}
		return
	}
}

// owePrep — часть готовки дня заготовки в блюдо k, где рецепт уже стоит (prepOwed): как проекция в пустое блюдо.
func owePrep(tx *gorm.DB, org uint, p *Plan, m *dayMeal, k weekplan.SlotKey) error {
	sp := p.slotPlan(k)
	if sp == nil {
		return nil
	}
	c := p.cook(sp.Source.CookID)
	if c == nil || c.Slot != nil {
		return nil
	}
	if err := recipelog.Tag(tx, recipelog.CauseDayBuild, recipelog.ReasonAutoPick); err != nil {
		return err
	}
	return prepPart(tx, org, p, c, m)
}

// heal — пересобрать компоненты слотов keys (еды нет — слот уходит из плана; правку дня план принимает), остальное
// как было (replan: Replan + то, что разошлось с днями). Готовка, которая кормила и ушедший, и оставшийся слот,
// становится меньше; готовка только ушедшего слота уходит. ok=false — не сошлось: план не меняется; changed — план
// после пересборки другой (shape).
func (p *Plan) heal(tx *gorm.DB, org uint, keys []weekplan.SlotKey) (ok, changed bool, err error) {
	was := p.shape()
	pins := pinsOf(p)
	g, err := gather(tx, org, p.Row.Week, p.Row.Version+1, pins, nil)
	if err != nil {
		return false, false, err
	}
	core, err := p.replan(tx, g, nil, keys...)
	if errors.Is(err, ErrInvalid) {
		log.Printf("plans: heal plan %d of org %d: %v", p.Row.ID, org, err)
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	core.Warnings = append(core.Warnings, collected(tx, org, p.Row.Week)...)
	for to, from := range moved(p.Core, g.in) {
		if r := pins[from]; r != 0 { // закреплённое переходит к еде в новое время
			pins[to] = r
		}
	}
	p.Core = core
	p.Pinned = map[weekplan.SlotKey]bool{}
	for k := range pins {
		if p.slotPlan(k) != nil {
			p.Pinned[k] = true
		}
	}
	p.atOf = g.at
	healed := map[string]bool{}
	for _, k := range keys {
		healed[k.String()] = true
	}
	keep := p.Rebuild[:0]
	for _, r := range p.Rebuild {
		if (r.Code == RebuildSlotGone || r.Code == RebuildSlotEdited) && healed[fmt.Sprint(r.Params["slot"])] {
			continue
		}
		keep = append(keep, r)
	}
	p.Rebuild = keep
	p.unflag()
	return true, p.shape() != was, nil
}

// shape — то, что видит дом в плане: слоты, готовки, закреплённое, пометки. Сверка, после которой оно то же, — не
// правка плана: версия и список покупок не трогаются (Tick раз в 10 минут).
func (p *Plan) shape() string {
	pinned := make([]string, 0, len(p.Pinned))
	for k, on := range p.Pinned {
		if on {
			pinned = append(pinned, k.String())
		}
	}
	sort.Strings(pinned)
	b, _ := json.Marshal(struct {
		Slots   []weekplan.SlotPlan
		Cooks   []weekplan.Cook
		Pinned  []string
		Rebuild []weekplan.Reason
	}{p.Core.Slots, p.Core.Cooks, pinned, p.Rebuild})
	return string(b)
}

// slotBound — пометки «нужно пересобрать» про слот, которые теряют смысл, когда слота в плане больше нет.
var slotBound = map[string]bool{RebuildSlotGone: true, RebuildSlotMoved: true, RebuildSlotEdited: true,
	RebuildRecipeGone: true, RebuildProjectFail: true}

// stale — номера пометок, которые уже ни о чём: повтор такой же пометки, про слот, которого в плане нет, и «новая
// еда», которая в плане уже есть.
func (p *Plan) stale() []int {
	in := map[string]bool{}
	for _, sp := range p.Core.Slots {
		in[sp.Key.String()] = true
	}
	var out []int
	seen := map[string]bool{}
	for i, r := range p.Rebuild {
		b, _ := json.Marshal(r)
		if seen[string(b)] {
			out = append(out, i)
			continue
		}
		seen[string(b)] = true
		slot, ok := r.Params["slot"]
		if !ok {
			continue
		}
		has := in[fmt.Sprint(slot)]
		if (slotBound[r.Code] && !has) || (r.Code == RebuildSlotNew && has) {
			out = append(out, i)
		}
	}
	return out
}

// forget — снять пометку r; true — сняли.
func (p *Plan) forget(r weekplan.Reason) bool {
	keep := p.Rebuild[:0]
	gone := false
	for _, x := range p.Rebuild {
		if x.Code == r.Code && fmt.Sprint(x.Params["slot"]) == fmt.Sprint(r.Params["slot"]) {
			gone = true
			continue
		}
		keep = append(keep, x)
	}
	p.Rebuild = keep
	return gone
}

// unflag — снять пометки stale; true — что-то сняли.
func (p *Plan) unflag() bool {
	drop := p.stale()
	if len(drop) == 0 {
		return false
	}
	skip := map[int]bool{}
	for _, i := range drop {
		skip[i] = true
	}
	keep := make([]weekplan.Reason, 0, len(p.Rebuild)-len(drop))
	for i, r := range p.Rebuild {
		if !skip[i] {
			keep = append(keep, r)
		}
	}
	p.Rebuild = keep
	return true
}

// plannedDishes — номера блюд, которые у еды регулярной routine в день date есть и во входе плана (gather): регулярная
// на ходу, по правилу в этот день, не «Не делать», есть кому готовить. Еда дня вне этого (блюдо, добавленное руками)
// план не возьмёт — и не пробуем каждый раз.
func plannedDishes(db *gorm.DB, org, routine uint, date time.Time) map[int]bool {
	out := map[int]bool{}
	var r models.Routine
	if err := db.Preload("Dishes", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).
		Where("organization_id = ? AND active = ? AND kind = ? AND start_date <= ?", org, true, models.RoutineFood, date).
		Limit(1).Find(&r, routine).Error; err != nil || r.ID == 0 || !routines.DueByRule(r, date) {
		return out
	}
	var n int64
	db.Model(&models.RoutineSkip{}).Where("routine_id = ? AND date = ?", r.ID, date).Count(&n)
	if n > 0 {
		return out
	}
	if _, ok := routines.Assignee(db, r, date); !ok {
		return out
	}
	for _, d := range r.DishesOn(r.Dishes, date) {
		out[d.Position] = true
	}
	return out
}
