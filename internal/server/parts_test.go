package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
)

// Задача 04 автоплана: готовка кормит до трёх еды, в том числе в тот же день (часть «сразу»); «готово к»; детская
// часть до соли; детский ужин из семейного (feed_mode=from_meal). Кейсы WP-05, WP-06, WP-07, TWICE-01/09.

// mealAt — приём пищи в день day в это время.
func (s *twice) mealAt(day int, title, at string, recipe uint, servings int) models.ScheduleTask {
	s.t.Helper()
	tk := s.meal(day, title, recipe, servings)
	s.db.Model(&models.ScheduleTask{}).Where("id = ?", tk.ID).Update("time", at)
	tk.Time = at
	return tk
}

func (s *twice) setParts(cook, recipe uint, eats ...uint) map[string]any {
	s.t.Helper()
	if eats == nil {
		eats = []uint{}
	}
	return s.api(s.o, "PUT", fmt.Sprintf("/tasks/%d/batch", cook), map[string]any{"recipe_id": recipe, "eat_task_ids": eats})
}

// parts — части в задаче: «роль место порции[ до соли]» по порядку.
func (s *twice) parts(id uint) string {
	s.t.Helper()
	out := []string{}
	for _, b := range objs(s.task(id)["batches"]) {
		p := fmt.Sprint(b["role"], " ", b["place"], " ", b["eat_servings"], "/", b["total"])
		if b["before_salt"] == true {
			p += " до соли"
		}
		out = append(out, p)
	}
	return strings.Join(out, "; ")
}

func (s *twice) readyBy(id uint) string {
	s.t.Helper()
	return fmt.Sprint(s.task(id)["ready_by"])
}

