package plans

import (
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Ошибки сборки и правки плана.
var (
	ErrInvalid     = errors.New("plan_invalid") // ядро выдало план с нарушением H1–H9 (баг): не пишем
	ErrStale       = errors.New("plan_stale")   // дни изменились после сборки черновика: пересобрать
	ErrInDay       = errors.New("in_day")       // слот уже в заведённом дне: правят блюдо дня (замена закрепит слот)
	ErrBadSlot     = errors.New("bad_slot")     // такого слота в плане нет
	ErrBadRecipe   = errors.New("bad_recipe")   // рецепт не того типа, выключен или не из дома
	ErrSalty       = errors.New("salty")        // малышу — только «малышу можно» (H4)
	ErrNotPinnable = errors.New("not_pinnable") // «Оставить» — для блюда, которое готовят здесь
	ErrPastWeek    = errors.New("past_week")    // неделя прошла
	ErrFarWeek     = errors.New("bad_week")     // дальше HorizonWeeks недель вперёд
	ErrAutoplanOff = errors.New("autoplan_off") // автоплан выключен в «Кухне»
	ErrExists      = errors.New("plan_exists")  // у недели уже есть план: сборка по расписанию его не трогает
)

// Build собирает (или пересобирает) черновик недели: всё, кроме зафиксированного (H8), закреплённого человеком и уже
// показанного в днях (RT-68). expect — версия плана, который видел клиент (черновик, а нет его — утверждённый).
// У недели есть утверждённый план — черновик от него (CR-20, beside.go); с сегодняшнего дня ничего не меняется —
// черновика нет, ответ — утверждённый план.
func Build(db *gorm.DB, org uint, week time.Time, expect int) (*Plan, error) {
	return build(db, org, week, expect, false)
}

// BuildNew — сборка по расписанию (задача 10): черновик, только если у недели ещё нет ни черновика, ни утверждённого
// плана, иначе ErrExists. Проверка и запись — под замком недели, поэтому два экземпляра сервера соберут неделю один раз.
func BuildNew(db *gorm.DB, org uint, week time.Time) (*Plan, error) {
	return build(db, org, week, 0, true)
}

func build(db *gorm.DB, org uint, week time.Time, expect int, onlyNew bool) (*Plan, error) {
	week = Monday(week)
	if !LoadRules(db, org).Autoplan {
		return nil, ErrAutoplanOff // без автоплана дни берут рецепты сами (PickRecipe): плану нечего проецировать
	}
	today := clock.OrgToday(db, org)
	if week.AddDate(0, 0, 6).Before(today) {
		return nil, ErrPastWeek
	}
	if week.After(Horizon(today)) {
		return nil, ErrFarWeek
	}
	var out *Plan
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := lockWeek(tx, org, week); err != nil {
			return err
		}
		draft, err := find(tx, org, week, models.PlanDraft)
		if err != nil {
			return err
		}
		approved, err := find(tx, org, week, models.PlanApproved)
		if err != nil {
			return err
		}
		if onlyNew && (draft != nil || approved != nil) {
			return ErrExists
		}
		base := draft
		if base == nil {
			base = approved
		}
		if expect != 0 && (base == nil || base.Row.Version != expect) {
			return ErrVersion
		}
		if approved != nil {
			// CR-20: рядом с утверждённым планом — его блюда как есть, заново только то, что правда поменялось.
			g, core, pins, err := besideApproved(tx, org, approved, draft, false)
			if err != nil {
				return err
			}
			if SameFrom(approved.Core, core, wdate(today)) {
				if draft != nil {
					if err := dropDraft(tx, draft.Row.ID); err != nil {
						return err
					}
				}
				out = approved // менять нечего: черновика нет, ответ — утверждённый план
				return nil
			}
			p := draft
			if p == nil {
				p = &Plan{Row: models.WeekPlan{OrganizationID: org, Week: week, State: models.PlanDraft}}
			}
			p.Row.PrepDays = prepSig(g.in)
			p.Core, p.Rebuild, p.Pending = core, nil, nil
			p.Pinned = map[weekplan.SlotKey]bool{}
			for k := range pins {
				p.Pinned[k] = true
			}
			p.Row.BuiltAt = clock.Now()
			if err := p.write(tx, 0, g.at); err != nil {
				return err
			}
			p.atOf = g.at
			out = p
			return nil
		}
		pins := pinsOf(base)
		if base != nil {
			// Рецепт, которого уже нет в доме, закреплённым не остаётся: сборка ставит похожее блюдо.
			for _, k := range base.goneKeys(activeRecipes(tx, org), tomorrow(tx, org)) {
				delete(pins, k)
			}
		}
		p := draft
		if p == nil {
			p = &Plan{Row: models.WeekPlan{OrganizationID: org, Week: week, State: models.PlanDraft}}
		}
		g, err := gather(tx, org, week, p.Row.Version+1, pins, nil)
		if err != nil {
			return err
		}
		core := weekplan.Build(g.in)
		if err := weekplan.Validate(g.in, core); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		p.Row.PrepDays = prepSig(g.in)
		if base != nil {
			carryReasons(base.Core, &core)
		}
		p.Core, p.Rebuild, p.Pending = core, nil, nil
		p.Pinned = map[weekplan.SlotKey]bool{}
		for k := range pins {
			p.Pinned[k] = true
		}
		p.Core.Warnings = append(p.Core.Warnings, collected(tx, org, week)...)
		p.Row.BuiltAt = clock.Now()
		if err := p.write(tx, 0, g.at); err != nil {
			return err
		}
		p.atOf = g.at
		out = p
		return nil
	})
	return out, err
}

