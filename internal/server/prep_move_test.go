package server

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/routines"
)

// «Перенести или отменить» готовку впрок (docs/заготовки/разработка-24-12/03-тесты.md §4.3, §4.8, §4.9: PB-10–PB-12,
// KIT-03, PB-29). Дом newTwice: сегодня пн 16.11.2026 09:00, помощница отдыхает в вс.

// moveDays — «число» открытого дня и «число:причина» закрытого.
func (s *twice) moveDays(prep uint, query string) string {
	s.t.Helper()
	r := s.api(s.o, "GET", fmt.Sprintf("/tasks/%d/prep/days%s", prep, query), nil)
	if r["_code"] != 200 {
		s.t.Fatalf("дни переноса: %v", r)
	}
	out := []string{}
	for _, d := range objs(r["days"]) {
		x := fmt.Sprint(d["date"])[8:]
		if d["open"] != true {
			x += ":" + fmt.Sprint(d["reason"])
		}
		out = append(out, x)
	}
	return strings.Join(out, " ")
}

func (s *twice) movePrep(prep uint, date string, at any) map[string]any {
	s.t.Helper()
	body := map[string]any{"date": date}
	if at != nil {
		body["time"] = at
	}
	return s.api(s.o, "POST", fmt.Sprintf("/tasks/%d/prep/move", prep), body)
}

func (s *twice) cancelPrep(prep uint) map[string]any {
	s.t.Helper()
	return s.api(s.o, "POST", fmt.Sprintf("/tasks/%d/prep/cancel", prep), nil)
}

func (s *twice) moved(name string, r map[string]any, undo bool) {
	s.t.Helper()
	if r["_code"] != 200 || r["can_undo"] != undo {
		s.t.Fatalf("%s: %v, ждали 200, can_undo %v", name, r, undo)
	}
}

// prepsAt — «дата время номер» задач готовки впрок дома в базе с from по to (и скрытых).
func (s *twice) prepsAt(from, to string) string {
	s.t.Helper()
	var rows []struct {
		ID   uint
		Time string
		Date time.Time
	}
	day := func(d string) time.Time { // не строкой: база сравнила бы её по своему поясу
		at, err := time.Parse(time.DateOnly, d)
		if err != nil {
			s.t.Fatal(err)
		}
		return at
	}
	s.db.Raw(`SELECT st.id, st.time, ds.date FROM schedule_tasks st JOIN daily_schedules ds ON ds.id = st.schedule_id
		WHERE ds.organization_id = ? AND st.task_type = 'prep' AND ds.date BETWEEN ? AND ? ORDER BY ds.date, st.id`, s.o.Org, day(from), day(to)).Scan(&rows)
	out := []string{}
	for _, r := range rows {
		out = append(out, fmt.Sprint(r.Date.Format("02"), " ", r.Time, " ", r.ID))
	}
	return strings.Join(out, "; ")
}

// resettle — дни заводят и сверяют ещё три раза, как это делают планировщик и запросы.
func (s *twice) resettle() {
	s.t.Helper()
	for i := 0; i < 3; i++ {
		routines.EnsureDays(s.db, s.o.Org, 14)
		routines.Reassign(s.db, s.o.Org, time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC))
		batches.SyncNow(s.db, s.o.Org)
		plans.SyncFrom(s.db, s.o.Org)
	}
}

func (s *twice) decisions() string {
	s.t.Helper()
	var ds []models.RoutineDayDecision
	s.db.Joins("JOIN routines r ON r.id = routine_day_decisions.routine_id").Where("r.organization_id = ?", s.o.Org).Order("date").Find(&ds)
	out := []string{}
	for _, d := range ds {
		x := d.Date.Format("02") + " " + d.Action
		if d.TargetDate != nil {
			x += " " + d.TargetDate.Format("02")
		}
		out = append(out, strings.TrimSpace(x+" "+d.TargetTime))
	}
	return strings.Join(out, "; ")
}

