// Package routines — «Ритм дома»: из регулярных задач (models.Routine) собираются задачи дня.
//
// Один генератор вместо прежних четырёх (приёмы пищи, зоны уборки, распорядок ребёнка,
// повторяющиеся задачи). Идемпотентен: задача регулярной задачи на день и время ставится один раз;
// удалённая вручную (RoutineSkip) больше не появляется. Требования — helper/docs/work/routines/PRD.md.
package routines

import (
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Days — на сколько дней вперёд собираем задачи (как планировщик).
const Days = 7

// ParseWeekdays: «1,3,5» → {1,3,5}.
func ParseWeekdays(s string) map[int]bool {
	out := map[int]bool{}
	for _, p := range strings.Split(s, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil && n >= 1 && n <= 7 {
			out[n] = true
		}
	}
	return out
}

func day(t time.Time) time.Time { return clock.Day(t) }

// daysBetween — сколько суток от a до b (b ≥ a).
func daysBetween(a, b time.Time) int {
	return int(day(b).Sub(day(a)).Hours() / 24)
}

// DueByRule — по правилу повторения задача приходится на этот день (без решений на день и пропусков).
func DueByRule(r models.Routine, date time.Time) bool {
	date = day(date)
	if date.Before(day(r.StartDate)) {
		return false
	}
	switch r.RepeatKind {
	case models.RepeatEveryN:
		n := r.EveryN
		if n < 1 {
			n = 1
		}
		anchor := day(r.AnchorDate)
		if date.Before(anchor) {
			return false
		}
		return daysBetween(anchor, date)%n == 0
	default:
		return ParseWeekdays(r.Weekdays)[calendar.ISOWeekday(date)]
	}
}

// NextDates — ближайшие n дат по правилу, начиная с from.
func NextDates(r models.Routine, from time.Time, n int) []time.Time {
	var out []time.Time
	d := day(from)
	for i := 0; i < 400 && len(out) < n; i++ {
		if DueByRule(r, d) {
			out = append(out, d)
		}
		d = d.AddDate(0, 0, 1)
	}
	return out
}

// StandardServings — «стандартное» число порций приёма пищи (models.StandardServings).
func StandardServings(dishes []models.RoutineDish) models.Halves {
	return models.StandardServings(dishes)
}

// TaskType — тип задачи дня по категории «Ритма дома» (на нём завязаны еда, иконки, итог дня).
func TaskType(kind string) string {
	switch kind {
	case models.RoutineFood:
		return "meal"
	case models.RoutineClean:
		return "cleaning"
	case models.RoutineKid:
		return "childcare"
	case models.RoutinePrep:
		return models.TaskPrep
	}
	return "custom"
}

// slot — одно время задачи: начало и конец (для промежутка).
type slot struct{ from, to string }

// slots — времена задачи в эту дату (у «других дней» своё время).
func slots(r models.Routine, date time.Time) []slot {
	ts := r.TimesOn(date)
	switch r.TimeMode {
	case models.TimeExact:
		out := []slot{}
		for _, t := range ts {
			if t != "" {
				out = append(out, slot{from: t})
			}
		}
		if len(out) > 0 {
			return out
		}
	case models.TimeSpan:
		if len(ts) == 2 {
			return []slot{{from: ts[0], to: ts[1]}}
		}
	}
	return []slot{{}}
}

// slotsAt — slots, но на этот день выбрали другое время (at не пусто): одна задача в at.
func slotsAt(r models.Routine, date time.Time, at string) []slot {
	if at == "" {
		return slots(r, date)
	}
	return []slot{{from: at}} // своё время на день бывает только у готовки впрок, а у неё нет конца промежутка
}

// chosenTime — время, которое решение на день dec выбрало в самом этом дне (решение time или передача другому с
// новым временем). У move время — про день, куда перенесли, у skip — для «Вернуть».
func chosenTime(dec *models.RoutineDayDecision) string {
	if dec != nil && (dec.Action == models.DecisionTime || dec.Action == models.DecisionUser) {
		return dec.TargetTime
	}
	return ""
}

// assignee — кому задача в этот день и ставить ли её вообще.
// Исполнитель отдыхает → тому, кто поставил (или по решению на день: другому, перенести, не делать).
func assignee(db *gorm.DB, r models.Routine, date time.Time) (uint, bool) {
	if r.Kind == models.RoutinePrep { // сюда перенесли готовку впрок: решения про сам этот день к ней не относятся
		if _, here := movedHere(db, r.OrganizationID, date)[r.ID]; here {
			return assigneeBy(db, r, nil, calendar.IsWorking(db, r.OrganizationID, r.AssignedToUserID, date))
		}
	}
	var dec models.RoutineDayDecision
	var p *models.RoutineDayDecision
	if db.Where("routine_id = ? AND date = ?", r.ID, date).First(&dec).Error == nil {
		p = &dec
	}
	return assigneeBy(db, r, p, calendar.IsWorking(db, r.OrganizationID, r.AssignedToUserID, date))
}

// assigneeBy — то же по уже загруженному решению на день и признаку «исполнитель работает».
func assigneeBy(db *gorm.DB, r models.Routine, dec *models.RoutineDayDecision, working bool) (uint, bool) {
	if dec != nil && dec.Action == models.DecisionTime {
		dec = nil // поменяли только время: исполнитель — как обычно
	}
	if working && dec == nil {
		return r.AssignedToUserID, true
	}
	if dec != nil {
		switch dec.Action {
		case models.DecisionSkip, models.DecisionMove:
			return 0, false
		case models.DecisionUser:
			if dec.UserID != nil {
				return *dec.UserID, true
			}
		}
	}
	return Owner(db, r), true
}

// Owner — тот, кто поставил задачу; ушёл из дома — основной админ.
func Owner(db *gorm.DB, r models.Routine) uint {
	var n int64
	db.Model(&models.Membership{}).Where("organization_id = ? AND user_id = ? AND status = ?",
		r.OrganizationID, r.CreatedBy, models.MembershipActive).Count(&n)
	if n > 0 {
		return r.CreatedBy
	}
	var org models.Organization
	if db.First(&org, r.OrganizationID).Error == nil && org.OwnerUserID != 0 {
		return org.OwnerUserID
	}
	return r.CreatedBy
}

// movedHere — регулярные задачи, перенесённые на этот день решением «перенести»
// (значение — выбранное время; пусто — как в распорядке).
func movedHere(db *gorm.DB, orgID uint, date time.Time) map[uint]string {
	var rows []struct {
		RoutineID  uint
		TargetTime string
	}
	db.Model(&models.RoutineDayDecision{}).Select("routine_day_decisions.routine_id, routine_day_decisions.target_time").
		Joins("JOIN routines ON routines.id = routine_day_decisions.routine_id").
		Where("routines.organization_id = ? AND routine_day_decisions.action = ? AND routine_day_decisions.target_date = ?",
			orgID, models.DecisionMove, date).
		Order("routine_day_decisions.id").Scan(&rows)
	out := map[uint]string{}
	for _, r := range rows {
		out[r.RoutineID] = r.TargetTime
	}
	return out
}

// HasAny — есть ли у дома активные регулярные задачи.
func HasAny(db *gorm.DB, orgID uint) bool {
	var n int64
	db.Model(&models.Routine{}).Where("organization_id = ? AND active = ?", orgID, true).Count(&n)
	return n > 0
}

// LockDay — блокировка «дом + дата» до конца транзакции. Сборку дня ведут запрос клиента,
// часовой планировщик, очередь пушей и правка регулярной задачи — иногда одновременно (и на двух
// серверах во время выкатки). Без блокировки каждый видит «задачи ещё нет» и ставит свою копию.
func LockDay(tx *gorm.DB, orgID uint, date time.Time) error {
	date = day(date)
	key := date.Year()*10000 + int(date.Month())*100 + date.Day()
	// Дольше 10 с не ждём: зависшая сборка дня не держит запросы бесконечно.
	if err := tx.Exec("SET LOCAL lock_timeout = '10s'").Error; err != nil {
		return err
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(?::int, ?::int)", int32(orgID), key).Error
}

// FeedKids — детские еды «часть другой еды» (FeedFromMeal), которые только что встали в день, берут часть из своей
// еды (batches.FeedFromMeal; пакет batches ставит его сам — он импортирует этот). Зовётся после сборки дня, вне её
// блокировки (порядок блокировок: покупки → партии → день).
var FeedKids func(db *gorm.DB, orgID uint, date time.Time, kids []uint)

// PlanWait — день в неделе автоплана (internal/plans, задача 09): блюда дня не подбирает PickRecipe — их ставит
// утверждённый план (проекция) или они ждут его без рецепта («соберётся в чт», причина waiting_plan). Показанный рецепт
// так сам не меняется (RT-68). nil или false — как раньше.
var PlanWait func(db *gorm.DB, orgID uint, date time.Time) bool

// ProjectDay — утверждённый план недели в только что заведённый день (plans.Sync). Как FeedKids: после сборки дня, вне её
// блокировки (порядок блокировок: покупки → партии → план → день); внутри чужой транзакции не зовётся — день досверит
// часовой обход плана.
var ProjectDay func(db *gorm.DB, orgID uint, date time.Time)

// SlotTimes — времена задачи регулярной в эту дату (начала промежутков), как их ставит MaterializeDay.
func SlotTimes(r models.Routine, date time.Time) []string {
	var out []string
	for _, s := range slots(r, day(date)) {
		out = append(out, s.from)
	}
	return out
}

// Assignee — кому задача регулярной в этот день и стоит ли она (решения на день, выходной исполнителя).
func Assignee(db *gorm.DB, r models.Routine, date time.Time) (uint, bool) {
	return assignee(db, r, day(date))
}

// MaterializeDay ставит в день дома задачи из регулярных. Возвращает true, если что-то создано.
// Идёт под LockDay; всё нужное для дня читается пачкой (несколько запросов на день, а не на задачу).
// Внутри чужой транзакции (решения на день) детскую еду из семейного не собирает: та держит блокировку дня, а части
// берут блокировку партий раньше неё. Такой день останется со своим детским блюдом.
func MaterializeDay(db *gorm.DB, orgID uint, schedule *models.DailySchedule, date time.Time) bool {
	created := materializeDay(db, orgID, schedule, date)
	if created && ProjectDay != nil && !inTx(db) {
		ProjectDay(db, orgID, day(date))
	}
	return created
}

// InTx — db уже внутри транзакции (дни тогда не заводим и план не сверяем: порядок замков).
func InTx(db *gorm.DB) bool { return inTx(db) }

func inTx(db *gorm.DB) bool {
	committer, ok := db.Statement.ConnPool.(gorm.TxCommitter)
	return ok && committer != nil
}

// materializeDay — MaterializeDay без проекции плана: EnsureDays проецирует, когда заведены все дни (правка
// регулярной убирает дни и ставит заново — сверка одного дня не должна видеть следующие ещё пустыми: еда, которую
// перенесли на другое время, теряла блюдо плана).
func materializeDay(db *gorm.DB, orgID uint, schedule *models.DailySchedule, date time.Time) bool {
	date = day(date)
	created := false
	var kids []uint
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := LockDay(tx, orgID, date); err != nil {
			return err
		}
		created, kids = materializeLocked(tx, orgID, schedule, date)
		return nil
	})
	if err != nil {
		log.Printf("routines: day %s for org %d: %v", date.Format("2006-01-02"), orgID, err)
		return created
	}
	if inTx(db) {
		return created
	}
	if len(kids) > 0 && FeedKids != nil {
		FeedKids(db, orgID, date, kids)
	}
	return created
}