// HorizonWeeks — на сколько недель вперёд собирают план (и сверяют утверждённые): дальше — не нужно, а каждая
// утверждённая неделя — работа сверки после каждой правки.
const HorizonWeeks = 4

// Horizon — понедельник самой дальней недели, которую можно собрать.
func Horizon(today time.Time) time.Time { return Monday(today).AddDate(0, 0, 7*HorizonWeeks) }

// pinsOf — закреплённые человеком слоты плана и их рецепты.
func pinsOf(p *Plan) map[weekplan.SlotKey]uint {
	out := map[weekplan.SlotKey]uint{}
	if p == nil {
		return out
	}
	for _, sp := range p.Core.Slots {
		if p.Pinned[sp.Key] && sp.RecipeID != 0 {
			out[sp.Key] = sp.RecipeID
		}
	}
	return out
}

// WarnCollected — продукты недели уже взяли в список: новые придётся добавить «Взять из меню» (PRD 6.5).
const WarnCollected = "shopping_collected"

func collected(db *gorm.DB, org uint, week time.Time) []weekplan.Reason {
	var dates []string
	db.Model(&models.ShoppingMenuDish{}).Where("organization_id = ? AND date BETWEEN ? AND ?", org,
		week.Format(dateFormat), week.AddDate(0, 0, 6).Format(dateFormat)).Distinct("date").Order("date").Pluck("date", &dates)
	if len(dates) == 0 {
		return nil
	}
	return []weekplan.Reason{{Code: WarnCollected, Params: map[string]any{"dates": dates}}}
}

// Edit — действие над слотом плана.
type Edit struct {
	Action   string // replace (Заменить) | pin (Оставить) | unpin
	Slot     weekplan.SlotKey
	RecipeID uint
}

// InDay — еда слота уже в заведённом дне: задача и рецепт блюда в ней сейчас (0 — блюдо без рецепта).
type InDay struct {
	TaskID   uint
	RecipeID uint
}