// WP-05, WP-06, TWICE-01: часть в тот же день раньше и позже, «готово к» = самая ранняя, напоминание от неё;
// не больше трёх еды; покупки — вся готовка в её дне, в еде частей ничего.
func TestPartsSameDay(t *testing.T) {
	s := newTwice(t, "parts-same-day")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	s.db.Model(&models.Recipe{}).Where("id = ?", beef).Updates(map[string]any{"prep_time": 15, "cook_time": 45})
	dinner := s.mealAt(0, "Ужин", "18:30", beef, 2)
	snack := s.mealAt(0, "Полдник", "17:00", fish, 1)
	late := s.mealAt(0, "Поздний ужин", "21:00", fish, 1)
	wed := s.mealAt(2, "Ужин", "18:30", chicken, 2)
	fri := s.mealAt(4, "Ужин", "18:30", chicken, 2)

	// Старое приложение тот же день не видит; новое — видит, с местом «сразу».
	days := func(q string) string {
		got := []string{}
		for _, d := range objs(s.must("GET", fmt.Sprintf("/tasks/%d/batch-days?recipe_id=%d%s", dinner.ID, beef, q), nil)["days"]) {
			got = append(got, fmt.Sprint(d["date"], " ", d["time"], " ", d["place"]))
		}
		return strings.Join(got, "; ")
	}
	if got := days(""); got != "2026-11-18 18:30 freezer; 2026-11-20 18:30 freezer" {
		t.Errorf("старое приложение: %s", got)
	}
	if got := days("&same_day=1"); got != "2026-11-16 17:00 now; 2026-11-16 21:00 now; 2026-11-18 18:30 freezer; 2026-11-20 18:30 freezer" {
		t.Errorf("тот же день: %s", got)
	}
	if r := s.must("GET", fmt.Sprintf("/tasks/%d/batch-days?recipe_id=%d", dinner.ID, beef), nil); r["max_parts"] != 2.0 {
		t.Errorf("max_parts: %v", r["max_parts"])
	}

	// Две части: полдник раньше в тот же день и среда. Всего 2 + 1 + 2 = 5.
	if r := s.setParts(dinner.ID, beef, snack.ID, wed.ID); r["_code"] != 200 {
		t.Fatalf("две части: %v", r)
	}
	if got := s.parts(dinner.ID); got != "cook now 1/5; cook freezer 2/5" {
		t.Errorf("готовка: %s", got)
	}
	if got := s.parts(snack.ID); got != "eat now 1/5" {
		t.Errorf("полдник: %s", got)
	}
	s.wantDishes("полдник", snack.ID, "Говядина")
	if got := s.readyBy(dinner.ID); got != "17:00" {
		t.Errorf("готово к: %s", got)
	}
	var cook models.Cook
	s.db.Where("task_id = ? AND state = ?", dinner.ID, models.CookPlanned).First(&cook)
	if cook.ReadyBy != "17:00" || cook.Total != 10 {
		t.Errorf("готовка в базе: %+v", cook)
	}
	// Напоминание «начать готовить» — от 17:00: 17:00 − 60 мин.
	var tk models.ScheduleTask
	s.db.Preload("Recipes").First(&tk, dinner.ID)
	models.FillBatches(s.db, []models.ScheduleTask{tk})
	if got := notify.StartAt(&tk); got != "16:00" {
		t.Errorf("начать готовить: %s", got)
	}

	// Третьей части нет (H7): ни списком, ни по одной.
	if r := s.setParts(dinner.ID, beef, snack.ID, wed.ID, fri.ID); r["code"] != "too_many" {
		t.Errorf("три части: %v", r)
	}
	if got := s.parts(dinner.ID); got != "cook now 1/5; cook freezer 2/5" {
		t.Errorf("ошибка ничего не меняет: %s", got)
	}
	if r := s.setParts(dinner.ID, beef, dinner.ID); r["code"] != "bad_day" {
		t.Errorf("своя еда: %v", r)
	}

	// Покупки (WP-06): 5 порций говядины в понедельник, рыба полдника и курица среды не нужны.
	s.collect(s.o, 5)
	if got := sortedList(s.list(s.o)); got != sortedList("Говядина 1 кг; Рыба 100 г; Курица 300 г") {
		t.Errorf("покупки: %s", got)
	}

	// Порции части до готовки — пересчёт «всего».
	s.servings(snack.ID, 2)
	if got := s.parts(dinner.ID); got != "cook now 2/6; cook freezer 2/6" {
		t.Errorf("порции полдника: %s", got)
	}

	// Часть позже в тот же день вместо полдника: «готово к» снова ко времени ужина.
	if r := s.setParts(dinner.ID, beef, late.ID, wed.ID); r["_code"] != 200 {
		t.Fatalf("поздний ужин: %v", r)
	}
	s.wantDishes("полдник снова свой", snack.ID, "Рыба")
	if got := s.readyBy(dinner.ID); got != "<nil>" {
		t.Errorf("готово к после замены: %s", got)
	}
	// Время еды части поменяли руками — «готово к» за ним.
	s.db.Model(&models.ScheduleTask{}).Where("id = ?", late.ID).Update("time", "16:30")
	if got := s.readyBy(dinner.ID); got != "16:30" {
		t.Errorf("время части сменили: %s", got)
	}

	// Пусто — на один раз: обе части отменены.
	if r := s.setParts(dinner.ID, beef); r["_code"] != 200 {
		t.Fatalf("на один раз: %v", r)
	}
	if got := s.parts(dinner.ID); got != "" {
		t.Errorf("после отмены: %s", got)
	}
	s.wantDishes("среда своя", wed.ID, "Курица")
	if got := s.readyBy(dinner.ID); got != "<nil>" {
		t.Errorf("готово к после отмены: %s", got)
	}
}

