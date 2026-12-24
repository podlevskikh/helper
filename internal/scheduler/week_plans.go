package scheduler

import (
	"context"
	"errors"
	"log"
	"sort"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// План недели по расписанию «Кухни» (задача 10 автоплана, PRD С0, 6.7). Каждые 10 минут на ведущем экземпляре:
//   - в день сборки (по умолчанию чт 18:00 по часам дома) — черновик следующей недели и владелице «План готов»;
//   - в день утверждения (пт 18:00) — черновик, который владелица не утвердила, встаёт сам: «Встал сам, изменилось: …»;
//   - накануне дня заготовки утверждённого плана, с 17:00 — «Завтра день заготовки, проверьте покупки».
//
// «Утверждать автоматически» выключено (Rules.ApproveAuto) — второго шага нет: черновик собирается и ждёт владелицу.
//
// Покупки остаются ручными: утверждение в список ничего не пишет (SHOP-48). Ровно один раз при двух экземплярах сервера:
// сборка — plans.BuildNew (план недели есть — не трогает; проверка под замком «дом + неделя», как у дня в RT-19),
// утверждение — plans.Approve под тем же замком (второй получит «уже не черновик»), уведомления — по ключу повтора.
// Пропущенное (сервер лежал, автоплан включили позже) догоняется: неделя без плана, чей день сборки прошёл, собирается
// сразу; черновик, собранный после дня утверждения, встаёт сам через lateApprove после сборки.

// TrackEvent — событие аналитики дома без человека (ставит internal/handlers); nil — не пишем.
var TrackEvent func(db *gorm.DB, org uint, name string, props map[string]any)

const (
	// lateApprove — черновик собран позже дня утверждения: столько времени у владелицы на просмотр.
	lateApprove = 2 * time.Hour
	// prepEveHour — с этого часа (по часам дома) накануне дня заготовки — напоминание о покупках.
	prepEveHour = 17
	// staleRetry — черновик не сходится с днями и после пересборки: следующая попытка не раньше.
	staleRetry = time.Hour
)

// RunWeekPlans — обход домов с включённым автопланом. ctx отменён (перестали быть ведущим, остановка) — следующий
// дом не начинаем.
func (s *Scheduler) RunWeekPlans(ctx context.Context) {
	var orgs []uint
	// Грубый отбор по тексту, точный — LoadRules (испорченная строка правил одного дома не валит обход остальных).
	if err := s.db.Model(&models.KitchenRules{}).Where("rules LIKE ?", `%"autoplan":true%`).Order("organization_id").
		Pluck("organization_id", &orgs).Error; err != nil {
		log.Printf("week plans: %v", err)
		return
	}
	for _, org := range orgs {
		if ctx.Err() != nil {
			return
		}
		s.weekPlansOf(org)
	}
}

// failRetry — сборка или утверждение недели дома не удались (ошибка, паника): следующая попытка не раньше.
const failRetry = time.Hour

// failedRecently — у недели дома недавно был сбой: не повторяем полную сборку каждые 10 минут. Память экземпляра:
// после перезапуска одна лишняя попытка — не беда.
func (s *Scheduler) failedRecently(org uint, week time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.failed[failKey{org, week}]
	return ok && clock.Now().Sub(at) < failRetry
}

func (s *Scheduler) fail(org uint, week time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed == nil {
		s.failed = map[failKey]time.Time{}
	}
	s.failed[failKey{org, week}] = clock.Now()
}

type failKey struct {
	org  uint
	week time.Time
}

// weekPlansOf — один дом. Паника в ядре плана на данных одного дома не роняет сервер (фоновая работа идёт вне
// gin.Recovery) и не мешает остальным домам.
func (s *Scheduler) weekPlansOf(org uint) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("week plans: org %d: panic: %v", org, r)
		}
	}()
	r := plans.LoadRules(s.db, org)
	if !r.Autoplan {
		return
	}
	loc := clock.OrgLocation(s.db, org)
	now := clock.Now().In(loc)
	today := clock.OrgToday(s.db, org)
	for _, week := range []time.Time{plans.Monday(today), plans.Monday(today).AddDate(0, 0, 7)} {
		build := BuildMoment(week, r, loc)
		if now.Before(build) {
			continue
		}
		if s.failedRecently(org, week) {
			continue
		}
		s.weekPlan(org, week, r, loc, now)
	}
	s.prepEve(org, today, now)
}

// BuildMoment — когда собирается неделя week (понедельник): последний день сборки в 7 днях до неё, в build_at по часам дома.
func BuildMoment(week time.Time, r plans.Rules, loc *time.Location) time.Time {
	h, m := hm(r.BuildAt)
	for i := 1; i <= 7; i++ {
		d := week.AddDate(0, 0, -i)
		if int(d.Weekday()) == r.BuildWeekday {
			return time.Date(d.Year(), d.Month(), d.Day(), h, m, 0, 0, loc)
		}
	}
	return time.Date(week.Year(), week.Month(), week.Day()-7, h, m, 0, 0, loc) // не бывает: день недели 0–6
}