// EditPlan — «Заменить», «Оставить», «Снять» в черновике или утверждённом плане. Пересобирается только компонента
// графа «готовка → части → слоты» правленого слота (PRD 6.5, WP-26). Слот в уже заведённом дне (WP-63): блюдо без
// рецепта правится в плане как обычно; «Заменить» на то, что уже стоит в дне, закрепляет слот; иначе — ErrInDay с
// задачей и рецептом дня: вызывающий меняет блюдо дня (как «Заменить» в дне) и повторяет правку.
func EditPlan(db *gorm.DB, org, id uint, expect int, e Edit) (*Plan, InDay, error) {
	var out *Plan
	var inDay InDay
	row, err := Load(db, org, id)
	if err != nil {
		return nil, inDay, err
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := lockWeek(tx, org, row.Row.Week); err != nil {
			return err
		}
		p, err := lockRow(tx, org, id)
		if err != nil {
			return err
		}
		if p.Row.State == models.PlanSuperseded {
			return ErrState
		}
		if expect != p.Row.Version {
			return ErrVersion
		}
		sp := p.slotPlan(e.Slot)
		if sp == nil {
			return ErrBadSlot
		}
		ds, err := loadDays(tx, org, tdate(e.Slot.Date), tdate(e.Slot.Date))
		if err != nil {
			return err
		}
		inDayOK := false
		if m := ds.meals[mealKey{e.Slot.RoutineID, e.Slot.Date, p.at(e.Slot)}]; m != nil {
			if m.task.Completed || tdate(e.Slot.Date).Before(clock.OrgToday(tx, org)) {
				return ErrState // еду уже отметили или день прошёл (H8)
			}
			got, free := dayRecipe(m, e.Slot.Position)
			switch {
			case e.Action == "replace" && got == e.RecipeID && got != 0:
				inDayOK = true // блюдо дня уже заменили — план закрепляет его
			case free:
				inDayOK = true // блюдо ждёт план: правка плана встанет в день при сверке
			default:
				inDay = InDay{TaskID: m.task.ID, RecipeID: got}
				return ErrInDay
			}
		}
		if sp.Fixed && !p.Pinned[e.Slot] && !inDayOK { // прошедшее или готовка из базы (H8); закреплённое человеком — правится
			return ErrState
		}
		// Рецепт ушёл из дома, а план его ещё держит (замена не сошлась или план не трогали): правка ставит туда похожее
		// блюдо, как ReplaceGone, — иначе вход без него и любая правка недели падала бы (прод 12.12.2026).
		active := activeRecipes(tx, org)
		gone := p.goneKeys(active, tomorrow(tx, org))
		pins := pinsOf(p)
		for _, k := range gone {
			delete(pins, k)
		}
		switch e.Action {
		case "replace":
			if err := checkRecipe(tx, org, p, e.Slot, e.RecipeID); err != nil {
				return err
			}
			pins[e.Slot] = e.RecipeID
		case "pin":
			if sp.Source.Kind != weekplan.SourceCook || sp.RecipeID == 0 {
				return ErrNotPinnable
			}
			if !active[sp.RecipeID] {
				return ErrBadRecipe // рецепта уже нет в доме: оставить его нельзя
			}
			pins[e.Slot] = sp.RecipeID
		case "unpin":
			delete(pins, e.Slot)
		default:
			return ErrState
		}
		g, err := gather(tx, org, p.Row.Week, p.Row.Version+1, pins, nil)
		if err != nil {
			return err
		}
		core, err := p.replan(tx, g, gone, e.Slot)
		if err != nil {
			return err
		}
		core.Warnings = append(core.Warnings, collected(tx, org, p.Row.Week)...)
		p.Core = core
		p.Pinned = map[weekplan.SlotKey]bool{}
		for k := range pins {
			p.Pinned[k] = true
		}
		if err := p.write(tx, 0, g.at); err != nil {
			return err
		}
		p.atOf = g.at
		out = p
		return nil
	})
	if err == nil && out.Row.State == models.PlanApproved {
		err = SyncWeek(db, org, out.Row.Week) // компонента могла дотянуться до заведённого дня (часть, пакет)
		if fresh, lerr := Load(db, org, id); lerr == nil {
			out = fresh
		}
	}
	return out, inDay, err
}