// WP-05: часть «сразу» съели раньше, чем отметили готовку; потом отметили — готовка приготовлена.
func TestPartsSameDayEatenFirst(t *testing.T) {
	s := newTwice(t, "parts-eaten-first")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	dinner := s.mealAt(0, "Ужин", "18:30", beef, 2)
	snack := s.mealAt(0, "Полдник", "17:00", fish, 1)
	if r := s.setParts(dinner.ID, beef, snack.ID); r["_code"] != 200 {
		t.Fatalf("часть: %v", r)
	}
	s.complete(snack.ID, true)
	if got := s.parts(dinner.ID); !strings.HasPrefix(got, "cook now") {
		t.Errorf("съели часть: %s", got)
	}
	s.complete(dinner.ID, true)
	s.task(dinner.ID)
	var cook models.Cook
	s.db.Where("task_id = ?", dinner.ID).Order("id DESC").First(&cook)
	if cook.State != models.CookCooked || cook.CookedAt == nil {
		t.Errorf("готовка после отметки: %+v", cook)
	}
}

// kidRoutine — детская еда (for_kid) без своих дней: задачи ей ставит тест.
func (s *twice) kidMeal(day int, title, at string, recipe uint) models.ScheduleTask {
	s.t.Helper()
	r := models.Routine{OrganizationID: s.o.Org, Kind: models.RoutineFood, Title: title, ForKid: true, Active: false,
		AssignedToUserID: s.h.UserID, RepeatKind: "weekdays", Weekdays: "1"}
	if err := s.db.Create(&r).Error; err != nil {
		s.t.Fatal(err)
	}
	tk := s.mealAt(day, title, at, recipe, 0)
	s.db.Model(&models.ScheduleTask{}).Where("id = ?", tk.ID).Updates(map[string]any{"routine_id": r.ID, "servings_half": 1})
	return tk
}