// materializeLocked — сборка дня; kids — новые задачи детских еды «часть другой еды».
func materializeLocked(db *gorm.DB, orgID uint, schedule *models.DailySchedule, date time.Time) (bool, []uint) {
	var list []models.Routine
	if err := db.Preload("Dishes", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).
		Preload("Checklist", func(q *gorm.DB) *gorm.DB { return q.Order("position") }).
		Where("organization_id = ? AND active = ? AND start_date <= ?", orgID, true, date).
		Find(&list).Error; err != nil || len(list) == 0 {
		return false, nil
	}
	moved := movedHere(db, orgID, date)
	var due []models.Routine
	var ids []uint
	for _, r := range list {
		if _, here := moved[r.ID]; here || DueByRule(r, date) {
			due = append(due, r)
			ids = append(ids, r.ID)
		}
	}
	if len(due) == 0 {
		return false, nil
	}

	// Пропуски, решения на день и уже стоящие задачи — по одному запросу на всё.
	var skipIDs []uint
	db.Model(&models.RoutineSkip{}).Where("routine_id IN ? AND date = ?", ids, date).Pluck("routine_id", &skipIDs)
	skipped := map[uint]bool{}
	for _, id := range skipIDs {
		skipped[id] = true
	}
	var decs []models.RoutineDayDecision
	db.Where("routine_id IN ? AND date = ?", ids, date).Find(&decs)
	decision := map[uint]*models.RoutineDayDecision{}
	for i := range decs {
		decision[decs[i].RoutineID] = &decs[i]
	}
	// Времена задачи в этот день: с выбранным на день временем, если оно есть.
	slotsOn := func(r models.Routine) []slot {
		if at, here := moved[r.ID]; here {
			return slotsAt(r, date, at)
		}
		return slotsAt(r, date, chosenTime(decision[r.ID]))
	}
	type placed struct {
		RoutineID uint
		Time      *string
	}
	var rows []placed
	db.Model(&models.ScheduleTask{}).Select("routine_id, time").
		Where("schedule_id = ? AND routine_id IN ?", schedule.ID, ids).Scan(&rows)
	have := map[string]bool{}
	slotKey := func(id uint, t string) string { return strconv.FormatUint(uint64(id), 10) + "|" + t }
	for _, p := range rows {
		t := ""
		if p.Time != nil {
			t = *p.Time
		}
		have[slotKey(p.RoutineID, t)] = true
	}
	// Меню составили руками или еду держит партия «на два раза», а время приёма пищи в «Распорядке» поменяли: тот же
	// приём пищи переезжает на новое время, а не появляется второй (партию молча не отменяем, PRD автоплана 6.6).
	pinned := map[uint][]models.ScheduleTask{}
	var pins []models.ScheduleTask
	db.Select("id", "routine_id", "time").Where("schedule_id = ? AND routine_id IN ? AND completed = ?", schedule.ID, ids, false).
		Where(db.Where("id IN (?)", db.Model(&models.MealPin{}).Select("task_id").Where("organization_id = ?", orgID)).
			Or(heldByBatch, heldArgs()...)).Order("time, id").Find(&pins)
	for _, r := range due {
		at := map[string]bool{}
		for _, s := range slotsOn(r) {
			at[s.from] = true
		}
		for _, p := range pins {
			if *p.RoutineID == r.ID && !at[p.Time] {
				pinned[r.ID] = append(pinned[r.ID], p)
			}
		}
	}
	// Сделанная еда удалённой регулярной с тем же названием и временем — та же еда: регулярную удалили и завели
	// заново (QA 12.12.2026: в дне две «Alice 1» 07:30, сделанная и новая, у помощницы — «Не ела»). Новая регулярная
	// берёт сделанную себе, а не ставит вторую.
	var done []models.ScheduleTask
	db.Select("id", "routine_id", "title", "time").Where("schedule_id = ? AND completed = ? AND routine_id IS NOT NULL", schedule.ID, true).
		Where("NOT EXISTS (SELECT 1 FROM routines ro WHERE ro.id = schedule_tasks.routine_id)").Order("id").Find(&done)
	adopt := func(r models.Routine, at string) bool {
		for i, t := range done {
			if t.ID == 0 || t.Time != at || !strings.EqualFold(strings.TrimSpace(t.Title), strings.TrimSpace(r.Title)) {
				continue
			}
			if db.Model(&models.ScheduleTask{}).Where("id = ?", t.ID).Update("routine_id", r.ID).Error != nil {
				return false
			}
			done[i].ID = 0
			return true
		}
		return false
	}
	// Работает ли исполнитель — один раз на человека.
	working := map[uint]bool{}
	isWorking := func(uid uint) bool {
		w, ok := working[uid]
		if !ok {
			w = calendar.IsWorking(db, orgID, uid, date)
			working[uid] = w
		}
		return w
	}

	// NEW-07 (дома пачки): в день, где уже стоит разовая готовка впрок, постоянную не заводим — двух в дне не бывает.
	// Не смогли проверить — постоянную тоже не заводим: следующая сборка дня её поставит, а лишнюю убрать сложнее.
	oneOffPrep := false
	if models.PrepLinkOn(orgID) {
		var n int64
		if err := db.Model(&models.ScheduleTask{}).Where("schedule_id = ? AND task_type = ? AND routine_id IS NULL", schedule.ID,
			models.TaskPrep).Count(&n).Error; err != nil {
			log.Printf("routines: org %d, %s: one-off prep check: %v", orgID, date.Format("2006-01-02"), err)
			n = 1
		}
		oneOffPrep = n > 0
	}

	var kids []uint
	wait := PlanWait != nil && PlanWait(db, orgID, date)
	created := false
	// Посуда дома — один раз на день и только если рецепт правда подбираем (weekplan.Recipe.NoWare).
	ware := sync.OnceValue(func() kitchen.Kitchen { return models.LoadKitchen(db, orgID) })
	if !wait {
		created = fillEmptyDishes(db, schedule, date, due, ware) // день изменился — вызывающий перечитает задачи
	}
	for _, r := range due {
		if skipped[r.ID] || oneOffPrep && r.Kind == models.RoutinePrep {
			continue
		}
		who, ok := r.AssignedToUserID, true
		if _, here := moved[r.ID]; !here || r.Kind != models.RoutinePrep && DueByRule(r, date) {
			dec := decision[r.ID]
			w := false
			if dec == nil || dec.Action == models.DecisionTime {
				w = isWorking(r.AssignedToUserID)
			}
			who, ok = assigneeBy(db, r, dec, w)
		}
		if !ok {
			continue
		}
		for _, s := range slotsOn(r) {
			if have[slotKey(r.ID, s.from)] {
				continue
			}
			if adopt(r, s.from) {
				have[slotKey(r.ID, s.from)] = true
				continue
			}
			if p := pinned[r.ID]; len(p) > 0 {
				pinned[r.ID] = p[1:]
				if err := db.Model(&models.ScheduleTask{}).Where("id = ?", p[0].ID).
					Updates(map[string]any{"time": s.from, "end_time": s.to}).Error; err == nil {
					have[slotKey(r.ID, s.from)] = true
					created = true
					continue
				}
			}
			id, err := createTask(db, r, schedule, date, s, who, wait, ware)
			if err != nil {
				log.Printf("routines: routine %d, %s: %v", r.ID, date.Format("2006-01-02"), err)
				continue
			}
			if r.ForKid && r.FeedMode == models.FeedFromMeal {
				kids = append(kids, id)
			}
			have[slotKey(r.ID, s.from)] = true
			created = true
		}
	}
	return created, kids
}