// dayRecipe — рецепт блюда pos в еде дня (свой или той готовки, что его кормит) и свободно ли блюдо (ни рецепта, ни
// готовки): такое ждёт план.
func dayRecipe(m *dayMeal, pos int) (uint, bool) {
	d := m.dishes[pos]
	if d == nil {
		return 0, true
	}
	if d.RecipeID != nil {
		return *d.RecipeID, false
	}
	if b := m.eats[pos]; b != nil {
		return b.RecipeID, false
	}
	return 0, d.BatchID == nil
}

// CheckReplace — рецепт годится в слот плана id (до замены блюда дня, чтобы не поменять день тем, что план не примет).
func CheckReplace(db *gorm.DB, org, id uint, k weekplan.SlotKey, recipe uint) error {
	p, err := Load(db, org, id)
	if err != nil {
		return err
	}
	if p.slotPlan(k) == nil {
		return ErrBadSlot
	}
	return checkRecipe(db, org, p, k, recipe)
}

// checkRecipe — рецепт годится в слот: из дома, «Сейчас готовим», того же или совместимого типа, малышу — «малышу можно».
func checkRecipe(tx *gorm.DB, org uint, p *Plan, k weekplan.SlotKey, recipe uint) error {
	var rec models.Recipe
	if err := tx.Where("organization_id = ? AND is_active = ?", org, true).First(&rec, recipe).Error; err != nil {
		return ErrBadRecipe
	}
	var rd models.RoutineDish
	tx.Joins("JOIN routines r ON r.id = routine_dishes.routine_id").
		Where("routine_dishes.routine_id = ? AND routine_dishes.position = ? AND r.organization_id = ?", k.RoutineID, k.Position, org).
		Limit(1).Find(&rd)
	if rd.ID != 0 && (rec.DishTypeID == nil || !contains(rd.DishTypes(), *rec.DishTypeID)) {
		return ErrBadRecipe
	}
	if sp := p.slotPlan(k); sp != nil && sp.ForKid && !rec.FeedsKid() {
		return ErrSalty
	}
	return nil
}

func contains(l []uint, v uint) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

// Approve утверждает черновик: прежний утверждённый план недели уходит в superseded, дни недели — проекция нового.
// В список покупок ничего не пишет (SHOP-48): «Взять из меню» возьмёт продукты по дням готовки. actor nil и auto —
// утвердился сам (задача 10). Черновик, который разошёлся с днями (их правили после сборки), — ErrStale: пересобрать.
func Approve(db *gorm.DB, org, id uint, expect int, actor *uint, auto bool) (*Plan, error) {
	var out *Plan
	if !LoadRules(db, org).Autoplan {
		return nil, ErrAutoplanOff
	}
	row, err := Load(db, org, id)
	if err != nil {
		return nil, err
	}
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
		if expect != 0 && expect != p.Row.Version {
			return ErrVersion
		}
		// Рецепт ушёл из дома после сборки черновика — в слот похожее блюдо (как ReplaceGone).
		gone := p.goneKeys(activeRecipes(tx, org), tomorrow(tx, org))
		pins := pinsOf(p)
		for _, k := range gone {
			delete(pins, k)
			delete(p.Pinned, k)
		}
		// Малышу в дне блюдо не «малышу до соли» — уходит из дня, слот подбирается заново (решение 16.12.2026).
		unsalted, err := unsaltKid(tx, org, p)
		if err != nil {
			return err
		}
		for _, k := range unsalted {
			delete(pins, k)
			delete(p.Pinned, k)
		}
		g, err := gather(tx, org, p.Row.Week, p.Row.Version, pins, nil)
		if err != nil {
			return err
		}
		g.in.Seed = p.Core.Seed
		if err := weekplan.Validate(g.in, p.Core); err != nil || len(gone) > 0 || len(unsalted) > 0 {
			// Время шло (еды прошли) или дни поправили после сборки: досбираем новое и то, что в днях поменяли руками
			// (WP-65: правка дня — это решение владелицы, а не повод пересобирать), остальное как в черновике.
			core, rerr := p.replan(tx, g, gone, unsalted...)
			if errors.Is(rerr, ErrInvalid) {
				// Не сошлось и так — собираем неделю заново: закреплённое и уже стоящее в днях остаётся (H8, RT-68).
				core = weekplan.Build(g.in)
				if berr := weekplan.Validate(g.in, core); berr != nil {
					return fmt.Errorf("%w: %v", ErrStale, rerr)
				}
				carryReasons(p.Core, &core)
			} else if rerr != nil {
				return rerr
			}
			core.Warnings = append(core.Warnings, collected(tx, org, p.Row.Week)...)
			p.Core = core
		}
		if err := tx.Model(&models.WeekPlan{}).Where("organization_id = ? AND week = ? AND state = ?", org, p.Row.Week,
			models.PlanApproved).Updates(map[string]any{"state": models.PlanSuperseded, "version": gorm.Expr("version + 1")}).Error; err != nil {
			return err
		}
		now := clock.Now()
		p.Row.State, p.Row.ApprovedAt, p.Row.ApprovedByUserID, p.Row.AutoApproved = models.PlanApproved, &now, actor, auto
		if err := p.write(tx, 0, g.at); err != nil {
			return err
		}
		p.atOf = g.at
		out = p
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Неделя пишется по дням, а не одной транзакцией (PRD 8.3).
	if err := SyncWeek(db, org, out.Row.Week); err != nil {
		return out, err
	}
	return Load(db, org, id)
}