// WP-07: детская часть до соли и из рецепта «малышу можно»; солёная — 400. H3 (ответ специалиста 10.12.2026): малышу
// и «сразу» в тот же день, и из холодильника на завтра, как взрослым; в морозилку — пока включены детские пакеты.
func TestPartsKid(t *testing.T) {
	s := newTwice(t, "parts-kid")
	curry := s.recipe("Карри", "Курица — 150 г\nСоль")
	ragu := s.recipe("Рагу", "Говядина — 200 г\nСоль")
	puree := s.recipe("Пюре", "Тыква — 100 г")
	s.db.Model(&models.Recipe{}).Where("id = ?", ragu).Update("kid_ok", true)
	mon := s.mealAt(0, "Ужин", "18:30", curry, 2)
	monKid := s.kidMeal(0, "Ужин малыша", "17:30", puree)
	tue := s.mealAt(1, "Ужин", "18:30", ragu, 2)
	tueKid := s.kidMeal(1, "Ужин малыша", "17:30", puree)
	wedKid := s.kidMeal(2, "Ужин малыша", "17:30", puree)
	thuKid := s.kidMeal(3, "Ужин малыша", "17:30", puree)

	// Карри не «малышу можно»: детская еда видна, но поставить нельзя.
	opts := objs(s.must("GET", fmt.Sprintf("/tasks/%d/batch-days?recipe_id=%d&same_day=1", mon.ID, curry), nil)["days"])
	kid, next := map[string]any{}, map[string]any{}
	for _, o := range opts {
		if o["task_id"] == float64(monKid.ID) {
			kid = o
		}
		if o["task_id"] == float64(tueKid.ID) {
			next = o
		}
	}
	if kid["kid"] != true || kid["salty"] != true || kid["place"] != "now" {
		t.Errorf("детский ужин в выборе: %v", kid)
	}
	if next["kid"] != true || next["salty"] != true || next["place"] != "fridge" {
		t.Errorf("детский ужин завтра в выборе: %v", next)
	}
	if r := s.setParts(mon.ID, curry, monKid.ID); r["_code"] != 400 || r["code"] != "salty" {
		t.Errorf("солёное малышу: %v", r)
	}
	if r := s.setParts(mon.ID, curry, tueKid.ID); r["_code"] != 400 || r["code"] != "salty" {
		t.Errorf("солёное малышу назавтра: %v", r)
	}
	s.wantDishes("детский ужин свой", monKid.ID, "Пюре")

	// Рагу «малышу можно»: часть «сразу» до соли, ½; всего 2½; готово к 17:30.
	if r := s.setParts(tue.ID, ragu, tueKid.ID); r["_code"] != 200 {
		t.Fatalf("малышу до соли: %v", r)
	}
	if got := s.parts(tue.ID); got != "cook now 0.5/2.5 до соли" {
		t.Errorf("готовка: %s", got)
	}
	if got := s.parts(tueKid.ID); got != "eat now 0.5/2.5 до соли" {
		t.Errorf("детский ужин: %s", got)
	}
	s.wantDishes("детский ужин", tueKid.ID, "Рагу")
	if got := s.readyBy(tue.ID); got != "17:30" {
		t.Errorf("готово к: %s", got)
	}
	// Отменили — у малыша снова своё.
	s.cancel(objs(s.task(tueKid.ID)["batches"])[0]["id"])
	s.wantDishes("детский ужин после отмены", tueKid.ID, "Пюре")
	if got := s.readyBy(tue.ID); got != "<nil>" {
		t.Errorf("готово к после отмены: %s", got)
	}

	// H3: детская часть до соли на завтра — из холодильника; на послезавтра — из морозилки, только если блюдо морозится.
	if r := s.setParts(tue.ID, ragu, thuKid.ID); r["code"] != "bad_day" {
		t.Errorf("малышу в морозилку блюдо, которое не морозят: %v", r)
	}
	s.db.Model(&models.Recipe{}).Where("id = ?", ragu).Update("freezer_ok", true)
	if r := s.setParts(tue.ID, ragu, wedKid.ID, thuKid.ID); r["_code"] != 200 {
		t.Fatalf("малышу на завтра и послезавтра: %v", r)
	}
	if got := s.parts(wedKid.ID); got != "eat fridge 0.5/3 до соли" {
		t.Errorf("детский ужин завтра: %s", got)
	}
	if got := s.parts(thuKid.ID); got != "eat freezer 0.5/3 до соли" {
		t.Errorf("детский ужин послезавтра: %s", got)
	}
	s.wantDishes("детский ужин завтра", wedKid.ID, "Рагу")
	s.setParts(tue.ID, ragu)
	// Детские пакеты выключены (откат): из морозилки малышу нельзя, из холодильника на завтра — можно.
	s.db.Model(&models.Organization{}).Where("id = ?", s.o.Org).Update("kid_stock_enabled", false)
	for _, o := range objs(s.must("GET", fmt.Sprintf("/tasks/%d/batch-days?recipe_id=%d&same_day=1", tue.ID, ragu), nil)["days"]) {
		if o["task_id"] == float64(thuKid.ID) {
			t.Errorf("детская еда из морозилки в выборе без детских пакетов: %v", o)
		}
	}
	if r := s.setParts(tue.ID, ragu, thuKid.ID); r["code"] != "bad_day" {
		t.Errorf("малышу из морозилки без детских пакетов: %v", r)
	}
	if r := s.setParts(tue.ID, ragu, wedKid.ID); r["_code"] != 200 {
		t.Errorf("малышу на завтра без детских пакетов: %v", r)
	}
}