// fillEmptyDishes — блюда без рецепта в уже стоящих приёмах пищи дня получают рецепт, если рецепты этого типа появились.
// Дни строятся заранее: пока рецептов не было, блюдо осталось пустым, и без этого оно так и стояло бы пустым (03.12.2026,
// рецепты загрузили после «Распорядка»). Не трогаем сделанное, составленное руками, замены и еду на два раза.
func fillEmptyDishes(db *gorm.DB, schedule *models.DailySchedule, date time.Time, due []models.Routine, ware func() kitchen.Kitchen) bool {
	byID := map[uint]models.Routine{}
	var ids []uint
	for _, r := range due {
		if r.Kind == models.RoutineFood {
			byID[r.ID] = r
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return false
	}
	var empty []struct {
		models.TaskDish
		RoutineID uint
	}
	db.Model(&models.TaskDish{}).Select("task_dishes.*, st.routine_id").
		Joins("JOIN schedule_tasks st ON st.id = task_dishes.task_id").
		Where("st.schedule_id = ? AND st.routine_id IN ? AND st.completed = false", schedule.ID, ids).
		Where("task_dishes.recipe_id IS NULL AND task_dishes.dish_type_id IS NOT NULL AND task_dishes.batch_id IS NULL").
		Where("NOT EXISTS (SELECT 1 FROM meal_pins mp WHERE mp.task_id = st.id)").
		Where("NOT EXISTS (SELECT 1 FROM meal_swaps ms WHERE ms.task_id = st.id)").
		Where("NOT EXISTS (SELECT 1 FROM cooks c WHERE c.task_id = st.id)").
		Where("NOT EXISTS (SELECT 1 FROM batches b WHERE b.eat_task_id = st.id)").
		Where("(? OR "+notEmptied+")", day(date).After(clock.OrgToday(db, schedule.OrganizationID))).
		Order("task_dishes.task_id, task_dishes.position").Scan(&empty)
	touched := map[uint]models.Routine{}
	before := map[uint]string{} // подпись, как её поставили при создании: названия блюд, что уже были
	names := func(taskID uint) string {
		var ns []string
		db.Model(&models.TaskDish{}).Select("recipes.name").
			Joins("JOIN recipes ON recipes.id = task_dishes.recipe_id").
			Where("task_dishes.task_id = ?", taskID).Order("task_dishes.position").Pluck("recipes.name", &ns)
		return strings.Join(ns, " · ")
	}
	for _, e := range empty {
		r := byID[e.RoutineID]
		if _, ok := before[e.TaskID]; !ok {
			before[e.TaskID] = names(e.TaskID)
		}
		used := map[uint]bool{}
		var have []uint
		db.Model(&models.TaskDish{}).Where("task_id = ? AND recipe_id IS NOT NULL", e.TaskID).Pluck("recipe_id", &have)
		for _, id := range have {
			used[id] = true
		}
		rec := PickRecipeFor(db, ware(), r, models.RoutineDish{Position: e.Position, DishTypeID: *e.DishTypeID}, date, used)
		if rec == nil {
			continue
		}
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := recipelog.Tag(tx, recipelog.CauseDayBuild, recipelog.ReasonFillEmpty); err != nil {
				return err
			}
			res := tx.Model(&models.TaskDish{}).Where("id = ? AND recipe_id IS NULL", e.ID).Update("recipe_id", rec.ID)
			if res.Error != nil || res.RowsAffected == 0 {
				return res.Error
			}
			if err := tx.Exec("INSERT INTO meal_recipes (schedule_task_id, recipe_id) VALUES (?, ?) ON CONFLICT DO NOTHING", e.TaskID, rec.ID).Error; err != nil {
				return err
			}
			return tx.Model(&models.ScheduleTask{}).Where("id = ? AND recipe_id IS NULL", e.TaskID).Update("recipe_id", rec.ID).Error
		})
		if err != nil {
			log.Printf("routines: fill dish %d: %v", e.ID, err)
			continue
		}
		touched[e.TaskID] = r
	}
	// Подпись приёма пищи — названия блюд, если у регулярной задачи нет своего описания (как при создании)
	// и подпись не правили руками.
	for taskID, r := range touched {
		if r.Description != "" {
			continue
		}
		db.Model(&models.ScheduleTask{}).Where("id = ? AND description = ?", taskID, before[taskID]).Update("description", names(taskID))
	}
	return len(touched) > 0
}