var recipeReasons = map[string]bool{weekplan.ReasonPicked: true, weekplan.ReasonLoved: true, weekplan.ReasonNewRecipe: true,
	weekplan.ReasonQuick: true, weekplan.ReasonUsesOnHand: true, weekplan.ReasonSharesFresh: true}

// carryReasons — блюдо, которое уже стояло в дне (in_day) тем же рецептом, что в прошлом плане, сохраняет причины
// прошлого плана: «Любимое», «Тратит шампиньоны…» понятнее, чем «уже в дне».
func carryReasons(prev weekplan.Plan, core *weekplan.Plan) {
	was := map[weekplan.SlotKey]weekplan.SlotPlan{}
	for _, sp := range prev.Slots {
		was[sp.Key] = sp
	}
	for i, sp := range core.Slots {
		old, ok := was[sp.Key]
		if !ok || old.RecipeID != sp.RecipeID || len(sp.Reasons) != 1 || sp.Reasons[0].Code != weekplan.ReasonInDay {
			continue
		}
		// Только причины о самом рецепте: источник (остаток, заготовка, часть до соли) теперь другой — своя готовка.
		var keep []weekplan.Reason
		for _, r := range old.Reasons {
			if recipeReasons[r.Code] {
				keep = append(keep, r)
			}
		}
		if len(keep) > 0 {
			core.Slots[i].Reasons = keep
		}
	}
}

// dayEdited — слоты, у которых блюдо в дне (закреплённое, Pin входа) уже не то, что в плане: их поправили в дне после
// сборки.
func dayEdited(prev weekplan.Plan, in weekplan.Input) []weekplan.SlotKey {
	was := map[weekplan.SlotKey]uint{}
	for _, sp := range prev.Slots {
		was[sp.Key] = sp.RecipeID
	}
	out := []weekplan.SlotKey{{}}
	for _, s := range in.Slots {
		if r, ok := was[s.Key]; ok && s.Pin != 0 && r != s.Pin {
			out = append(out, s.Key)
		}
	}
	return out
}

// Week — черновик и утверждённый план недели (nil — нет).
func Week(db *gorm.DB, org uint, week time.Time) (draft, approved *Plan, err error) {
	if draft, err = find(db, org, week, models.PlanDraft); err != nil {
		return nil, nil, err
	}
	approved, err = find(db, org, week, models.PlanApproved)
	return draft, approved, err
}