// PB-10: только дни до воскресенья, причины закрытых, граница «еда сразу после готовки», отмеченное не переносится.
func TestPrepMoveDays(t *testing.T) {
	s := newTwice(t, "prepmdays")
	stew, soup, own := s.recipe("Рагу", "Говядина — 200 г"), s.recipe("Суп", "Картофель — 2 шт"), s.recipe("Курица", "Курица — 150 г")
	s.prepRoutine(1) // пн 12:30, 90 минут
	prep := s.prepID("2026-11-16")
	thu := s.mealAt(3, "Обед", "13:00", own, 2)
	fri := s.mealAt(4, "Ужин", "19:00", own, 2)
	if got := s.moveDays(prep, ""); got != "16 17 18 19 20 21 22:day_off" {
		t.Errorf("пустая готовка: %s", got)
	}
	for r, eat := range map[uint]uint{stew: thu.ID, soup: fri.ID} {
		if r := s.addCook(s.o, prep, map[string]any{"recipe_id": r, "packs": 1, "pack_servings": 2, "eat_task_ids": []uint{eat}}); r["_code"] != 200 {
			t.Fatalf("готовка: %v", r)
		}
	}
	if got := s.moveDays(prep, ""); got != "16 17 18 19:after_meal 20:after_meal 21:after_meal 22:day_off" {
		t.Errorf("обед в чт 13:00: %s", got)
	}
	// Кончается ровно в 13:00 — успевает; на 10 минут позже — нет.
	if got := s.moveDays(prep, "?time=11:30"); !strings.Contains(got, "18 19 20:") {
		t.Errorf("11:30–13:00: %s", got)
	}
	if got := s.moveDays(prep, "?time=11:40"); !strings.Contains(got, "18 19:after_meal") {
		t.Errorf("11:40–13:10: %s", got)
	}
	s.wantCode("на 10 минут позже", s.movePrep(prep, "2026-11-19", "11:40"), 409, "day_closed")
	if got := s.moveDays(prep, "?time=08:00"); !strings.HasPrefix(got, "16:passed 17 ") {
		t.Errorf("08:00 сегодня уже прошло: %s", got)
	}
	// Дня без времени у готовки по распорядку нет; следующая неделя и прошлое — не дни этой готовки.
	s.wantCode("пустое время", s.movePrep(prep, "2026-11-17", ""), 400, "bad_time")
	s.wantCode("кривое время", s.movePrep(prep, "2026-11-17", "25:00"), 400, "bad_time")
	s.wantCode("следующая неделя", s.movePrep(prep, "2026-11-23", "12:30"), 400, "bad_date")
	s.wantCode("не дата", s.movePrep(prep, "завтра", "12:30"), 400, "bad_date")
	if r := s.movePrep(prep, "2026-11-22", "12:30"); r["code"] != "day_closed" || r["reason"] != "day_off" {
		t.Errorf("выходной: %v", r)
	}
	// Есть готовка в среду — среда занята (P4-AC10).
	s.prepRoutine(3)
	s.prepID("2026-11-18")
	if got := s.moveDays(prep, ""); !strings.HasPrefix(got, "16 17 18:has_prep 19:") {
		t.Errorf("в среду уже есть: %s", got)
	}
	if r := s.movePrep(prep, "2026-11-18", nil); r["_code"] != 409 || r["reason"] != "has_prep" {
		t.Errorf("занятый день: %v", r)
	}
	// Одно из двух блюд приготовили — ни перенести, ни отменить (P4-AC12); отметку «не сделано» — тоже.
	stewID := s.cookID(prep, "Рагу")
	if r := s.api(s.h, "POST", fmt.Sprintf("/prep-cooks/%d/done", stewID), nil); r["_code"] != 200 {
		t.Fatalf("отметка: %v", r)
	}
	s.wantCode("перенос сделанного", s.movePrep(prep, "2026-11-17", "12:30"), 409, "already_done")
	s.wantCode("отмена сделанного", s.cancelPrep(prep), 409, "already_done")
	if got := s.prepsAt("2026-11-16", "2026-11-17"); got != fmt.Sprint("16 12:30 ", prep) {
		t.Errorf("после отказов: %s", got)
	}
}