// ApproveMoment — первый день утверждения в approve_at не раньше сборки (тот же день и час — сразу после сборки).
func ApproveMoment(build time.Time, r plans.Rules, loc *time.Location) time.Time {
	h, m := hm(r.ApproveAt)
	for i := 0; i <= 7; i++ {
		d := build.AddDate(0, 0, i)
		if int(d.Weekday()) != r.ApproveWeekday {
			continue
		}
		if at := time.Date(d.Year(), d.Month(), d.Day(), h, m, 0, 0, loc); !at.Before(build) {
			return at
		}
	}
	return build.AddDate(0, 0, 7)
}

func hm(s string) (int, int) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 18, 0
	}
	return t.Hour(), t.Minute()
}

// weekPlan — неделя, чей день сборки прошёл: нет плана — собрать; черновик к дню утверждения не утвердили — утвердить.
func (s *Scheduler) weekPlan(org uint, week time.Time, r plans.Rules, loc *time.Location, now time.Time) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("week plans: org %d week %s: panic: %v", org, week.Format(time.DateOnly), r)
			s.fail(org, week)
		}
	}()
	draft, approved, err := plans.Week(s.db, org, week)
	if err != nil {
		log.Printf("week plans: org %d week %s: %v", org, week.Format(time.DateOnly), err)
		return
	}
	if approved != nil {
		// Владелица утвердила (или утвердилось раньше): план не трогаем. Черновик рядом, который с сегодняшнего дня
		// ничего не меняет (новая еда прошла), уходит сам (CR-20).
		if draft != nil {
			plans.TidyDraft(s.db, org, week)
		}
		return
	}
	if draft == nil {
		p, err := plans.BuildNew(s.db, org, week)
		if errors.Is(err, plans.ErrExists) {
			return // собрал другой экземпляр или владелица
		}
		if err != nil {
			log.Printf("week plans: build org %d week %s: %v", org, week.Format(time.DateOnly), err)
			s.fail(org, week)
			return
		}
		if len(p.Core.Slots) > 0 {
			sum := Summary(p)
			sum.Manual = !r.ApproveAuto
			notify.PlanReady(s.db, org, week, sum)
		}
		s.track(org, "week_plan_built", map[string]any{"how": "auto"})
		if n := p.EmptyWare(); n > 0 {
			s.track(org, "slot_empty_ware", map[string]any{"count": n})
		}
		draft = p
	}
	if !r.ApproveAuto {
		return // «вручную»: черновик ждёт владелицу и после срока, и перед закупкой, и собранный поздно
	}
	// NEW-09: накануне обычной закупки, если она раньше правил; срок считается от сборки черновика и раньше не прыгает.
	approveAt, _ := AutoApproveAt(s.db, org, week, r, loc, draft.Row.BuiltAt)
	due := approveAt
	if draft.Row.BuiltAt.After(approveAt) {
		// Собран позже дня утверждения (догон или руками «посмотреть»): владелица знает, что он встанет сам.
		due = draft.Row.BuiltAt.Add(lateApprove)
		if len(draft.Core.Slots) > 0 {
			notify.PlanReady(s.db, org, week, Summary(draft)) // ключ повтора: собрал планировщик — второго не будет
		}
	}
	if now.Before(due) {
		return
	}
	s.autoApprove(org, week, draft, now)
}

// autoApprove — черновик встаёт сам. Разошёлся с днями так, что не дособрать (ErrStale), — пересобрать и утвердить.
// Пересборка — не чаще раза в staleRetry (сборка ставит built_at): черновик, который не сходится и после неё, не
// перемалывается каждые 10 минут, а владелица получает «план нужно пересобрать».
// Утверждаем ровно тот черновик, что видели (версия): владелица пересобрала его в эту минуту — утвердим на следующем
// обходе, с её версией и честным «изменилось».
func (s *Scheduler) autoApprove(org uint, week time.Time, draft *plans.Plan, now time.Time) {
	p, err := plans.Approve(s.db, org, draft.Row.ID, draft.Row.Version, nil, true)
	if errors.Is(err, plans.ErrStale) {
		if now.Sub(draft.Row.BuiltAt) < staleRetry {
			notify.PlanRebuild(s.db, org, week)
			return
		}
		// Тот же черновик под версией, которую мы видели: владелица успела утвердить или пересобрать — не трогаем.
		if cur, _, werr := plans.Week(s.db, org, week); werr != nil || cur == nil || cur.Row.ID != draft.Row.ID {
			return
		}
		var rebuilt *plans.Plan
		if rebuilt, err = plans.Build(s.db, org, week, draft.Row.Version); err == nil {
			p, err = plans.Approve(s.db, org, draft.Row.ID, rebuilt.Row.Version, nil, true)
			if errors.Is(err, plans.ErrStale) {
				notify.PlanRebuild(s.db, org, week) // не сходится и после пересборки: пусть владелица посмотрит
			}
		}
	}
	if err != nil && (p == nil || p.Row.State != models.PlanApproved) {
		if !errors.Is(err, plans.ErrState) && !errors.Is(err, plans.ErrVersion) { // иначе утвердил другой экземпляр или владелица
			log.Printf("week plans: approve org %d week %s: %v", org, week.Format(time.DateOnly), err)
			if !errors.Is(err, plans.ErrStale) {
				s.fail(org, week)
			}
		}
		return
	}
	if err != nil {
		log.Printf("week plans: approved org %d week %s, days not synced: %v", org, week.Format(time.DateOnly), err)
	}
	changed, dishes, langs := s.changes(org, draft, p)
	notify.PlanAuto(s.db, org, week, changed, dishes, langs)
	s.track(org, "week_plan_approved", map[string]any{"how": "auto", "changes": min(changed, 1000)})
}