// categoryFor — категория задачи: своя у регулярной задачи (если она ещё есть в доме) или системная по виду.
// Категорию могли удалить уже после того, как список регулярных задач прочитан: с её номером задача не создалась бы.
func categoryFor(db *gorm.DB, r models.Routine) *uint {
	if r.TaskCategoryID != nil {
		var n int64
		db.Model(&models.TaskCategory{}).Where("id = ? AND organization_id = ?", *r.TaskCategoryID, r.OrganizationID).Count(&n)
		if n > 0 {
			return r.TaskCategoryID
		}
	}
	// Питомцы — своя системная категория с лапой (тип задачи остаётся custom: на нём ничего не завязано).
	if r.Kind == models.RoutinePet {
		if id := models.EnsurePetCategory(db, r.OrganizationID); id != nil {
			return id
		}
	}
	key := TaskType(r.Kind)
	if r.Kind == models.RoutinePrep {
		key = "meal" // день заготовки — с иконкой еды
	}
	var cat models.TaskCategory
	if db.Where("organization_id = ? AND system_key = ?", r.OrganizationID, key).First(&cat).Error == nil {
		return &cat.ID
	}
	return nil
}

// wait — неделя автоплана (PlanWait): нового рецепта не подбираем (поставит план), показанный до пересборки остаётся.
func createTask(db *gorm.DB, r models.Routine, schedule *models.DailySchedule, date time.Time, s slot, who uint, wait bool,
	ware func() kitchen.Kitchen) (uint, error) {
	var created uint
	err := db.Transaction(func(tx *gorm.DB) error {
		id := r.ID
		uid := who
		task := models.ScheduleTask{
			OrganizationID:   r.OrganizationID,
			ScheduleID:       schedule.ID,
			TaskType:         TaskType(r.Kind),
			Time:             s.from,
			EndTime:          s.to,
			Title:            r.Title,
			Description:      r.Description,
			Priority:         r.Priority,
			TaskCategoryID:   categoryFor(tx, r),
			AssignedToUserID: &uid,
			RoutineID:        &id,
			Lang:             r.Lang, // текст — из регулярной задачи
		}
		if who == r.AssignedToUserID {
			task.AssigneeLabel = r.AssigneeLabel // для кого задача, пока человек не вступил (онбординг)
		}
		if r.Kind == models.RoutinePrep {
			task.Duration = r.DurationMin
			if task.Duration <= 0 {
				task.Duration = models.DefaultPrepMin
			}
		}
		if len(r.Checklist) > 0 {
			items := make([]models.ChecklistEntry, 0, len(r.Checklist))
			for _, c := range r.Checklist {
				items = append(items, models.ChecklistEntry{Text: c.Text})
			}
			raw, _ := json.Marshal(items)
			task.Checklist = string(raw)
		}
		var dishes []models.TaskDish
		carry := map[int]bool{}          // блюда, где встал рецепт, стоявший до пересборки
		packs := map[int]*models.Batch{} // блюда «из запаса»: какой пакет
		if r.FeedMode != models.FeedStock || wait {
			packs = nil
		}
		if r.Kind == models.RoutineFood && len(r.Dishes) > 0 {
			// У «других дней» свои порции.
			day := r.DishesOn(r.Dishes, date)
			std := StandardServings(day)
			task.Servings = std
			task.Duration = 60
			used := map[uint]bool{}
			var names []string
			for _, d := range day {
				dt := d.DishTypeID
				td := models.TaskDish{Position: d.Position, DishTypeID: &dt}
				if d.Servings != std {
					td.Servings = d.Servings
				}
				rec, err := stockPack(tx, r, d, date, s.from, used, packs, len(dishes))
				if err != nil {
					return err
				}
				if rec == nil {
					// Пересобранная задача берёт показанный рецепт и в неделе автоплана (RT-68); нового не подбираем.
					if rec = carried(tx, r, schedule.ID, date, s.from, d.DishTypes(), used); rec != nil {
						carry[len(dishes)] = true
					} else if !wait {
						rec = PickRecipeFor(tx, ware(), r, d, date, used)
					}
				}
				if rec != nil {
					rid := rec.ID
					td.RecipeID = &rid
					used[rid] = true
					names = append(names, rec.Name)
					if task.RecipeID == nil {
						task.RecipeID = &rid
					}
				}
				dishes = append(dishes, td)
			}
			if task.Description == "" {
				task.Description = strings.Join(names, " · ")
			}
		}
		if err := tx.Create(&task).Error; err != nil {
			return err
		}
		created = task.ID
		for i := range dishes {
			dishes[i].TaskID = task.ID
			if p := packs[i]; p != nil {
				dishes[i].BatchID = &p.ID
				if err := models.TakePack(tx, p, task.ID, date, dishes[i].Position); err != nil {
					return err
				}
			}
			if err := tx.Create(&dishes[i]).Error; err != nil {
				return err
			}
			if dishes[i].RecipeID != nil {
				reason := recipelog.ReasonAutoPick
				if carry[i] {
					reason = recipelog.ReasonCarryOver
				}
				if err := recipelog.Tag(tx, recipelog.CauseDayBuild, reason); err != nil {
					return err
				}
				if err := tx.Exec("INSERT INTO meal_recipes (schedule_task_id, recipe_id) VALUES (?, ?) ON CONFLICT DO NOTHING",
					task.ID, *dishes[i].RecipeID).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	return created, err
}

// stockPack — еда «из запаса» (feed_mode = stock): блюду при заведении дня — самый старый подходящий пакет (детской еде —
// только «до соли» и только при kid_stock_enabled; PRD 6.4 фаза Б шаг 1, задача 06). Пакета нет — блюдо готовят,
// как обычно. Пакет запоминается в packs[i], отдаётся еде, когда она создана.
func stockPack(tx *gorm.DB, r models.Routine, d models.RoutineDish, date time.Time, at string, used map[uint]bool,
	packs map[int]*models.Batch, i int) (*models.Recipe, error) {
	if packs == nil {
		return nil, nil
	}
	m := models.PackMeal{Date: date, Time: at, ForKid: r.ForKid, Loc: clock.OrgLocation(tx, r.OrganizationID)}
	p, err := models.ClaimPack(tx, r.OrganizationID, dishTypes(tx, r, d), m, clock.Now(),
		models.KidStockOn(tx, r.OrganizationID), used)
	if err != nil || p == nil {
		return nil, err
	}
	var rec models.Recipe
	if err := tx.First(&rec, p.RecipeID).Error; err != nil {
		return nil, err
	}
	packs[i] = p
	return &rec, nil
}

// PickRecipe — рецепт для блюда дня той же оценкой, что у автоплана (weekplan.Choose): разнообразие (то же блюдо
// вчера, через день, на неделе — штраф), 1–2★ не ставим, любимое не чаще раза в 7 дней, малышу — не то, что «Не ела»,
// новых на пробу — не больше 2 в неделю, в будни — быстрее. Смотрим весь дом, а не одну регулярную задачу: будничный и
// выходной обед или обед и ужин с одним типом не должны дать одно и то же два дня подряд. Тип блюда — основной и
// совместимые (dish_types блюда распорядка): детский завтрак берёт и перекус. Рецепт, для которого в доме нет посуды
// («Посуда и техника»), не ставим.
func PickRecipe(db *gorm.DB, r models.Routine, d models.RoutineDish, date time.Time, exclude map[uint]bool) *models.Recipe {
	return PickRecipeFor(db, models.LoadKitchen(db, r.OrganizationID), r, d, date, exclude)
}

// PickRecipeFor — PickRecipe с уже прочитанной посудой дома: когда блюд несколько, она читается один раз.
func PickRecipeFor(db *gorm.DB, k kitchen.Kitchen, r models.Routine, d models.RoutineDish, date time.Time, exclude map[uint]bool) *models.Recipe {
	types := dishTypes(db, r, d)
	var recipes []models.Recipe
	db.Where("organization_id = ? AND dish_type_id IN ? AND is_active = ?", r.OrganizationID, types, true).
		Order("id").Find(&recipes)
	if len(recipes) == 0 {
		return nil
	}
	date = day(date)
	at := func(t time.Time) weekplan.Date { return weekplan.DateOf(t.Year(), t.Month(), t.Day()) }
	meal := weekplan.Slot{Key: weekplan.SlotKey{RoutineID: r.ID, Date: at(date), Position: d.Position}, ForKid: r.ForKid,
		DishTypes: types, Feed: weekplan.FeedCook, Meal: mealOf(db, d.DishTypeID, r.Title)}
	in := weekplan.Input{Week: at(date) - weekplan.Date((int(date.Weekday())+6)%7), Slots: []weekplan.Slot{meal},
		Seed: rand.Uint64()}
	in.Rules.RefusalWeeks = refusalWeeks(db, r.OrganizationID)
	by := map[uint]models.Recipe{}
	for _, rec := range recipes {
		by[rec.ID] = rec
		w := coreRecipe(rec)
		w.NoWare, w.IsBase = !k.Cookable(rec.Needs), rec.IsBase()
		// Без автоплана еду для малыша задаёт тип блюда, который дом выбрал этой еде, — как и раньше: «малышу можно» и
		// «для кого» здесь не отбирают (это правила частей до соли в автоплане).
		w.KidOK, w.Audience = true, weekplan.Family
		in.Recipes = append(in.Recipes, w)
	}
	// Что стоит в днях дома в 4 недели до и неделю после даты: блюда задач и рецепты приёмов пищи (в том числе руками).
	var used []struct {
		RecipeID uint
		Date     time.Time
		ForKid   bool
	}
	db.Raw(`SELECT td.recipe_id, ds.date, COALESCE(rt.for_kid, false) AS for_kid FROM task_dishes td
		JOIN schedule_tasks st ON st.id = td.task_id
		JOIN daily_schedules ds ON ds.id = st.schedule_id
		LEFT JOIN routines rt ON rt.id = st.routine_id
		WHERE st.organization_id = ? AND td.recipe_id IS NOT NULL AND ds.date BETWEEN ? AND ?
		UNION
		SELECT mr.recipe_id, ds.date, COALESCE(rt.for_kid, false) FROM meal_recipes mr
		JOIN schedule_tasks st ON st.id = mr.schedule_task_id
		JOIN daily_schedules ds ON ds.id = st.schedule_id
		LEFT JOIN routines rt ON rt.id = st.routine_id
		WHERE st.organization_id = ? AND ds.date BETWEEN ? AND ?`,
		r.OrganizationID, date.AddDate(0, 0, -28), date.AddDate(0, 0, 7),
		r.OrganizationID, date.AddDate(0, 0, -28), date.AddDate(0, 0, 7)).Scan(&used)
	for _, u := range used {
		in.History = append(in.History, weekplan.Served{RecipeID: u.RecipeID, Date: at(day(u.Date)), ForKid: u.ForKid})
	}
	if r.ForKid {
		var refs []models.KidRefusal
		db.Where("organization_id = ? AND date >= ?", r.OrganizationID, date.AddDate(0, 0, -7*in.Rules.RefusalWeeks)).
			Find(&refs)
		for _, f := range refs {
			in.Refusals = append(in.Refusals, weekplan.Refusal{RecipeID: f.RecipeID, Date: at(day(f.Date))})
		}
	}
	id, _ := weekplan.Choose(in, exclude)
	if id == 0 {
		return nil
	}
	rec := by[id]
	return &rec
}

// refusalWeeks — правило «Не ела» дома из «Кухни» (plans.Rules хранится JSON в kitchen_rules; пакет plans сюда не
// подключить — он сам зависит от routines). Нет правила — по умолчанию ядра.
func refusalWeeks(db *gorm.DB, org uint) int {
	var row models.KitchenRules
	var saved struct {
		RefusalWeeks int `json:"refusal_weeks"`
	}
	if db.Where("organization_id = ?", org).Limit(1).Find(&row).Error == nil && row.OrganizationID != 0 &&
		json.Unmarshal([]byte(row.Rules), &saved) == nil && saved.RefusalWeeks > 0 {
		return saved.RefusalWeeks
	}
	return weekplan.DefaultRules().RefusalWeeks
}

// coreRecipe — рецепт для оценки подбора (без продуктов: дом без автоплана не ведёт «дома»).
func coreRecipe(r models.Recipe) weekplan.Recipe {
	w := weekplan.Recipe{ID: r.ID, Active: r.IsActive, ActiveMin: r.ActiveMin, PrepMin: r.PrepTime, CookMin: r.CookTime,
		KidOK: r.FeedsKid(), Audience: weekplan.Audience(r.Audience), Rating: r.Rating, Protein: r.Protein, Base: r.Base,
		Format: r.Format, Cuisine: r.Cuisine, Heavy: r.Heavy}
	if r.DishTypeID != nil {
		w.DishTypeID = *r.DishTypeID
	}
	if r.KeepsDays != nil {
		w.KeepsDays = *r.KeepsDays
	}
	return w
}

// mealOf — приём пищи блюда по стандартному типу или названию распорядка (для правил обеда и ужина).
func mealOf(db *gorm.DB, typeID uint, title string) weekplan.Meal {
	var t models.DishType
	db.Select("name").Where("id = ?", typeID).Limit(1).Find(&t)
	for _, n := range []string{t.Name, title} {
		switch models.StandardDishType(n) {
		case "breakfast":
			return weekplan.Breakfast
		case "lunch":
			return weekplan.Lunch
		case "dinner":
			return weekplan.Dinner
		case "snack":
			return weekplan.Snack
		}
	}
	return ""
}

// dishTypes — типы, среди которых подбирается рецепт блюда. Блюдо дня знает только основной тип: совместимые —
// у блюда распорядка с тем же номером и основным типом.
func dishTypes(db *gorm.DB, r models.Routine, d models.RoutineDish) []uint {
	if len(d.ExtraDishTypes) > 0 || r.ID == 0 {
		return d.DishTypes()
	}
	var rd models.RoutineDish
	db.Where("routine_id = ? AND position = ? AND dish_type_id = ?", r.ID, d.Position, d.DishTypeID).Limit(1).Find(&rd)
	if rd.ID == 0 {
		return d.DishTypes()
	}
	return rd.DishTypes()
}

// Unpin снимает «составили руками» с будущих несделанных дней регулярной задачи; swaps — и замены блюд.
// Перед удалением и паузой: задача уходит вся, а не остаётся в поставленных руками днях.
func Unpin(db *gorm.DB, orgID, routineID uint, swaps bool) error {
	future := func() *gorm.DB {
		return db.Model(&models.ScheduleTask{}).Select("schedule_tasks.id").Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
			Where("schedule_tasks.routine_id = ? AND schedule_tasks.completed = ? AND ds.date >= ?", routineID, false, clock.OrgToday(db, orgID))
	}
	if err := db.Where("task_id IN (?)", future()).Delete(&models.MealPin{}).Error; err != nil || !swaps {
		return err
	}
	return db.Where("task_id IN (?)", future()).Delete(&models.MealSwap{}).Error
}

// AssignPinned — у регулярной задачи сменили человека: дни, составленные руками, не пересобираются, но делает их он.
// Только те, что стояли на прежнем (was): переданные на день другому не трогаем.
func AssignPinned(db *gorm.DB, r models.Routine, was uint) {
	var rows []struct {
		ID   uint
		Date time.Time
	}
	db.Model(&models.ScheduleTask{}).Select("schedule_tasks.id, ds.date").Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.routine_id = ? AND schedule_tasks.completed = ? AND schedule_tasks.assigned_to_user_id = ? AND ds.date >= ?", r.ID, false, was, clock.OrgToday(db, r.OrganizationID)).
		Where("schedule_tasks.id IN (?)", db.Model(&models.MealPin{}).Select("task_id").Where("organization_id = ?", r.OrganizationID)).Scan(&rows)
	for _, t := range rows {
		if who, ok := assignee(db, r, day(t.Date)); ok {
			db.Model(&models.ScheduleTask{}).Where("id = ?", t.ID).Update("assigned_to_user_id", who)
		}
	}
}

// ClearAll убирает все будущие несделанные дни регулярной задачи, и поправленные руками тоже.
func ClearAll(db *gorm.DB, orgID, routineID uint) error {
	if err := Unpin(db, orgID, routineID, true); err != nil {
		return err
	}
	return ClearFuture(db, orgID, routineID)
}

// ClearFuture убирает будущие невыполненные задачи регулярной задачи (с сегодняшнего дня дома),
// кроме тех, что поправили на день (порции, замена блюда, на два раза). Нужно после правки, паузы и удаления.
func ClearFuture(db *gorm.DB, orgID, routineID uint) error {
	today := clock.OrgToday(db, orgID)
	return clearTasks(db, routineID, recipelog.CauseRoutineEdit, "ds.date >= ?", today)
}

// ClearAfter — как ClearFuture, но со следующего после date дня.
func ClearAfter(db *gorm.DB, routineID uint, date time.Time) error {
	return clearTasks(db, routineID, recipelog.CauseDayOff, "ds.date > ?", day(date))
}

// clearAfterBut — ClearAfter, кроме задачи keep.
func clearAfterBut(db *gorm.DB, routineID uint, date time.Time, keep uint) error {
	return clearTasks(db, routineID, recipelog.CauseDayOff, fmt.Sprintf("schedule_tasks.id <> %d AND ds.date > ?", keep), day(date))
}

// ClearDay убирает невыполненную задачу регулярной задачи в один день (после решения на день).
func ClearDay(db *gorm.DB, routineID uint, date time.Time) error {
	return clearTasks(db, routineID, recipelog.CauseDayOff, "ds.date = ?", day(date))
}

// heldByBatch — задачу держит партия «на два раза»: здесь задуманная готовка или часть, которую ещё не съели.
// Аргументы: models.BatchPlanned, []string{models.BatchPlanned, models.BatchCooked}.
const heldByBatch = `EXISTS (SELECT 1 FROM batches b WHERE (b.state = ? AND b.cook_id IN (SELECT c.id FROM cooks c WHERE c.task_id = schedule_tasks.id))
	OR (b.eat_task_id = schedule_tasks.id AND b.state IN ?))`

func heldArgs() []any {
	return []any{models.BatchPlanned, []string{models.BatchPlanned, models.BatchCooked}}
}

// HeldTask — задача регулярной, которую держит партия, и её день.
type HeldTask struct {
	ID   uint
	Time string
	Date time.Time
}

// Held — будущие невыполненные задачи регулярной, которые держит партия «на два раза».
func Held(db *gorm.DB, orgID, routineID uint) []HeldTask {
	var out []HeldTask
	db.Model(&models.ScheduleTask{}).Select("schedule_tasks.id, schedule_tasks.time, ds.date").
		Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.routine_id = ? AND schedule_tasks.completed = false AND ds.date >= ?", routineID, clock.OrgToday(db, orgID)).
		Where(heldByBatch, heldArgs()...).Order("ds.date, schedule_tasks.time").Scan(&out)
	for i := range out {
		out[i].Date = day(out[i].Date.UTC())
	}
	return out
}

// Блюда убранных задач журнал помнит (reason rebuild): задача, что встанет на их место, возьмёт те же рецепты (carried).
func clearTasks(db *gorm.DB, routineID uint, cause, cond string, arg any) error {
	var ids []uint
	db.Model(&models.ScheduleTask{}).
		Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.routine_id = ? AND schedule_tasks.completed = false AND "+cond, routineID, arg).
		Where("NOT EXISTS (SELECT 1 FROM meal_pins mp WHERE mp.task_id = schedule_tasks.id)"). // составили руками
		Where("NOT EXISTS (SELECT 1 FROM meal_swaps ms WHERE ms.task_id = schedule_tasks.id)").
		// Еда на два раза: первую (пока не приготовили) и вторую держит партия.
		Where("NOT "+heldByBatch, heldArgs()...).
		Pluck("schedule_tasks.id", &ids)
	if len(ids) == 0 {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := recipelog.Tag(tx, cause, recipelog.ReasonRebuild); err != nil {
			return err
		}
		for _, q := range []string{
			"DELETE FROM meal_recipes WHERE schedule_task_id IN ?",
			"DELETE FROM task_dishes WHERE task_id IN ?",
			"DELETE FROM schedule_tasks WHERE id IN ?",
		} {
			if err := tx.Exec(q, ids).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// dayTaskIDs — невыполненные задачи регулярной в этот день (и с заменёнными блюдами).
func dayTaskIDs(db *gorm.DB, routineID uint, date time.Time) []uint {
	var ids []uint
	db.Model(&models.ScheduleTask{}).
		Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.routine_id = ? AND schedule_tasks.completed = false AND ds.date = ?", routineID, day(date)).
		Order("schedule_tasks.id").Pluck("schedule_tasks.id", &ids)
	return ids
}

// Задача дня — строки четырёх таблиц; порядок — для вставки (удаление — в обратном).
var stashTables = []struct{ table, key string }{
	{"schedule_tasks", "id"},
	{"meal_recipes", "schedule_task_id"},
	{"task_dishes", "task_id"},
	{"meal_swaps", "task_id"},
	{"meal_pins", "task_id"},
}

// Stash убирает невыполненные задачи регулярной из дня («не делать», перенос) и возвращает их слепок:
// передумали — Unstash ставит те же задачи с теми же блюдами, порциями и отметками.
func Stash(db *gorm.DB, routineID uint, date time.Time) (string, error) {
	return stashIDs(db, dayTaskIDs(db, routineID, date))
}

func stashIDs(db *gorm.DB, ids []uint) (string, error) {
	if len(ids) == 0 {
		return "", nil
	}
	kept := map[string]json.RawMessage{}
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := recipelog.Tag(tx, recipelog.CauseDayOff, recipelog.ReasonStash); err != nil {
			return err
		}
		for _, t := range stashTables {
			var raw string
			if err := tx.Raw("SELECT COALESCE(json_agg(row_to_json(t))::text, '[]') FROM "+t.table+" t WHERE t."+t.key+" IN ?", ids).
				Scan(&raw).Error; err != nil {
				return err
			}
			kept[t.table] = json.RawMessage(raw)
		}
		for i := len(stashTables) - 1; i >= 0; i-- {
			t := stashTables[i]
			if err := tx.Exec("DELETE FROM "+t.table+" WHERE "+t.key+" IN ?", ids).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	out, err := json.Marshal(kept)
	return string(out), err
}

// Unstash возвращает в день задачи из слепка. Не вышло (правила сменились, рецепт удалили) — день соберётся заново.
func Unstash(db *gorm.DB, kept string) error {
	if kept == "" {
		return nil
	}
	var rows map[string]json.RawMessage
	if err := json.Unmarshal([]byte(kept), &rows); err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := recipelog.Tag(tx, recipelog.CauseDayOff, recipelog.ReasonUnstash); err != nil {
			return err
		}
		for _, t := range stashTables {
			raw, ok := rows[t.table]
			if !ok {
				continue
			}
			if err := tx.Exec("INSERT INTO "+t.table+" SELECT * FROM json_populate_recordset(NULL::"+t.table+", ?::json)", string(raw)).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// DropStash — регулярную изменили: вернуться должна новая, а не прежняя.
func DropStash(db *gorm.DB, routineID uint) {
	db.Model(&models.RoutineDayDecision{}).Where("routine_id = ? AND kept <> ''", routineID).Update("kept", "")
}

// AssignDay — невыполненные задачи регулярной в этот день делает who. Блюда, порции и отметки не трогаем.
func AssignDay(db *gorm.DB, routineID uint, date time.Time, who uint) error {
	ids := dayTaskIDs(db, routineID, date)
	if len(ids) == 0 {
		return nil
	}
	return db.Model(&models.ScheduleTask{}).Where("id IN ?", ids).Update("assigned_to_user_id", who).Error
}

// EnsureDays собирает регулярные задачи дома на ближайшие дни (создавая дни при необходимости).
func EnsureDays(db *gorm.DB, orgID uint, days int) {
	today := clock.OrgToday(db, orgID)
	dates := make([]time.Time, 0, days)
	for i := 0; i < days; i++ {
		dates = append(dates, today.AddDate(0, 0, i))
	}
	EnsureDates(db, orgID, dates)
}

// EnsureDates собирает регулярные задачи дома в эти дни. План недели ставится, когда заведены все: сверка одного дня
// смотрит на остальные (часть и её готовка, список покупок).
func EnsureDates(db *gorm.DB, orgID uint, dates []time.Time) {
	if !HasAny(db, orgID) {
		return
	}
	var made []time.Time
	for _, d := range dates {
		s, err := models.EnsureDailySchedule(db, orgID, d, false)
		if err != nil {
			log.Printf("routines: day %s for org %d: %v", d.Format("2006-01-02"), orgID, err)
			continue
		}
		if materializeDay(db, orgID, &s, d) {
			made = append(made, day(d))
		}
	}
	if ProjectDay == nil || inTx(db) {
		return
	}
	for _, d := range made {
		ProjectDay(db, orgID, d)
	}
}

// DueOn — DueByRule с переносами: регулярная стоит в этот день по правилу или её сюда перенесли.
func DueOn(db *gorm.DB, r models.Routine, date time.Time) bool {
	if DueByRule(r, date) {
		return true
	}
	_, here := movedHere(db, r.OrganizationID, day(date))[r.ID]
	return here
}

// Stands — регулярная задача по-прежнему ставит эту задачу дня: активна, день по правилу (или перенесли сюда) и то же
// время (или выбранное на этот день).
func Stands(db *gorm.DB, r models.Routine, date time.Time, at string) bool {
	date = day(date)
	if !r.Active || !DueOn(db, r, date) {
		return false
	}
	for _, s := range slotsAt(r, date, dayTime(db, r, date)) {
		if s.from == at {
			return true
		}
	}
	return false
}

// StandardFor — обычное число порций приёма пищи регулярной задачи.
func StandardFor(db *gorm.DB, routineIDs []uint) map[uint]models.Halves {
	out := map[uint]models.Halves{}
	if len(routineIDs) == 0 {
		return out
	}
	var dishes []models.RoutineDish
	db.Where("routine_id IN ?", routineIDs).Find(&dishes)
	by := map[uint][]models.RoutineDish{}
	for _, d := range dishes {
		by[d.RoutineID] = append(by[d.RoutineID], d)
	}
	for id, ds := range by {
		out[id] = StandardServings(ds)
	}
	return out
}

// SortedWeekdays: {3,1} → «1,3».
func SortedWeekdays(days []int) string {
	set := map[int]bool{}
	for _, d := range days {
		if d >= 1 && d <= 7 {
			set[d] = true
		}
	}
	keys := make([]int, 0, len(set))
	for d := range set {
		keys = append(keys, d)
	}
	sort.Ints(keys)
	parts := make([]string, len(keys))
	for i, d := range keys {
		parts[i] = strconv.Itoa(d)
	}
	return strings.Join(parts, ",")
}

// Reassign пересчитывает исполнителя невыполненных регулярных задач дома в днях [from, to]:
// помощнику дали отгул — задача у того, кто поставил; отгул сняли — снова у помощника.
// Решения на день (передать, перенести, не делать) учитываются, пока исполнитель отдыхает.
// Порции и замены блюд не трогаем.
func Reassign(db *gorm.DB, orgID uint, from, to time.Time) {
	from, to = day(from), day(to)
	if today := clock.OrgToday(db, orgID); from.Before(today) {
		from = today
	}
	if to.Before(from) {
		return
	}
	voidDecisions(db, orgID, from, to)
	type row struct {
		ID        uint
		RoutineID uint
		Date      time.Time
		Assigned  *uint
	}
	var rows []row
	db.Model(&models.ScheduleTask{}).
		Select("schedule_tasks.id, schedule_tasks.routine_id, ds.date, schedule_tasks.assigned_to_user_id AS assigned").
		Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("ds.organization_id = ? AND schedule_tasks.routine_id IS NOT NULL AND schedule_tasks.completed = false AND ds.date >= ? AND ds.date <= ?",
			orgID, from, to).
		Scan(&rows)
	cache := map[uint]*models.Routine{}
	for _, t := range rows {
		r, ok := cache[t.RoutineID]
		if !ok {
			var x models.Routine
			if db.First(&x, t.RoutineID).Error != nil {
				x.ID = 0
			}
			r = &x
			cache[t.RoutineID] = r
		}
		if r.ID == 0 {
			continue
		}
		who, ok := assignee(db, *r, day(t.Date))
		if !ok || (t.Assigned != nil && *t.Assigned == who) {
			continue
		}
		db.Model(&models.ScheduleTask{}).Where("id = ?", t.ID).Update("assigned_to_user_id", who)
	}
}

// voidDecisions снимает решения на дни [from, to], когда исполнитель всё-таки работает: «не делать», «передать»
// и «перенести» — только на время его отдыха. Иначе задача пропадала у всех, а поменять решение уже нельзя.
// Не трогаем: выполненные (передали и сделали, перенесли и сделали) и перенос «каждые N дней» — от нового дня
// уже отсчитаны следующие.
func voidDecisions(db *gorm.DB, orgID uint, from, to time.Time) {
	var decs []models.RoutineDayDecision
	db.Joins("JOIN routines r ON r.id = routine_day_decisions.routine_id").
		Where("r.organization_id = ? AND routine_day_decisions.date >= ? AND routine_day_decisions.date <= ?", orgID, from, to).
		Find(&decs)
	for _, dec := range decs {
		var r models.Routine
		if db.First(&r, dec.RoutineID).Error != nil || !calendar.IsWorking(db, orgID, r.AssignedToUserID, day(dec.Date)) {
			continue
		}
		if keep, err := keepPrepDecision(db, r, dec); keep || err != nil {
			if err != nil {
				log.Printf("routines: decision of routine %d, %s: %v", r.ID, day(dec.Date).Format("2006-01-02"), err)
			}
			continue
		}
		moved := dec.Action == models.DecisionMove && dec.TargetDate != nil
		if moved && r.RepeatKind == models.RepeatEveryN {
			continue
		}
		where := day(dec.Date)
		if moved {
			where = day(*dec.TargetDate)
		}
		var done int64
		db.Model(&models.ScheduleTask{}).
			Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
			Where("schedule_tasks.routine_id = ? AND schedule_tasks.completed = true AND ds.date = ?", r.ID, where).Count(&done)
		if done > 0 {
			continue
		}
		if err := db.Delete(&dec).Error; err != nil {
			log.Printf("routines: decision of routine %d, %s: %v", r.ID, day(dec.Date).Format("2006-01-02"), err)
			continue
		}
		// Перенесённую копию убираем (по своему правилу день соберётся снова); в день отдыха задачу ставим сразу.
		days := []time.Time{day(dec.Date)}
		if moved {
			_ = ClearDay(db, r.ID, where)
			days = append(days, where)
		}
		if err := Unstash(db, dec.Kept); err != nil {
			log.Printf("routines: unstash routine %d, %s: %v", r.ID, day(dec.Date).Format("2006-01-02"), err)
		}
		for _, d := range days {
			if s, err := models.EnsureDailySchedule(db, orgID, d, false); err == nil {
				MaterializeDay(db, orgID, &s, d)
			}
		}
	}
}

// StashedTaskIDs — какие задачи лежат в слепке: за ними идут готовки дня заготовки.
func StashedTaskIDs(kept string) []uint {
	if kept == "" {
		return nil
	}
	var rows map[string]json.RawMessage
	if json.Unmarshal([]byte(kept), &rows) != nil {
		return nil
	}
	var tasks []struct {
		ID uint `json:"id"`
	}
	if json.Unmarshal(rows["schedule_tasks"], &tasks) != nil {
		return nil
	}
	ids := make([]uint, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	return ids
}

// PrepDue — в день date по «Ритму дома» действительно стоит постоянная готовка впрок (NEW-07: разовую в этот день не
// заводим): по правилу, день не убран («не делаем», RoutineSkip), не перенесён и исполнитель работает (в его выходной
// готовки впрок нет, H9) — или на день выбрали другого.
func PrepDue(db *gorm.DB, org uint, date time.Time) bool {
	return len(prepDueRoutines(db, org, date)) > 0
}

// prepDueRoutines — распорядки готовки впрок, которые по PrepDue стоят в день date.
func prepDueRoutines(db *gorm.DB, org uint, date time.Time) []uint {
	date = day(date)
	var list []models.Routine
	if db.Where("organization_id = ? AND kind = ? AND active", org, models.RoutinePrep).Order("id").Find(&list).Error != nil {
		return nil
	}
	var due []uint
	moved := movedHere(db, org, date)
	for _, r := range list {
		_, here := moved[r.ID]
		if !here && !DueByRule(r, date) {
			continue
		}
		var n int64
		db.Model(&models.RoutineSkip{}).Where("routine_id = ? AND date = ?", r.ID, date).Count(&n)
		if n > 0 {
			continue
		}
		if here { // сюда перенесли: стоит
			due = append(due, r.ID)
			continue
		}
		var dec models.RoutineDayDecision
		if db.Where("routine_id = ? AND date = ?", r.ID, date).Limit(1).Find(&dec); dec.ID != 0 && dec.Action != models.DecisionTime {
			if dec.Action == models.DecisionUser && dec.UserID != nil {
				due = append(due, r.ID)
			}
			continue // не делаем, перенесли или «на мне» владелицы в выходной помощницы — постоянной нет
		}
		if calendar.IsWorking(db, org, r.AssignedToUserID, date) {
			due = append(due, r.ID)
		}
	}
	return due
}

// ReplaceEmptyPrep — разовая готовка впрок встаёт вместо постоянной, которую никто не видит (CR-17, дома с флагом):
// задачи постоянной в день date нет или она пустая (models.DropEmptyPrep). Постоянную убирает на этот день так же, как
// «Убрать из этого дня» (RoutineSkip, задача удалена), — иначе сборка дня и план вернули бы её. Видимая готовка впрок
// (разовая или постоянная с готовками) — false, ничего не меняет. Звать под LockDay.
func ReplaceEmptyPrep(tx *gorm.DB, org uint, date time.Time) (bool, error) {
	return replaceEmptyPrep(tx, org, date, 0)
}

// replaceEmptyPrep — ReplaceEmptyPrep; own — распорядок, чью готовку сюда переносят (0 — нет): его пустая задача этого
// дня уходит, но пропуска ему не ставим — в этом дне он и встанет.
func replaceEmptyPrep(tx *gorm.DB, org uint, date time.Time, own uint) (bool, error) {
	date = day(date)
	if !models.PrepLinkOn(org) { // без флага всё как было: любая готовка впрок дня, собранная или по правилу, — 409
		return !models.HasPrepOn(tx, org, date) && !PrepDue(tx, org, date), nil
	}
	var tasks []models.ScheduleTask
	if err := tx.Model(&models.ScheduleTask{}).Select("schedule_tasks.*").Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND ds.date = ? AND schedule_tasks.task_type = ?", org, date, models.TaskPrep).
		Order("schedule_tasks.id").Find(&tasks).Error; err != nil {
		return false, err
	}
	if len(models.DropEmptyPrep(tx, tasks)) > 0 {
		return false, nil
	}
	skip := prepDueRoutines(tx, org, date)
	for _, t := range tasks {
		if t.RoutineID == nil { // DropEmptyPrep прячет только постоянные; без флага разовая видна
			return false, nil
		}
		if !slices.Contains(skip, *t.RoutineID) {
			skip = append(skip, *t.RoutineID)
		}
	}
	for _, id := range skip {
		if id == own {
			continue
		}
		s := models.RoutineSkip{RoutineID: id, Date: date}
		if err := tx.Where(s).FirstOrCreate(&s).Error; err != nil {
			return false, err
		}
	}
	for i := range tasks {
		if err := deletePrep(tx, org, &tasks[i]); err != nil {
			return false, err
		}
	}
	return true, nil
}

// deletePrep — удалить задачу готовки впрок со связями (готовок в ней уже нет).
func deletePrep(tx *gorm.DB, org uint, t *models.ScheduleTask) error {
	if err := tx.Model(t).Association("Recipes").Clear(); err != nil {
		return err
	}
	if err := tx.Model(t).Association("Zones").Clear(); err != nil {
		return err
	}
	for _, q := range []string{"DELETE FROM meal_swaps WHERE task_id = ?", "DELETE FROM meal_pins WHERE task_id = ?",
		"DELETE FROM task_dishes WHERE task_id = ?", "DELETE FROM schedule_tasks WHERE id = ?"} {
		if err := tx.Exec(q, t.ID).Error; err != nil {
			return err
		}
	}
	return DropTaskDecision(tx, org, t.ID)
}

// PrepMoved — разовую готовку впрок передали другому или перенесли (выходной помощницы): план недели сверяет дни
// готовки впрок (plans.PrepChanged ставит его при init; routines не импортирует plans).
var PrepMoved func(db *gorm.DB, orgID uint, date time.Time)

func prepMoved(db *gorm.DB, orgID uint, t models.ScheduleTask, dates ...time.Time) {
	if PrepMoved == nil || t.TaskType != models.TaskPrep || t.RoutineID != nil {
		return
	}
	for _, d := range dates {
		PrepMoved(db, orgID, d)
	}
}