// WP-07, PRD С3: детский ужин «часть другой еды» при заведении дня получает часть «сразу» из семейного ужина, если
// рецепт «малышу можно»; иначе у малыша своё блюдо. Отменённую часть заведение дня не возвращает.
func TestPartsFromMeal(t *testing.T) {
	s := newTwice(t, "parts-from-meal")
	main := s.dishType(s.o, "Второе")
	kidType := s.dishType(s.o, "Детское")
	ragu := uint(s.recipe2("Рагу", main))
	s.db.Model(&models.Recipe{}).Where("id = ?", ragu).Update("kid_ok", true)
	porridge := uint(s.recipe2("Каша", kidType))
	week := []int{1, 2, 3, 4, 5, 6, 7}
	dinner := s.routine(s.o, map[string]any{"kind": "food", "title": "Ужин", "repeat_kind": "weekdays", "weekdays": week,
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"18:30"}, "assigned_to_user_id": s.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": main, "servings": 2}}})
	s.routine(s.o, map[string]any{"kind": "food", "title": "Ужин малыша", "repeat_kind": "weekdays", "weekdays": week,
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"17:30"}, "assigned_to_user_id": s.h.UserID,
		"for_kid": true, "feed_mode": "from_meal", "feed_from_routine_id": dinner,
		"dishes": []map[string]any{{"dish_type_id": kidType}}})

	get := func(date, title string) models.ScheduleTask {
		t.Helper()
		var tk models.ScheduleTask
		if err := s.db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
			Where("schedule_tasks.organization_id = ? AND ds.date = ? AND schedule_tasks.title = ?", s.o.Org, mustDay(date), title).First(&tk).Error; err != nil {
			t.Fatalf("%s %s: %v", date, title, err)
		}
		return tk
	}
	tue, tueKid := get("2026-11-17", "Ужин"), get("2026-11-17", "Ужин малыша")
	s.wantDishes("детский ужин", tueKid.ID, "Рагу")
	if got := s.parts(tue.ID); got != "cook now 0.5/2.5 до соли" {
		t.Errorf("семейный ужин: %s", got)
	}
	if got := s.readyBy(tue.ID); got != "17:30" {
		t.Errorf("готово к: %s", got)
	}
	// Отменили часть — у малыша каша, и при следующем чтении дня часть не возвращается.
	s.cancel(objs(s.task(tueKid.ID)["batches"])[0]["id"])
	s.dayTasks(s.o, "2026-11-17")
	s.wantDishes("после отмены", tueKid.ID, "Каша")
	if got := s.parts(tueKid.ID); got != "" {
		t.Errorf("часть вернулась: %s", got)
	}

	// Рагу больше не «малышу можно»: новый день — у малыша своё.
	s.db.Model(&models.Recipe{}).Where("id = ?", ragu).Update("kid_ok", false)
	withNow(t, "2026-11-23T06:00:00Z") // через неделю: день заводится заново
	day := "2026-11-25"
	s.dayTasks(s.o, day)
	if got := s.dishes(get(day, "Ужин малыша").ID); got != "Каша" {
		t.Errorf("не «малышу можно»: %s", got)
	}
	if got := s.parts(get(day, "Ужин").ID); got != "" {
		t.Errorf("не «малышу можно», части: %s", got)
	}
	_ = porridge
}

// WP-05, H1: еда того же дня, время которой уже прошло, в шторке не предлагается, и поставить на неё часть нельзя.
func TestPartsSameDayPassed(t *testing.T) {
	s := newTwice(t, "parts-passed")
	withNow(t, "2026-11-16T12:00:00Z") // 12:00 и позже по часам дома
	beef := s.recipe("Говядина", "Говядина — 200 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	dinner := s.mealAt(0, "Ужин", "18:30", beef, 2)
	lunch := s.mealAt(0, "Обед", "12:00", fish, 1)
	snack := s.mealAt(0, "Полдник", "17:00", fish, 1)
	got := []string{}
	for _, d := range objs(s.must("GET", fmt.Sprintf("/tasks/%d/batch-days?recipe_id=%d&same_day=1", dinner.ID, beef), nil)["days"]) {
		got = append(got, fmt.Sprint(d["time"], " ", d["place"]))
	}
	if strings.Join(got, "; ") != "17:00 now" {
		t.Errorf("прошедший обед в шторке: %v", got)
	}
	if r := s.setParts(dinner.ID, beef, lunch.ID); r["code"] != "bad_day" {
		t.Errorf("часть на прошедший обед: %v", r)
	}
	if r := s.setParts(dinner.ID, beef, snack.ID); r["_code"] != 200 {
		t.Errorf("часть на полдник: %v", r)
	}
}