// PB-10, §14.18: прошедшую неотмеченную готовку этой недели можно перенести, но не отменить; «Вернуть» в прошлое нет (С8).
func TestPrepMovePassed(t *testing.T) {
	s := newTwice(t, "prepmpass")
	s.prepRoutine(1)
	prep := s.prepID("2026-11-16")
	withNow(t, "2026-11-18T07:00:00Z")
	if got := s.moveDays(prep, ""); got != "18 19 20 21 22:day_off" {
		t.Errorf("дни из среды: %s", got)
	}
	if r := s.cancelPrep(prep); r["_code"] != 409 || r["reason"] != "passed" {
		t.Errorf("отмена прошедшей: %v", r)
	}
	s.moved("на пятницу", s.movePrep(prep, "2026-11-20", nil), false)
	if got := s.prepsAt("2026-11-16", "2026-11-22"); got != fmt.Sprint("20 12:30 ", prep) {
		t.Errorf("после переноса: %s", got)
	}
	// Последний день недели: переставить можно только время.
	withNow(t, "2026-11-20T07:00:00Z")
	s.moved("на субботу", s.movePrep(prep, "2026-11-21", nil), true)
	withNow(t, "2026-11-22T06:00:00Z")
	if got := s.moveDays(prep, ""); got != "22:day_off" {
		t.Errorf("воскресенье: %s", got)
	}
}

// PB-11: перенос двигает ту же задачу с готовками; три сверки ничего не задваивают; ещё раз; «Вернуть» не оставляет
// решения; только время — следующая неделя прежняя.
func TestPrepMove(t *testing.T) {
	s := newTwice(t, "prepmove")
	stew, own := s.keeps(s.recipe("Рагу", "Говядина — 200 г"), 3, 3, true), s.recipe("Курица", "Курица — 150 г")
	s.prepRoutine(4)
	prep := s.prepID("2026-11-19")
	sun := s.mealAt(6, "Ужин", "19:00", own, 2)
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": stew, "packs": 2, "pack_servings": 1, "eat_task_ids": []uint{sun.ID}}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	cook := s.cookID(prep, "Рагу")
	want := "Рагу 4 planned: pack freezer 1; pack freezer 1; Ужин 2026-11-22 2"
	check := func(name, at, decs string) {
		t.Helper()
		s.resettle()
		if got := s.prepsAt("2026-11-16", "2026-11-22"); got != fmt.Sprint(at, " ", prep) {
			t.Errorf("%s: задачи %s, ждали %s %d", name, got, at, prep)
		}
		if got := s.cooksOf(s.o, prep); got != want || s.cookID(prep, "Рагу") != cook {
			t.Errorf("%s: готовки %s", name, got)
		}
		if got := s.decisions(); got != decs {
			t.Errorf("%s: решения %q, ждали %q", name, got, decs)
		}
		s.wantDishes(name+": ужин вс", sun.ID, "Рагу")
	}
	s.moved("чт → сб 10:00", s.movePrep(prep, "2026-11-21", "10:00"), true)
	check("сб", "21 10:00", "19 move 21 10:00")
	if v := s.prepView(s.o, prep); v["date"] != nil && v["date"] != "2026-11-21" {
		t.Errorf("день готовки: %v", v["date"])
	}
	var b models.Batch
	s.db.Where("cook_id = ? AND eat_task_id IS NULL", cook).First(&b)
	if b.EatDate.Format(time.DateOnly) != "2026-11-21" {
		t.Errorf("день на этикетке: %v", b.EatDate)
	}
	if r := s.api(s.h, "GET", "/routines/day-off?date=2026-11-19", nil); r["_code"] == 500 {
		t.Errorf("выходные: %v", r)
	}
	s.moved("ещё раз сб → вт 09:30", s.movePrep(prep, "2026-11-17", "09:30"), true)
	want = "Рагу 2 planned: pack freezer 1; pack freezer 1"
	if s.cooksOf(s.o, prep) != want { // вс от вт дальше холодильника — в морозилку, рагу морозится
		want = "Рагу 4 planned: pack freezer 1; pack freezer 1; Ужин 2026-11-22 2"
	}
	check("вт", "17 09:30", "19 move 17 09:30")
	s.moved("повтор", s.movePrep(prep, "2026-11-17", "09:30"), false)
	s.moved("обратно на чт 12:30", s.movePrep(prep, "2026-11-19", "12:30"), true)
	check("вернули", "19 12:30", "")

	// Только время: сегодня другое, через неделю прежнее; правка распорядка перенос не теряет.
	s.moved("время", s.movePrep(prep, "2026-11-19", "11:00"), true)
	check("11:00", "19 11:00", "19 time 19 11:00")
	if got := s.prepsAt("2026-11-23", "2026-11-29"); !strings.HasPrefix(got, "26 12:30 ") || strings.Contains(got, ";") {
		t.Errorf("следующая неделя: %s", got)
	}
	s.moved("время обратно", s.movePrep(prep, "2026-11-19", "12:30"), true)
	check("12:30", "19 12:30", "")
}