// changes — сколько блюд встало не так, как в черновике, который видела владелица, и их новые названия по порядку слотов.
// langs — языки названий (models/lang.go): на чужом языке пуш их не покажет.
func (s *Scheduler) changes(org uint, before, after *plans.Plan) (int, []string, []string) {
	was := map[weekplan.SlotKey]uint{}
	for _, sp := range before.Core.Slots {
		was[sp.Key] = sp.RecipeID
	}
	slots := append([]weekplan.SlotPlan(nil), after.Core.Slots...)
	sort.Slice(slots, func(i, j int) bool { return slots[i].Key.String() < slots[j].Key.String() })
	n := 0
	var ids []uint
	seen := map[weekplan.SlotKey]bool{}
	for _, sp := range slots {
		seen[sp.Key] = true
		if rec, ok := was[sp.Key]; ok && rec == sp.RecipeID {
			continue
		}
		n++
		if sp.RecipeID != 0 {
			ids = append(ids, sp.RecipeID)
		}
	}
	for k := range was {
		if !seen[k] {
			n++ // слота больше нет
		}
	}
	if len(ids) == 0 {
		return n, nil, nil
	}
	var recs []models.Recipe
	s.db.Select("id", "name", "lang").Where("organization_id = ? AND id IN ?", org, ids).Find(&recs)
	byID := map[uint]models.Recipe{}
	for _, r := range recs {
		byID[r.ID] = r
	}
	var out, langs []string
	for _, id := range ids {
		if r := byID[id]; r.Name != "" {
			out, langs = append(out, r.Name), append(langs, models.LangStr(r.Lang))
		}
	}
	if len(out) < n {
		return n, nil, nil // не у всех изменений есть название: «Изменилось блюд: n»
	}
	return n, out, langs
}

// Summary — итог черновика: дней заготовки, готовок в днях, минут готовки в обычный день (среднее, до 5), предупреждений.
func Summary(p *plans.Plan) notify.PlanSummary {
	prep := map[weekplan.Date]bool{}
	cooks := 0
	for _, c := range p.Core.Cooks {
		if c.Slot == nil {
			prep[c.Date] = true
		} else {
			cooks++
		}
	}
	day := map[weekplan.Date]int{}
	for _, m := range p.Core.Minutes {
		if !prep[m.Date] {
			day[m.Date] += m.CookMin
		}
	}
	total, n := 0, 0
	for _, v := range day {
		if v > 0 {
			total, n = total+v, n+1
		}
	}
	avg := 0
	if n > 0 {
		avg = max(5, (total/n+2)/5*5)
	}
	return notify.PlanSummary{PrepDays: len(prep), Cooks: cooks, DayMin: avg, Warnings: len(p.Core.Warnings)}
}

// prepEve — накануне дня заготовки утверждённого плана (с prepEveHour по часам дома) владелице — проверить покупки.
func (s *Scheduler) prepEve(org uint, today, now time.Time) {
	if now.Hour() < prepEveHour {
		return
	}
	tomorrow := today.AddDate(0, 0, 1)
	row, err := plans.Covering(s.db, org, tomorrow)
	if err != nil || row == nil {
		return
	}
	p, err := plans.Load(s.db, org, row.ID)
	if err != nil {
		return
	}
	day := tomorrow.Format(time.DateOnly)
	for _, x := range p.Pending {
		if x.Date == day {
			return // день заготовки уже «не состоялся»: ждёт ответа владелицы
		}
	}
	// Готовки дня заготовки — в днях (проекция плана и добавленные руками; завтра всегда в 7-дневном горизонте).
	var n int64
	s.db.Model(&models.Cook{}).Where("organization_id = ? AND prep AND state = ? AND date = ?", org, models.CookPlanned, tomorrow).Count(&n)
	if n > 0 && features.PrepLink(org) { // CR-17: «Завтра готовка впрок: позиций N, ~M мин», пустую не называем
		var preps []models.ScheduleTask
		s.db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
			Where("ds.organization_id = ? AND ds.date = ? AND schedule_tasks.task_type = ?", org, tomorrow, models.TaskPrep).Find(&preps)
		for _, t := range preps {
			if v, err := models.PrepViewOf(s.db, t); err == nil && len(v.Cooks) > 0 {
				notify.PrepEveLink(s.db, org, day, len(v.Cooks), v.Minutes, t.AssignedToUserID)
			}
		}
		return
	}
	if n > 0 {
		notify.PrepEve(s.db, org, day)
	}
}

func (s *Scheduler) track(org uint, name string, props map[string]any) {
	if TrackEvent != nil {
		TrackEvent(s.db, org, name, props)
	}
}
