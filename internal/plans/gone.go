package plans

import (
	"errors"
	"fmt"
	"log"
	"slices"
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

// goneCook — в плане с дня from есть готовка рецепта не из дома (её слот уже мог получить блюдо дня, а сама готовка
// осталась: Plan.pin). Приготовленное (Fixed) — настоящая еда: не трогаем.
func (p *Plan) goneCook(active map[uint]bool, from time.Time) bool {
	for _, c := range p.Core.Cooks {
		if !c.Fixed && !active[c.RecipeID] && !tdate(c.Date).Before(from) {
			return true
		}
	}
	return false
}

// drift — слоты, где план разошёлся с домом и weekplan.Validate его так не пропустит: блюдо в дне поправили после
// сборки (dayEdited), сверка закрепила за слотом блюдо дня без готовки (Plan.pin), готовка кормит слот, который
// уже берёт еду из другого места, или готовка базы (уже в днях) кормит слот, а план держит прежнюю. Их пересобирают вместе с любой правкой плана, иначе правка падала бы (прод
// 12.12.2026: после переноса убранных рецептов любая правка недели — 500).
func (p *Plan) drift(in weekplan.Input) []weekplan.SlotKey {
	out := append(dayEdited(p.Core, in)[1:], p.strayBases(in)...)
	inCooks := map[string]bool{}
	for _, c := range in.Cooks {
		inCooks[c.ID] = true
	}
	kidOK := map[uint]bool{}
	for _, r := range in.Recipes {
		kidOK[r.ID] = r.KidOK
	}
	forKid := map[weekplan.SlotKey]bool{}
	for _, s := range in.Slots {
		forKid[s.Key] = s.ForKid
	}
	feeds := map[weekplan.SlotKey]string{}
	for _, sp := range p.Core.Slots {
		feeds[sp.Key] = sp.Source.CookID
		// Рецепт малыша, который больше не детский (сняли «малышу можно»), в готовке плана: слот подбирается заново,
		// иначе любая правка недели падала бы на H4.
		if c := p.cook(sp.Source.CookID); c != nil && forKid[sp.Key] && !inCooks[c.ID] && !kidOK[c.RecipeID] &&
			!passed(in, sp.Key) {
			out = append(out, sp.Key)
			continue
		}
		if sp.Source.Kind != weekplan.SourceCook && sp.Source.Kind != weekplan.SourcePart {
			continue
		}
		c := p.cook(sp.Source.CookID)
		if sp.Fixed {
			// Готовку базы (уже в днях) отменили или переделали (еду удалили, часть убрали): слот ещё впереди — ищет
			// источник заново, блюдо дня закреплено во входе.
			if sp.Source.CookID != "" && (c == nil || (c.Fixed && !inCooks[c.ID])) && !passed(in, sp.Key) {
				out = append(out, sp.Key)
			}
			continue
		}
		if c == nil || c.RecipeID != sp.RecipeID || !feedsSlot(*c, sp.Key) {
			out = append(out, sp.Key)
		}
	}
	for _, c := range p.Core.Cooks {
		if c.Fixed {
			continue
		}
		for _, pt := range c.Parts {
			if id, ok := feeds[pt.Slot]; ok && id != c.ID {
				out = append(out, pt.Slot)
			}
		}
	}
	// Готовка уже в днях (сверка поставила части, batches): во входе она — готовка базы, и её части берут еду из неё,
	// а не из прежней готовки плана (иначе слот кормили бы две готовки).
	for _, c := range in.Cooks {
		for _, pt := range c.Parts {
			if id, ok := feeds[pt.Slot]; ok && id != c.ID {
				out = append(out, pt.Slot)
			}
		}
	}
	return out
}

func feedsSlot(c weekplan.Cook, k weekplan.SlotKey) bool {
	for _, pt := range c.Parts {
		if pt.Slot == k {
			return true
		}
	}
	return false
}

// replan — weekplan.Replan по changed, gone и слотам, которые разошлись с домом (drift), и проверка. gone — слоты с
// рецептом не из дома (закрепление с них вызывающий уже снял): где рецепт сменился — пометка ReasonRecipeRemoved.
// Не сошлось — ErrInvalid.
func (p *Plan) replan(tx *gorm.DB, g *gathered, gone []weekplan.SlotKey, changed ...weekplan.SlotKey) (weekplan.Plan, error) {
	in := g.in
	p.Row.PrepDays = prepSig(in)
	prev, orphans := pruned(p.Core, in)
	cut := &Plan{Core: prev, Pinned: p.Pinned}
	anc := anchors(prev, in)
	seeds := append(append(append(append(slices.Clone(changed), gone...), orphans...), anc...), cut.drift(in)...)
	try := func(in weekplan.Input) (weekplan.Plan, error) {
		core := p.keepDone(weekplan.Replan(prev, in, seeds...), g)
		if err := weekplan.Validate(in, core); err != nil {
			return core, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		return core, nil
	}
	core, err := weekplan.Plan{}, ErrInvalid
	held := slices.Clone(orphans)
	for k := range weekplan.Component(prev, anc...) {
		held = append(held, k)
	}
	if kept, hold := p.keepRecipes(in, held, gone); hold {
		core, err = try(kept)
	}
	if err != nil {
		core, err = try(in) // то же блюдо не сошлось — источник и блюдо ищутся заново
	}
	if err != nil {
		return core, err
	}
	if err := p.markRemoved(tx, &core, gone); err != nil {
		return core, err
	}
	keepMarks(p.Core, in, &core)
	return core, nil
}

// keepMarks — пометка «рецепт убран» (ReasonRecipeRemoved) остаётся у слота, пока в нём та же замена: пересборка
// по другой правке (удалили еду, поменяли время) не стирает её (QA 12.12.2026: в «Подробно о плане» — просто
// «готовим здесь»).
func keepMarks(prev weekplan.Plan, in weekplan.Input, core *weekplan.Plan) {
	marks := map[weekplan.SlotKey]weekplan.SlotPlan{}
	for _, sp := range prev.Slots {
		if slices.ContainsFunc(sp.Reasons, func(r weekplan.Reason) bool { return r.Code == ReasonRecipeRemoved }) {
			marks[sp.Key] = sp
		}
	}
	if len(marks) == 0 {
		return
	}
	for to, from := range moved(prev, in) {
		if sp, ok := marks[from]; ok {
			marks[to] = sp
		}
	}
	for i := range core.Slots {
		sp := &core.Slots[i]
		was, ok := marks[sp.Key]
		if !ok || was.RecipeID != sp.RecipeID ||
			slices.ContainsFunc(sp.Reasons, func(r weekplan.Reason) bool { return r.Code == ReasonRecipeRemoved }) {
			continue
		}
		for _, r := range was.Reasons {
			if r.Code == ReasonRecipeRemoved {
				sp.Reasons = append(sp.Reasons, r)
			}
		}
	}
}

// keepRecipes — вход, где слоты, которые иначе получили бы блюдо заново, держат блюдо плана (Pin): часть готовки,
// чья еда ушла (orphans: ужин удалили — завтрашний обед из него готовится сам, с тем же блюдом), и еда, которую
// перенесли на другое время того же дня (moved: ждущее блюдо дня получает то, что показывал план). Рецепт ушёл из
// дома (gone) — не держим. ok=false — держать нечего.
func (p *Plan) keepRecipes(in weekplan.Input, orphans, gone []weekplan.SlotKey) (weekplan.Input, bool) {
	active := map[uint]bool{}
	for _, r := range in.Recipes {
		active[r.ID] = r.Active
	}
	keep := map[weekplan.SlotKey]uint{}
	for _, k := range orphans {
		if sp := p.slotPlan(k); sp != nil && sp.RecipeID != 0 {
			keep[k] = sp.RecipeID
		}
	}
	for to, from := range moved(p.Core, in) {
		if sp := p.slotPlan(from); sp != nil && sp.RecipeID != 0 {
			keep[to] = sp.RecipeID
		}
	}
	for _, k := range gone {
		delete(keep, k)
	}
	out := in
	out.Slots = slices.Clone(in.Slots)
	any := false
	for i, s := range out.Slots {
		if r, hold := keep[s.Key]; hold && s.Pin == 0 && active[r] && !passed(in, s.Key) {
			out.Slots[i].Pin = r
			any = true
		}
	}
	return out, any
}

// anchors — семейная еда, от которой новые детские слоты «часть другой еды» (регулярную завели или завели заново)
// берут часть: её готовку пересобирают вместе с ними (с тем же блюдом, keepRecipes), иначе часть отложить не от
// чего — готовка вне пересборки не меняется (QA 12.12.2026: «нет семейной еды, от которой отложить часть»).
func anchors(prev weekplan.Plan, in weekplan.Input) []weekplan.SlotKey {
	have := map[weekplan.SlotKey]bool{}
	for _, sp := range prev.Slots {
		have[sp.Key] = true
	}
	var out []weekplan.SlotKey
	for _, s := range in.Slots {
		if s.Feed != weekplan.FeedFromMeal || have[s.Key] || passed(in, s.Key) {
			continue
		}
		for _, a := range in.Slots {
			if a.Key.RoutineID == s.FeedFrom && a.Key.Date == s.Key.Date && !a.ForKid && have[a.Key] && !passed(in, a.Key) {
				out = append(out, a.Key)
			}
		}
	}
	return out
}

// moved — слоты входа, которых в плане нет, а у плана в тот же день у той же регулярной то же блюдо стоит в другое
// время, которого во входе уже нет (время еды поменяли): новый слот → прежний.
func moved(prev weekplan.Plan, in weekplan.Input) map[weekplan.SlotKey]weekplan.SlotKey {
	inKeys := map[weekplan.SlotKey]bool{}
	for _, s := range in.Slots {
		inKeys[s.Key] = true
	}
	type place struct {
		routine uint
		date    weekplan.Date
		pos     int
	}
	was := map[place][]weekplan.SlotKey{}
	have := map[weekplan.SlotKey]bool{}
	for _, sp := range prev.Slots {
		have[sp.Key] = true
		if !inKeys[sp.Key] {
			k := place{sp.Key.RoutineID, sp.Key.Date, sp.Key.Position}
			was[k] = append(was[k], sp.Key)
		}
	}
	out := map[weekplan.SlotKey]weekplan.SlotKey{}
	for _, s := range in.Slots {
		if have[s.Key] {
			continue
		}
		if old := was[place{s.Key.RoutineID, s.Key.Date, s.Key.Position}]; len(old) == 1 {
			out[s.Key] = old[0]
		}
	}
	return out
}

// keepDone — слоты плана, которых нет в core (во входе их нет: регулярную удалили или поставили на паузу), но еда
// уже прошла или её отметили сделанной (H8), возвращаются как были, с готовкой, если она кормила только такие слоты.
// Ядро их не проверяет (их нет во входе): это история недели.
func (p *Plan) keepDone(core weekplan.Plan, g *gathered) weekplan.Plan {
	have := map[weekplan.SlotKey]bool{}
	type place struct {
		routine uint
		date    weekplan.Date
		pos     int
	}
	at := map[place]bool{}
	for _, sp := range core.Slots {
		have[sp.Key] = true
		at[place{sp.Key.RoutineID, sp.Key.Date, sp.Key.Position}] = true
	}
	back := map[weekplan.SlotKey]bool{}
	for _, sp := range p.Core.Slots {
		if have[sp.Key] || at[place{sp.Key.RoutineID, sp.Key.Date, sp.Key.Position}] {
			continue // та же еда в другое время (время поменяли) — она и есть, второй не держим
		}
		past := passed(g.in, sp.Key)
		m := g.days.meals[mealKey{sp.Key.RoutineID, sp.Key.Date, p.at(sp.Key)}]
		if past || (m != nil && m.task.Completed) {
			sp.Fixed = true
			core.Slots = append(core.Slots, sp)
			back[sp.Key] = true
		}
	}
	if len(back) == 0 {
		return core
	}
	cooks := map[string]bool{}
	for _, c := range core.Cooks {
		cooks[c.ID] = true
	}
	for _, c := range p.Core.Cooks {
		if cooks[c.ID] || c.Slot == nil || len(c.Parts) == 0 {
			continue // готовка дня заготовки без своего дня во входе ядро не пропустит (H9)
		}
		only := true
		for _, pt := range c.Parts {
			only = only && back[pt.Slot]
		}
		if only {
			c.Fixed = true
			core.Cooks = append(core.Cooks, c)
		}
	}
	return core
}

// passed — еда слота k уже прошла по часам дома (in.Now): её не трогаем (H8).
func passed(in weekplan.Input, k weekplan.SlotKey) bool {
	loc := in.Location
	if loc == nil {
		loc = time.UTC
	}
	now := in.Now.In(loc)
	today := weekplan.DateOf(now.Year(), now.Month(), now.Day())
	return k.Date < today || (k.Date == today && k.Time <= weekplan.At(now.Hour(), now.Minute()))
}

// pruned — план без слотов, которых больше нет во входе (еду удалили, пауза, «Не делать», блюдо убрали), и без их
// частей: готовка, что кормила и ушедший, и оставшийся слот, становится меньше (блюдо то же); готовка только для
// ушедших слотов уходит; пакет такого слота свободен. Готовка, чья собственная еда ушла, уходит целиком, а её
// оставшиеся части (orphans) ищут источник заново. Приготовленное (Fixed, готовки базы во входе) не трогаем.
// Без этого Replan пересобрал бы всю компоненту ушедшего слота, и блюда соседних еды могли бы смениться.
func pruned(prev weekplan.Plan, in weekplan.Input) (weekplan.Plan, []weekplan.SlotKey) {
	inKeys := map[weekplan.SlotKey]bool{}
	for _, s := range in.Slots {
		inKeys[s.Key] = true
	}
	gone := map[weekplan.SlotKey]bool{}
	for _, sp := range prev.Slots {
		if !inKeys[sp.Key] {
			gone[sp.Key] = true
		}
	}
	if len(gone) == 0 {
		return prev, nil
	}
	fixed := map[string]bool{}
	for _, c := range in.Cooks {
		fixed[c.ID] = true
	}
	out := prev
	out.Slots = make([]weekplan.SlotPlan, 0, len(prev.Slots))
	for _, sp := range prev.Slots {
		if !gone[sp.Key] {
			out.Slots = append(out.Slots, sp)
		}
	}
	var orphans []weekplan.SlotKey
	out.Cooks = make([]weekplan.Cook, 0, len(prev.Cooks))
	for _, c := range prev.Cooks {
		if c.Fixed || fixed[c.ID] {
			out.Cooks = append(out.Cooks, c)
			continue
		}
		if c.Slot != nil && gone[*c.Slot] {
			for _, pt := range c.Parts {
				if !gone[pt.Slot] {
					orphans = append(orphans, pt.Slot)
				}
			}
			continue
		}
		parts := make([]weekplan.Part, 0, len(c.Parts))
		var total weekplan.Halves
		for _, pt := range c.Parts {
			if !gone[pt.Slot] {
				parts = append(parts, pt)
				total += pt.Halves
			}
		}
		if len(parts) == len(c.Parts) {
			out.Cooks = append(out.Cooks, c)
			continue
		}
		if len(parts) == 0 && len(c.Packs) == 0 {
			continue
		}
		for _, pk := range c.Packs {
			total += pk.Halves
		}
		c.Parts, c.Total = parts, total
		out.Cooks = append(out.Cooks, c)
	}
	return out, orphans
}

// markRemoved — слотам keys в core, где рецепт сменился против плана p, пометка ReasonRecipeRemoved: какой рецепт ушёл
// и когда его убрали.
func (p *Plan) markRemoved(tx *gorm.DB, core *weekplan.Plan, keys []weekplan.SlotKey) error {
	if len(keys) == 0 {
		return nil
	}
	was := map[weekplan.SlotKey]uint{}
	for _, sp := range p.Core.Slots {
		was[sp.Key] = sp.RecipeID
	}
	var gone []uint
	mark := map[weekplan.SlotKey]bool{}
	for _, k := range keys {
		if was[k] != 0 {
			mark[k] = true
			gone = append(gone, was[k])
		}
	}
	stamps, err := removedAt(tx, gone)
	if err != nil {
		return err
	}
	for i := range core.Slots {
		sp := &core.Slots[i]
		old := was[sp.Key]
		if !mark[sp.Key] || sp.RecipeID == old {
			continue
		}
		params := map[string]any{"from_recipe": old}
		if at := stamps[old]; at != "" {
			params["removed_at"] = at
		}
		sp.Reasons = append(sp.Reasons, weekplan.Reason{Code: ReasonRecipeRemoved, Params: params})
	}
	return nil
}

// replanGone — пересобрать слоты keys (остальное как было, weekplan.Replan; и то, что разошлось с домом, — drift).
// restore — слоты, куда вернуть рецепт (закрепляется). Блюда заведённых дней закреплены во входе (gather): план встаёт
// за ними. ok=false — не сошлось: план не меняется.
func (p *Plan) replanGone(tx *gorm.DB, org uint, keys []weekplan.SlotKey, restore map[weekplan.SlotKey]uint) ([]SlotChange, bool, error) {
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
	gone := keys
	if restore != nil {
		gone = nil
	}
	core, err := p.replan(tx, g, gone, keys...)
	if errors.Is(err, ErrInvalid) {
		log.Printf("plans: replace gone recipes in plan %d of org %d: %v", p.Row.ID, org, err)
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	core.Warnings = append(core.Warnings, collected(tx, org, p.Row.Week)...)
	seed := map[weekplan.SlotKey]bool{}
	for _, k := range keys {
		seed[k] = true
	}
	var out []SlotChange
	for _, sp := range core.Slots {
		old := was[sp.Key]
		if !seed[sp.Key] || sp.RecipeID == old {
			continue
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

// ReplaceGone — во всех планах дома с дня from слоты с рецептом не из дома получают похожее блюдо (готовка такого
// рецепта, которая осталась без своего слота, уходит). Заведённые дни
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
		if err := tx.Raw(`SELECT (SELECT count(*) FROM week_plan_slots WHERE week_plan_id = ? AND date >= ? AND recipe_id IS NOT NULL
			AND source <> ? AND recipe_id NOT IN (SELECT id FROM recipes WHERE organization_id = ? AND is_active))
			+ (SELECT count(*) FROM week_plan_cooks WHERE week_plan_id = ? AND date >= ? AND NOT fixed
			AND recipe_id NOT IN (SELECT id FROM recipes WHERE organization_id = ? AND is_active))`,
			row.ID, from, string(weekplan.SourcePack), org, row.ID, from, org).Scan(&n).Error; err != nil {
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
		if len(keys) == 0 && !p.goneCook(active, from) {
			continue
		}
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