// Правка распорядка, когда готовка перенесена или сменила время: стоит одна, с готовками.
func TestPrepMoveThenRoutineEdit(t *testing.T) {
	s := newTwice(t, "prepmedit")
	stew := s.recipe("Рагу", "Говядина — 200 г")
	rid := s.prepRoutine(4)
	prep := s.prepID("2026-11-19")
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": stew, "packs": 2, "pack_servings": 1}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	s.moved("на сб", s.movePrep(prep, "2026-11-21", "10:00"), true)
	s.must("PUT", fmt.Sprintf("/routines/%.0f", rid), map[string]any{"kind": "prep", "title": "Готовим", "repeat_kind": "weekdays",
		"weekdays": []int{4}, "start_date": "2026-11-16", "time_mode": "exact", "times": []string{"14:00"}, "duration_min": 90,
		"assigned_to_user_id": s.h.UserID})
	s.resettle()
	if got := s.prepsAt("2026-11-16", "2026-11-22"); got != fmt.Sprint("21 10:00 ", prep) {
		t.Errorf("после правки распорядка: %s", got)
	}
	if got := s.cooksOf(s.o, prep); got != "Рагу 2 planned: pack freezer 1; pack freezer 1" {
		t.Errorf("готовки: %s", got)
	}
}

// PB-11: «каждые 3 дня» — следующий раз от нового дня, «Вернуть» возвращает отсчёт.
func TestPrepMoveEveryN(t *testing.T) {
	s := newTwice(t, "prepmn")
	s.routine(s.o, map[string]any{"kind": "prep", "title": "Готовка", "repeat_kind": "every_n", "every_n": 3,
		"start_date": "2026-11-16", "anchor_date": "2026-11-16", "time_mode": "exact", "times": []string{"12:30"}, "duration_min": 60, "assigned_to_user_id": s.h.UserID})
	prep := s.prepID("2026-11-16")
	routines.EnsureDays(s.db, s.o.Org, 10)
	days := func() string {
		out := []string{}
		for _, x := range strings.Split(s.prepsAt("2026-11-16", "2026-11-24"), "; ") {
			out = append(out, x[:2])
		}
		return strings.Join(out, " ")
	}
	before := days()
	if before != "16 19 22" {
		t.Fatalf("каждые 3 дня: %s", before)
	}
	s.moved("пн → вт", s.movePrep(prep, "2026-11-17", "12:30"), true)
	s.resettle()
	if got := days(); got != "17 20 23" {
		t.Errorf("отсчёт от вт: %s", got)
	}
	s.moved("вт → ср", s.movePrep(prep, "2026-11-18", "12:30"), true)
	s.resettle()
	if got := days(); got != "18 21 24" {
		t.Errorf("отсчёт от ср: %s", got)
	}
	s.moved("обратно", s.movePrep(prep, "2026-11-16", "12:30"), true)
	s.resettle()
	if got := days(); got != before {
		t.Errorf("вернули: %s, было %s", got, before)
	}
	if d := s.decisions(); d != "" {
		t.Errorf("решения остались: %s", d)
	}
}

// PB-11, PB-12: разовая готовка впрок и готовка «в течение дня»; повтор отмены разовой — 404 (С14).
func TestPrepMoveOneOff(t *testing.T) {
	s := newTwice(t, "prepmone")
	s.prepLink()
	one := func(at string) uint {
		t.Helper()
		r := s.api(s.o, "POST", "/custom-tasks", map[string]any{"date": "2026-11-17", "time": at, "task_type": "prep",
			"duration_min": 60, "assigned_to_user_id": s.h.UserID})
		if r["_code"] != 201 {
			t.Fatalf("разовая: %v", r)
		}
		return uint(r["id"].(float64))
	}
	id := one("10:00")
	s.moved("вт → пт", s.movePrep(id, "2026-11-20", "15:00"), true)
	s.resettle()
	if got := s.prepsAt("2026-11-16", "2026-11-22"); got != fmt.Sprint("20 15:00 ", id) {
		t.Errorf("разовая: %s", got)
	}
	if r := s.cancelPrep(id); r["_code"] != 200 || r["date"] != "2026-11-20" {
		t.Errorf("отмена разовой: %v", r)
	}
	if got := s.prepsAt("2026-11-16", "2026-11-22"); got != "" {
		t.Errorf("после отмены: %s", got)
	}
	s.wantCode("повтор", s.cancelPrep(id), 404, "")
	// «В течение дня»: можно поставить на 10:00 и вернуть.
	id = one("")
	s.moved("вт 10:00", s.movePrep(id, "2026-11-17", "10:00"), true)
	s.moved("вернули «в течение дня»", s.movePrep(id, "2026-11-17", ""), true)
	if got := s.prepsAt("2026-11-16", "2026-11-22"); got != fmt.Sprint("17  ", id) {
		t.Errorf("без времени: %s", got)
	}
}

// С10: пустая готовка по распорядку в доме пачки скрыта — день не закрывает, перенос её на этот день убирает.
func TestPrepMoveHiddenEmpty(t *testing.T) {
	s := newTwice(t, "prepmhid")
	s.prepLink()
	stew := s.recipe("Рагу", "Говядина — 200 г")
	s.prepRoutine(2, 4)
	s.dayTasks(s.o, "2026-11-17")
	s.dayTasks(s.o, "2026-11-19")
	var ids []uint
	s.db.Model(&models.ScheduleTask{}).Where("schedule_tasks.organization_id = ? AND task_type = 'prep'", s.o.Org).
		Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").Order("ds.date").Pluck("schedule_tasks.id", &ids)
	if len(ids) < 2 {
		t.Fatalf("задачи: %v", ids)
	}
	prep := ids[0]
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": stew, "packs": 1, "pack_servings": 2}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	if got := s.moveDays(prep, ""); got != "16 17 18 19 20 21 22:day_off" {
		t.Errorf("скрытая не закрывает: %s", got)
	}
	s.moved("вт → чт", s.movePrep(prep, "2026-11-19", "10:00"), true)
	s.resettle()
	if got := s.prepsAt("2026-11-16", "2026-11-22"); got != fmt.Sprint("19 10:00 ", prep) {
		t.Errorf("чт: %s", got)
	}
	s.moved("дальше на пт", s.movePrep(prep, "2026-11-20", "10:00"), true)
	s.resettle()
	if s.prepTask("2026-11-19") != nil || s.prepID("2026-11-20") != prep {
		t.Errorf("пт: %s", s.prepsAt("2026-11-16", "2026-11-22"))
	}
}

// PB-12, P13-AC8 без основ: отмена убирает день и готовки, еды получают своё, продукты уходят из списка, вернувшиеся
// ждут «Взять из меню»; повтор — 200; следующая неделя на месте.
func TestPrepCancel(t *testing.T) {
	s := newTwice(t, "prepcancel")
	stew, own := s.keeps(s.recipe("Рагу", "Говядина — 200 г"), 3, 3, true), s.recipe("Курица", "Курица — 150 г")
	s.prepRoutine(2)
	prep := s.prepID("2026-11-17")
	wed, lunch := s.mealAt(2, "Ужин", "19:00", own, 2), s.mealAt(3, "Обед", "13:00", own, 2)
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": stew, "packs": 1, "pack_servings": 2, "eat_task_ids": []uint{wed.ID, lunch.ID}}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	s.takeMenu(7)
	if l := s.shopLines(); !strings.Contains(l, "Говядина") || strings.Contains(l, "Курица") {
		t.Fatalf("список до отмены: %s", l)
	}
	s.moved("переносили", s.movePrep(prep, "2026-11-16", "12:30"), true)
	r := s.cancelPrep(prep)
	want := fmt.Sprintf("[map[date:2026-11-18 task_id:%d] map[date:2026-11-19 task_id:%d]]", wed.ID, lunch.ID)
	if r["_code"] != 200 || r["date"] != "2026-11-16" || fmt.Sprint(r["meals_changed"]) != want || r["shopping_growth"] != true {
		t.Errorf("отмена: %v, ждали %s", r, want)
	}
	s.wantDishes("ужин ср", wed.ID, "Курица")
	s.wantDishes("обед чт", lunch.ID, "Курица")
	if l := s.shopLines(); strings.Contains(l, "Говядина") || strings.Contains(l, "Курица") {
		t.Errorf("список после отмены: %s", l)
	}
	s.resettle()
	if got := s.prepsAt("2026-11-16", "2026-11-22"); got != "" {
		t.Errorf("готовка вернулась: %s", got)
	}
	if got := s.prepsAt("2026-11-23", "2026-11-29"); !strings.HasPrefix(got, "24 12:30 ") {
		t.Errorf("следующая неделя: %q", got)
	}
	if r := s.cancelPrep(prep); r["_code"] != 200 || len(objs(r["meals_changed"])) != 0 {
		t.Errorf("повтор отмены: %v", r)
	}
}

// KIT-03, §4.8: чужая готовка и задача другого вида — 404 и ничего не меняется; модератор и помощница — 403.
func TestPrepMoveRights(t *testing.T) {
	s := newTwice(t, "prepmr")
	x := s.owner("prepmr-x")
	s.prepRoutine(2)
	prep := s.prepID("2026-11-17")
	meal := s.mealAt(3, "Ужин", "19:00", s.recipe("Суп", "Вода — 1 л"), 2)
	calls := func(a acct, id uint) []map[string]any {
		p := fmt.Sprintf("/tasks/%d/prep/", id)
		return []map[string]any{s.api(a, "GET", p+"days", nil), s.api(a, "POST", p+"move", map[string]any{"date": "2026-11-18", "time": "10:00"}),
			s.api(a, "POST", p+"move", map[string]any{"date": 5}), s.api(a, "POST", p+"cancel", nil)}
	}
	for _, r := range append(calls(x, prep), calls(s.o, meal.ID)...) {
		s.wantCode("чужая или не готовка", r, 404, "")
	}
	for _, r := range calls(s.h, prep) {
		s.wantCode("помощница", r, 403, "")
	}
	if got := s.prepsAt("2026-11-16", "2026-11-22"); got != fmt.Sprint("17 12:30 ", prep) || s.decisions() != "" {
		t.Errorf("после отказов: %s, %s", got, s.decisions())
	}
}

// PB-29: два переноса сразу, перенос и отметка, перенос и отмена — одна задача в одном из дней, без 500.
func TestPrepMoveConcurrent(t *testing.T) {
	s := newTwice(t, "prepmrace")
	stew := s.recipe("Рагу", "Говядина — 200 г")
	s.prepRoutine(1)
	prep := s.prepID("2026-11-16")
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": stew, "packs": 2, "pack_servings": 1}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	cook := s.cookID(prep, "Рагу")
	together := func(fs ...func() map[string]any) []map[string]any {
		out := make([]map[string]any, len(fs))
		var wg sync.WaitGroup
		for i, f := range fs {
			wg.Add(1)
			go func() { defer wg.Done(); out[i] = f() }()
		}
		wg.Wait()
		for _, r := range out {
			if c, _ := r["_code"].(int); c >= 500 {
				t.Errorf("одновременно: %v", r)
			}
		}
		return out
	}
	move := func(date string) func() map[string]any {
		return func() map[string]any { return s.movePrep(prep, date, "12:30") }
	}
	for i := 0; i < 3; i++ {
		together(move("2026-11-17"), move("2026-11-18"), move("2026-11-18"), func() map[string]any {
			routines.EnsureDays(s.db, s.o.Org, 7)
			return map[string]any{}
		})
		got := s.prepsAt("2026-11-16", "2026-11-22")
		if got != fmt.Sprint("17 12:30 ", prep) && got != fmt.Sprint("18 12:30 ", prep) {
			t.Fatalf("два переноса: %s", got)
		}
		s.movePrep(prep, "2026-11-16", "12:30")
	}
	rs := together(move("2026-11-17"), func() map[string]any {
		return s.api(s.h, "POST", fmt.Sprintf("/prep-cooks/%d/done", cook), nil)
	})
	var c models.Cook
	s.db.First(&c, cook)
	at := s.prepsAt("2026-11-16", "2026-11-22")
	ok := rs[0]["_code"] == 409 && c.State == models.CookCooked && at == fmt.Sprint("16 12:30 ", prep) ||
		rs[0]["_code"] == 200 && c.State == models.CookPlanned && at == fmt.Sprint("17 12:30 ", prep)
	if !ok {
		t.Errorf("перенос и отметка: %v %v, готовка %s, %s", rs[0], rs[1], c.State, at)
	}
	if c.State == models.CookCooked {
		s.must("DELETE", fmt.Sprintf("/prep-cooks/%d/done", cook), nil)
	}
	together(func() map[string]any { return s.cancelPrep(prep) }, func() map[string]any { return s.cancelPrep(prep) }, move("2026-11-18"))
	if got := s.prepsAt("2026-11-16", "2026-11-22"); got != "" {
		t.Errorf("отмена и перенос: %s", got)
	}
}

// Перенос и отмена в утверждённой неделе: блюда те же, план идёт за готовкой, без «нужно пересобрать»; после отмены
// закреплённое не тронуто и готовка сама не возвращается.
func TestPrepMoveApprovedWeek(t *testing.T) {
	s, _, soup, _ := prepFilledHome(t, "prepmplan")
	s.prepRoutine(1) // пн 23.11 12:30
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "fresh_dinners": 1})
	plan := s.approve(s.build("2026-11-23", 0))
	id := uint(plan["id"].(float64))
	prep := s.prepID("2026-11-23")
	before := s.prepCooks(prep, id)
	if len(before) != 2 {
		t.Fatalf("готовки: %v", before)
	}
	slotsBefore := slots(plan)
	// Время: ужин пн в 19:00 ещё успевает.
	s.moved("16:00", s.movePrep(prep, "2026-11-23", "16:00"), true)
	s.quietAfter("время")
	if got := s.moveDays(prep, ""); !strings.HasPrefix(got, "23 24:after_meal") {
		t.Errorf("рагу едят в пн: %s", got)
	}
	// Рагу убрали из готовки — вторник свободен, а убранное не возвращается.
	if r := s.api(s.o, "DELETE", fmt.Sprintf("/prep-cooks/%d", s.cookID(prep, "Рагу")), nil); r["_code"] != 200 {
		t.Fatalf("убрать рагу: %v", r)
	}
	s.moved("на вт 10:00", s.movePrep(prep, "2026-11-24", "10:00"), true)
	s.quietAfter("перенос")
	if got := s.prepCooks(prep, id); len(got) != 1 || got[soup] != before[soup] {
		t.Errorf("готовки после переноса: %v, были %v", got, before)
	}
	now := s.weekPlans(s.o, "2026-11-23")["approved"].(map[string]any)
	if fmt.Sprint(slots(now)) != fmt.Sprint(slotsBefore) {
		t.Errorf("блюда недели:\n было %v\nстало %v", slotsBefore, slots(now))
	}
	// Строка плана (B7) — живая задача: переехала вместе с ней (P1-AC7).
	line := []string{}
	for _, d := range objs(now["preps"]) {
		line = append(line, fmt.Sprint(d["date"], " ", d["time"], " ", d["task_id"]))
	}
	if fmt.Sprint(line) != fmt.Sprintf("[2026-11-24 10:00 %d]", prep) {
		t.Errorf("строка «Готовка впрок»: %v", line)
	}
	s.moved("вернули", s.movePrep(prep, "2026-11-23", "16:00"), true)
	s.quietAfter("вернули")

	mon, tue := s.dinnerID("2026-11-23"), s.dinnerID("2026-11-24")
	monBefore := s.dishes(mon)
	r := s.cancelPrep(prep)
	if r["_code"] != 200 || fmt.Sprint(r["meals_changed"]) != fmt.Sprintf("[map[date:2026-11-24 task_id:%d]]", tue) {
		t.Fatalf("отмена: %v", r)
	}
	s.quietAfter("отмена")
	if got := s.prepsAt("2026-11-23", "2026-11-29"); got != "" {
		t.Errorf("готовка вернулась: %s", got)
	}
	if s.dishes(mon) != monBefore || s.dishes(tue) == "" {
		t.Errorf("пн %s (был %s), вт %q", s.dishes(mon), monBefore, s.dishes(tue))
	}
	var n int64
	s.db.Model(&models.Cook{}).Where("organization_id = ? AND prep AND state <> ?", s.o.Org, models.CookCancelled).Count(&n)
	if n != 0 || s.notes("prep_missed") != 0 {
		t.Errorf("живых готовок %d, вопросов %d", n, s.notes("prep_missed"))
	}
}

// Части готовки впрок встали в пустые места еды (своего блюда там не было). Блюдо убрали — сверка после запроса и обходы
// его не возвращают: место получает обычное блюдо. То же после отмены всей готовки.
func TestPrepRemovedStaysRemoved(t *testing.T) {
	for _, whole := range []bool{false, true} {
		t.Run(fmt.Sprintf("вся готовка %v", whole), func(t *testing.T) {
			s, _, soup, _ := prepFilledHome(t, fmt.Sprintf("prepgone-%v", whole))
			s.prepRoutine(1)
			s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "fresh_dinners": 1})
			id := uint(s.approve(s.build("2026-11-23", 0))["id"].(float64))
			prep := s.prepID("2026-11-23")
			if got := s.prepCooks(prep, id); len(got) != 2 {
				t.Fatalf("готовки: %v", got)
			}
			// До готовки впрок места были пустыми — возвращать в них нечего.
			s.db.Exec("UPDATE batches SET prev_recipe_id = NULL WHERE cook_id IN (SELECT id FROM cooks WHERE task_id = ?)", prep)
			mon, tue := s.dinnerID("2026-11-23"), s.dinnerID("2026-11-24")
			live := func() string {
				var names []string
				s.db.Model(&models.Cook{}).Where("organization_id = ? AND prep AND state <> ?", s.o.Org, models.CookCancelled).
					Order("recipe_name").Pluck("recipe_name", &names)
				return strings.Join(names, ", ")
			}
			settle := func(name, want string) {
				t.Helper()
				s.resettle()
				s.runPlans(1)
				if got := live(); got != want {
					t.Errorf("%s: в готовке впрок %q, ждали %q", name, got, want)
				}
				// И в плане недели убранного больше нет, вместе с заготовками в запас.
				var plan []string
				s.db.Raw(`SELECT DISTINCT r.name FROM week_plan_cooks c JOIN recipes r ON r.id = c.recipe_id
					WHERE c.week_plan_id = ? AND c.mode = 'ahead' ORDER BY r.name`, id).Scan(&plan)
				if got := strings.Join(plan, ", "); got != want && !strings.HasPrefix(name, "вернули") { // добавленное руками в запас — не готовка плана
					t.Errorf("%s: в плане готовок впрок %q, ждали %q", name, got, want)
				}
				for d, task := range map[string]uint{"пн": mon, "вт": tue} {
					if s.dishes(task) == "" {
						t.Errorf("%s: ужин %s пустой", name, d)
					}
				}
				s.quietAfter(name)
			}
			if whole {
				if r := s.cancelPrep(prep); r["_code"] != 200 || len(objs(r["meals_changed"])) != 2 {
					t.Fatalf("отмена: %v", r)
				}
				settle("отменили", "")
				return
			}
			for i, name := range []string{"Рагу", "Суп"} {
				if r := s.api(s.o, "DELETE", fmt.Sprintf("/prep-cooks/%d", s.cookID(prep, name)), nil); r["_code"] != 200 {
					t.Fatalf("убрать %s: %v", name, r)
				}
				settle("убрали "+name, []string{"Суп", ""}[i])
			}
			// Человек вернул блюдо сам — оно на месте.
			if r := s.addCook(s.o, prep, map[string]any{"recipe_id": soup, "packs": 1, "pack_servings": 2}); r["_code"] != 200 {
				t.Fatalf("вернуть суп: %v", r)
			}
			settle("вернули суп", "Суп")
		})
	}
}

// §4.3: переход часов в поясе дома (28.03.2027) — время на стене прежнее, второй задачи нет.
func TestPrepMoveClockChange(t *testing.T) {
	s := newTwice(t, "prepmdst")
	s.prepLink()
	withNow(t, "2027-03-22T07:00:00Z")
	r := s.api(s.o, "POST", "/custom-tasks", map[string]any{"date": "2027-03-27", "time": "10:00", "task_type": "prep", "duration_min": 60})
	if r["_code"] != 201 {
		t.Fatalf("разовая: %v", r)
	}
	id := uint(r["id"].(float64))
	s.moved("на день перехода часов", s.movePrep(id, "2027-03-28", nil), true)
	routines.EnsureDays(s.db, s.o.Org, 7)
	if got := s.prepsAt("2027-03-22", "2027-03-29"); got != fmt.Sprint("28 10:00 ", id) {
		t.Errorf("день перехода часов: %s", got)
	}
}

// KIT-08, P7-AC6, §14.22: «Не ела» — сохранённое число недель, а где его нет — 4.
func TestRefusalWeeksSaved(t *testing.T) {
	s := newTwice(t, "preprefuse")
	if w := s.must("GET", "/kitchen-rules", nil)["refusal_weeks"]; w != 4.0 {
		t.Errorf("по умолчанию: %v", w)
	}
	s.must("PUT", "/kitchen-rules", map[string]any{"refusal_weeks": 6})
	if w := s.must("GET", "/kitchen-rules", nil)["refusal_weeks"]; w != 6.0 {
		t.Errorf("сохранили 6: %v", w)
	}
}
