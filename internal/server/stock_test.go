package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/models"
)

// Запас и пакеты (задача 06 автоплана; PRD H2–H5, 6.6, 10 «Запас»; кейсы WP-08, 09, 12, 13).
// Дом как у «на два раза»: сегодня понедельник 16 ноября 2026, 09:00 в Никосии; помощник отдыхает в воскресенье.

func (s *twice) pack(a acct, body map[string]any) map[string]any {
	s.t.Helper()
	return s.api(a, "POST", "/stock", body)
}

func (s *twice) addPack(recipe uint, place string, extra map[string]any) uint {
	s.t.Helper()
	b := map[string]any{"recipe_id": recipe, "servings_half": 2, "place": place}
	for k, v := range extra {
		b[k] = v
	}
	m := s.pack(s.o, b)
	if m["_code"] != 201 {
		s.t.Fatalf("пакет %v: %v", b, m)
	}
	return uint(m["id"].(float64))
}

func (s *twice) stock() []map[string]any {
	s.t.Helper()
	return objs(s.must("GET", "/stock", nil)["packs"])
}

func (s *twice) packByID(id uint) map[string]any {
	s.t.Helper()
	for _, p := range s.stock() {
		if p["id"] == float64(id) {
			return p
		}
	}
	return nil
}

func (s *twice) put(a acct, pack, task uint, replace uint) map[string]any {
	s.t.Helper()
	return s.api(a, "PUT", fmt.Sprintf("/stock/%d/meal", pack), map[string]any{"task_id": task, "replace_recipe_id": replace})
}

// freezable — «можно заморозить» у рецептов: без него морозилка закрыта (ответ Тани, 10.12.2026).
func (s *twice) freezable(ids ...uint) {
	s.t.Helper()
	s.db.Model(&models.Recipe{}).Where("id IN ?", ids).Update("freezer_ok", true)
}

func orEmpty(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func stockCode(m map[string]any) string { return fmt.Sprint(m["_code"], " ", m["code"]) }

// packState — состояние пакета в базе (закрытые на экране «Запас» не видны).
func (s *twice) packState(id uint) models.Batch {
	var b models.Batch
	s.db.First(&b, id)
	return b
}

// WP-08 (H2), WP-12: сроки пакета, «в еду целиком», просроченный не ставится, удаление рецепта пакет не удаляет.
func TestStockPacks(t *testing.T) {
	s := newTwice(t, "stock")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	s.freezable(beef, fish)
	tue := s.meal(1, "Ужин", fish, 2)
	wed := s.meal(2, "Ужин", fish, 2)
	thu := s.meal(3, "Ужин", fish, 2)

	// Холодильник — только до завтра (H2): дальше — 400, в морозилку. Морозилка — по сроку рецепта (3 месяца).
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"place": "fridge", "best_before": "2026-11-18"}, "400 fridge_too_long"},
		{map[string]any{"place": "freezer", "best_before": "2027-06-01"}, "400 freezer_too_long"},
		{map[string]any{"place": "freezer", "best_before": "2026-11-15"}, "400 expired"},
		{map[string]any{"place": "shelf"}, "400 bad_place"},
		{map[string]any{"place": "fridge", "servings_half": 0}, "400 bad_servings"},
	} {
		b := map[string]any{"recipe_id": beef, "servings_half": 2}
		for k, v := range c.body {
			b[k] = v
		}
		if got := stockCode(s.pack(s.o, b)); got != c.want {
			t.Errorf("%v: %s, ждали %s", c.body, got, c.want)
		}
	}
	fridge := s.addPack(beef, "fridge", nil)
	frozen := s.addPack(beef, "freezer", map[string]any{"before_salt": true, "label": "Говядина малышу"})
	if p := s.packByID(fridge); p["best_before"] != "2026-11-17" || p["place"] != "fridge" || p["made"] != "2026-11-16" || p["state"] != "in_stock" {
		t.Errorf("холодильник: %v", p)
	}
	if p := s.packByID(frozen); p["best_before"] != "2027-02-16" || p["label"] != "Говядина малышу" || p["before_salt"] != true || p["manual"] != true {
		t.Errorf("морозилка: %v", p)
	}

	// Пакет в еду вторника вместо рыбы: блюдо готовое, покупать для него нечего (WP-12).
	if r := s.put(s.o, frozen, tue.ID, fish); r["_code"] != 200 {
		t.Fatalf("в еду: %v", r)
	}
	s.wantDishes("вторник", tue.ID, "Говядина")
	if b := s.batch(tue.ID); b["role"] != "eat" || b["pack"] != true || b["best_before"] != "2027-02-16" || b["eat_servings"] != 1.0 {
		t.Errorf("вторник: %v", b)
	}
	if p := s.packByID(frozen); p["eat_task_id"] != float64(tue.ID) || p["eat_date"] != "2026-11-17" || p["state"] != "cooked" {
		t.Errorf("пакет во вторнике: %v", p)
	}
	s.collect(s.o, 5)
	if got := sortedList(s.list(s.o)); strings.Contains(got, "Говядина") || got != sortedList("Рыба 400 г") {
		t.Errorf("покупки: %s", got)
	}
	// Целиком и один раз: второй раз — 400 (H5); пакет из холодильника на четверг — срок вышел (H5).
	if got := stockCode(s.put(s.o, frozen, wed.ID, fish)); got != "400 pack_taken" {
		t.Errorf("второй раз: %s", got)
	}
	if got := stockCode(s.put(s.o, fridge, thu.ID, fish)); got != "400 expired" {
		t.Errorf("просроченный: %s", got)
	}
	meals := objs(s.must("GET", fmt.Sprintf("/stock/%d/meals", fridge), nil)["meals"])
	got := []string{}
	for _, m := range meals {
		got = append(got, fmt.Sprint(m["date"], " ", orEmpty(m["replaces"]), " ", orEmpty(m["blocked"])))
	}
	// Во вторнике говядина уже готовая; в среду и четверг пакет из холодильника не доживёт.
	if strings.Join(got, "; ") != "2026-11-17  is_ready; 2026-11-18  expired; 2026-11-19  expired" {
		t.Errorf("куда можно: %v", got)
	}
	if ps := objs(s.must("GET", fmt.Sprintf("/tasks/%d/packs", tue.ID), nil)["packs"]); len(ps) != 1 || ps[0]["id"] != float64(fridge) {
		t.Errorf("из запаса во вторник: %v", ps)
	}
	if ps := objs(s.must("GET", fmt.Sprintf("/tasks/%d/packs", wed.ID), nil)["packs"]); len(ps) != 0 {
		t.Errorf("из запаса в среду: %v", ps)
	}

	// «Отменить» в еде — пакет снова в запасе, в еде снова прежнее блюдо.
	s.cancel(s.batch(tue.ID)["id"])
	s.wantDishes("вторник после отмены", tue.ID, "Рыба")
	if p := s.packByID(frozen); p["state"] != "in_stock" || p["eat_task_id"] != nil {
		t.Errorf("вернулся: %v", p)
	}
	// Еду убрали целиком — пакет тоже возвращается (сверка), а не пропадает.
	s.must("PUT", fmt.Sprintf("/stock/%d/meal", frozen), map[string]any{"task_id": wed.ID})
	s.db.Exec("DELETE FROM meal_recipes WHERE schedule_task_id = ?", wed.ID)
	s.db.Exec("DELETE FROM task_dishes WHERE task_id = ?", wed.ID)
	s.db.Exec("DELETE FROM schedule_tasks WHERE id = ?", wed.ID)
	if p := s.packByID(frozen); p["state"] != "in_stock" {
		t.Errorf("еду убрали: %v", p)
	}

	// Удалили рецепт (WP-12): пакеты остаются с названием, в еду их больше не поставить; съесть или выбросить — можно.
	s.must("PUT", fmt.Sprintf("/stock/%d/meal", frozen), map[string]any{"task_id": tue.ID})
	s.admin("DELETE", fmt.Sprintf("/recipes/%d", beef), nil, 200)
	s.wantDishes("вторник без рецепта", tue.ID, "Рыба")
	if p := s.packByID(frozen); p == nil || p["label"] != "Говядина малышу" || p["recipe_gone"] != true || p["state"] != "in_stock" {
		t.Errorf("рецепт удалили: %v", p)
	}
	if got := stockCode(s.put(s.o, frozen, thu.ID, fish)); got != "400 recipe_gone" {
		t.Errorf("без рецепта в еду: %s", got)
	}
	if r := s.api(s.o, "POST", fmt.Sprintf("/stock/%d/close", frozen), map[string]any{"state": "eaten"}); r["state"] != "eaten" {
		t.Errorf("съели: %v", r)
	}
	// Просроченный — только «Выбросили» (ревью безопасности: «Съели» у просроченного — неправда в истории).
	withNow(t, "2026-11-20T10:00:00Z")
	if got := stockCode(s.api(s.o, "POST", fmt.Sprintf("/stock/%d/close", fridge), map[string]any{"state": "eaten"})); got != "400 expired" {
		t.Errorf("съели просроченный: %s", got)
	}
	if r := s.api(s.o, "POST", fmt.Sprintf("/stock/%d/close", fridge), map[string]any{"state": "discarded"}); r["state"] != "discarded" {
		t.Errorf("выбросили: %v", r)
	}
	if got := stockCode(s.api(s.o, "POST", fmt.Sprintf("/stock/%d/close", fridge), map[string]any{"state": "eaten"})); got != "400 pack_taken" {
		t.Errorf("закрыть дважды: %s", got)
	}
	if got := stockCode(s.api(s.o, "POST", fmt.Sprintf("/stock/%d/close", fridge), map[string]any{"state": "cooked"})); got != "400 bad_state" {
		t.Errorf("непонятное состояние: %s", got)
	}
	if len(s.stock()) != 0 || s.packState(frozen).State != models.BatchEaten || s.packState(fridge).State != models.BatchDiscarded {
		t.Errorf("запас после: %v", s.stock())
	}
}

// Пакет в еде: еду отметили — съеден; отметку сняли — снова лежит в этой еде.
func TestStockPackEaten(t *testing.T) {
	s := newTwice(t, "stockeat")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	s.freezable(beef, fish)
	mon := s.meal(0, "Ужин", fish, 2)
	p := s.addPack(beef, "fridge", nil)
	s.must("PUT", fmt.Sprintf("/stock/%d/meal", p), map[string]any{"task_id": mon.ID, "replace_recipe_id": fish})
	s.complete(mon.ID, true)
	if st := s.packState(p).State; st != models.BatchDone || s.packByID(p) != nil {
		t.Errorf("съели в еде: %s", st)
	}
	s.complete(mon.ID, false)
	if st := s.packState(p).State; st != models.BatchCooked {
		t.Errorf("отметку сняли: %s", st)
	}
}

// WP-08 (H3, H4; ответ специалиста 10.12.2026), флаг kid_stock_enabled (по умолчанию включён, выключатель на случай
// отката): детской еде — только «до соли»; из холодильника — до завтра, как взрослым; размороженный — за 24 часа;
// из морозилки — если «Достать» ещё успевает. Флаг выключен — пакеты детской еде не ставятся.
func TestStockKid(t *testing.T) {
	s := newTwice(t, "stockkid")
	lunch := s.dishType(s.o, "Обед")
	meat := uint(s.recipeOfType("Тефтели", "Фарш — 100 г", uint(lunch)))
	soup := uint(s.recipeOfType("Суп", "Овощи — 100 г", uint(lunch)))
	s.freezable(meat, soup)
	s.routine(s.o, map[string]any{"kind": "food", "title": "Обед малыша", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
		"time_mode": "exact", "times": []string{"11:30"}, "assigned_to_user_id": s.h.UserID, "for_kid": true,
		"dishes": []map[string]any{{"dish_type_id": lunch}}})
	kidOn := func(d string) uint {
		tk := findTask(s.dayTasks(s.o, d), "Обед малыша")
		if tk == nil {
			t.Fatalf("нет детского обеда %s", d)
		}
		return uint(tk["id"].(float64))
	}
	today, tue := kidOn("2026-11-16"), kidOn("2026-11-17")
	salty := s.addPack(meat, "freezer", nil)
	kid := s.addPack(meat, "freezer", map[string]any{"before_salt": true})
	cold := s.addPack(meat, "fridge", map[string]any{"before_salt": true})

	if st := s.must("GET", "/stock", nil); st["kid_stock_enabled"] != true {
		t.Errorf("флаг по умолчанию: %v", st["kid_stock_enabled"])
	}
	// Выключает и включает тот, кто ведёт дом (выключатель на случай отката).
	flag := func(a acct, on bool) *httptest.ResponseRecorder {
		return s.do(req{method: "PUT", path: fmt.Sprintf("/orgs/%d/settings", s.o.Org), token: a.Token, org: s.o.Org,
			body: map[string]any{"kid_stock_enabled": on}})
	}
	if w := flag(s.h, false); w.Code != 403 {
		t.Errorf("флаг помощником: %d", w.Code)
	}
	if m := s.json(flag(s.o, false)); m["kid_stock_enabled"] != false {
		t.Fatalf("флаг выкл: %v", m)
	}
	if got := stockCode(s.put(s.o, kid, tue, 0)); got != "400 kid_stock_off" {
		t.Errorf("без флага: %s", got)
	}
	if m := s.json(flag(s.o, true)); m["kid_stock_enabled"] != true {
		t.Fatalf("флаг: %v", m)
	}
	for _, c := range []struct {
		pack, task uint
		want       string
	}{
		{salty, tue, "400 salted"},                 // H4
		{cold, kidOn("2026-11-18"), "400 expired"}, // H3: из холодильника малышу — до завтра, как взрослым
		{kid, today, "400 thaw_late"},              // из морозилки в тот же день — не разморозить
	} {
		if got := stockCode(s.put(s.o, c.pack, c.task, 0)); got != c.want {
			t.Errorf("пакет %d в еду %d: %s, ждали %s", c.pack, c.task, got, c.want)
		}
	}
	// «Достать» накануне в 12:00 уже прошло (вечер понедельника) — к обеду вторника в 11:30 не разморозится.
	late := s.addPack(meat, "freezer", map[string]any{"before_salt": true})
	withNow(t, "2026-11-16T19:00:00Z")
	if got := stockCode(s.put(s.o, late, tue, 0)); got != "400 thaw_late" {
		t.Errorf("малышу после «Достать»: %s", got)
	}
	withNow(t, "2026-11-16T07:00:00Z")
	if r := s.put(s.o, kid, tue, 0); r["_code"] != 200 {
		t.Fatalf("малышу из морозилки: %v", r)
	}
	if got := s.dishes(tue); got != "Тефтели" {
		t.Errorf("детский обед: %s", got)
	}
	_ = soup
	// «Достать» — сегодня в 12:00 (обед до 12:00). Отметили — пакет в холодильнике, съесть за 24 часа.
	var th models.ScheduleTask
	s.db.Where("thaw_batch_id = ?", kid).First(&th)
	if th.ID == 0 || th.Time != "12:00" {
		t.Fatalf("достать: %+v", th)
	}
	withNow(t, "2026-11-16T10:00:00Z") // достали в 12:00 по Никосии
	s.complete(th.ID, true)
	p := s.packByID(kid)
	if p["place"] != "fridge" || p["thawed_at"] == nil || p["best_before"] != "2026-11-17" || p["eat_task_id"] != float64(tue) {
		t.Errorf("достали: %v", p)
	}
	// Вернули в запас — дальше завтрашнего дня его уже никуда не поставить (24 часа после «Достать»).
	s.cancel(s.batch(tue)["id"])
	if got := stockCode(s.put(s.o, kid, kidOn("2026-11-18"), 0)); got != "400 expired" {
		t.Errorf("размороженный послезавтра: %s", got)
	}
	if r := s.put(s.o, kid, tue, 0); r["_code"] != 200 {
		t.Errorf("размороженный малышу на завтра: %v", r)
	}
	// H3 (ответ специалиста): пакет «до соли» в холодильнике со вчерашней готовки — малышу на завтра можно.
	s.cancel(s.batch(tue)["id"])
	if r := s.put(s.o, cold, tue, 0); r["_code"] != 200 {
		t.Errorf("из холодильника малышу на завтра: %v", r)
	}
}

// WP-08: детские порции в морозилке — до 3 месяцев, даже если рецепт держится дольше; меньше у рецепта — меньше
// (ответ специалиста 10.12.2026). Взрослым — срок рецепта.
func TestStockKidFreezer3Months(t *testing.T) {
	s := newTwice(t, "stockkid3m")
	long := s.recipe("Тефтели", "Фарш — 100 г")
	short := s.recipe("Рыбные котлеты", "Рыба — 100 г")
	s.freezable(long, short)
	s.db.Model(&models.Recipe{}).Where("id = ?", long).Update("freezer_months", 6)
	s.db.Model(&models.Recipe{}).Where("id = ?", short).Update("freezer_months", 2)
	for _, c := range []struct {
		recipe uint
		kid    bool
		want   string
	}{
		{long, true, "2027-02-16"},  // 3 месяца, а не 6
		{long, false, "2027-05-16"}, // взрослым — срок рецепта
		{short, true, "2027-01-16"}, // у рецепта меньше — меньше
	} {
		id := s.addPack(c.recipe, "freezer", map[string]any{"before_salt": c.kid})
		if got := s.packByID(id)["best_before"]; got != c.want {
			t.Errorf("рецепт %d, малышу %v: до %v, ждали %s", c.recipe, c.kid, got, c.want)
		}
	}
	if got := stockCode(s.pack(s.o, map[string]any{"recipe_id": long, "servings_half": 1, "place": "freezer", "before_salt": true,
		"best_before": "2027-03-16"})); got != "400 freezer_too_long" {
		t.Errorf("малышу дольше 3 месяцев: %s", got)
	}
}

// WP-09: «Достать из морозилки» — еда до 12:00 (12:00 тоже) — накануне в 12:00, позже — накануне в 20:00;
// у того, кто делает еду, вечером выходной — тому, кому передаёт календарь (тот, кто ведёт дом).
func TestStockThawTime(t *testing.T) {
	s := newTwice(t, "stockthaw")
	s.expect("выходной в среду", s.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", s.o.Org, s.h.UserID),
		token: s.o.Token, org: s.o.Org, body: map[string]any{"holiday_country": "-", "days_off": []int{3, 7}}}), 200)
	beef := s.recipe("Говядина", "Говядина — 200 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	s.freezable(beef, fish)
	at := func(day int, tm string) uint {
		m := s.meal(day, "Еда "+tm, fish, 2)
		s.db.Model(&models.ScheduleTask{}).Where("id = ?", m.ID).Updates(map[string]any{"time": tm, "assigned_to_user_id": s.h.UserID})
		return m.ID
	}
	thawOf := func(meal uint) models.ScheduleTask {
		p := s.addPack(beef, "freezer", nil)
		s.must("PUT", fmt.Sprintf("/stock/%d/meal", p), map[string]any{"task_id": meal})
		var th models.ScheduleTask
		s.db.Where("thaw_batch_id = ?", p).First(&th)
		return th
	}
	date := func(tk models.ScheduleTask) string {
		var d string
		s.db.Raw("SELECT to_char(date, 'YYYY-MM-DD') FROM daily_schedules WHERE id = ?", tk.ScheduleID).Scan(&d)
		return d
	}
	for _, c := range []struct {
		day      int
		meal, at string
		eve      string
		toHelper bool
	}{
		{2, "11:30", "12:00", "2026-11-17", true},
		{2, "12:00", "12:00", "2026-11-17", true}, // 12:00 ровно — «до»
		{2, "12:30", "20:00", "2026-11-17", true},
		{3, "18:30", "20:00", "2026-11-18", false}, // в среду у помощника выходной
	} {
		th := thawOf(at(c.day, c.meal))
		who := th.AssignedToUserID != nil && *th.AssignedToUserID == s.h.UserID
		if th.Time != c.at || date(th) != c.eve || who != c.toHelper {
			t.Errorf("еда %s: достать %s %s помощнику %v, ждали %s %s %v", c.meal, date(th), th.Time, who, c.eve, c.at, c.toHelper)
		}
		if !c.toHelper && (th.AssignedToUserID == nil || *th.AssignedToUserID != s.o.UserID) {
			t.Errorf("выходной: достаёт %v, ждали владелицу %d", th.AssignedToUserID, s.o.UserID)
		}
	}
	// Время еды поменяли — «Достать» переезжает.
	meal := at(4, "19:00")
	th := thawOf(meal)
	s.db.Model(&models.ScheduleTask{}).Where("id = ?", meal).Update("time", "08:00")
	s.task(meal)
	s.db.First(&th, th.ID)
	if th.Time != "12:00" {
		t.Errorf("еду перенесли на утро: достать в %s", th.Time)
	}
}

// «Как кормим: из запаса» (feed_mode = stock): при заведении дня блюдо получает самый старый подходящий пакет;
// детской еде — только «до соли» и только с флагом; пакетов нет — готовят, как обычно.
func TestStockFeedMode(t *testing.T) {
	s := newTwice(t, "stockfeed")
	lunch := s.dishType(s.o, "Обед")
	meat := uint(s.recipeOfType("Тефтели", "Фарш — 100 г", uint(lunch)))
	soup := uint(s.recipeOfType("Суп", "Овощи — 100 г", uint(lunch)))
	s.freezable(meat, soup)
	_ = soup
	late := s.addPack(meat, "freezer", nil)
	early := s.addPack(meat, "freezer", map[string]any{"best_before": "2027-01-10"})
	salted := s.addPack(meat, "freezer", nil)
	s.routine(s.o, map[string]any{"kind": "food", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{2, 3, 4, 5},
		"time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": s.h.UserID, "feed_mode": "stock",
		"dishes": []map[string]any{{"dish_type_id": lunch, "servings_half": 4}}})
	mealOn := func(d, title string) map[string]any {
		tk := findTask(s.dayTasks(s.o, d), title)
		if tk == nil {
			t.Fatalf("нет «%s» %s", title, d)
		}
		return tk
	}
	packIn := func(tk map[string]any) float64 {
		for _, b := range objs(tk["batches"]) {
			if b["pack"] == true {
				return b["id"].(float64)
			}
		}
		return 0
	}
	if got := []float64{packIn(mealOn("2026-11-17", "Обед")), packIn(mealOn("2026-11-18", "Обед")), packIn(mealOn("2026-11-19", "Обед"))}; fmt.Sprint(got) != fmt.Sprint([]float64{float64(early), float64(late), float64(salted)}) {
		t.Errorf("пакеты по дням: %v, ждали %d, %d, %d", got, early, late, salted)
	}
	if fri := mealOn("2026-11-20", "Обед"); packIn(fri) != 0 || len(objs(fri["recipes"])) != 1 {
		t.Errorf("пакетов не осталось — готовим: %v", fri["recipes"])
	}

	// Детский обед: без флага — готовим; с флагом — только «до соли», не в тот же день.
	kid := s.addPack(meat, "freezer", map[string]any{"before_salt": true})
	kidBody := map[string]any{"kind": "food", "title": "Обед малыша", "repeat_kind": "weekdays", "weekdays": []int{1, 2},
		"time_mode": "exact", "times": []string{"11:30"}, "assigned_to_user_id": s.h.UserID, "for_kid": true, "feed_mode": "stock",
		"dishes": []map[string]any{{"dish_type_id": lunch}}}
	s.db.Model(&models.Organization{}).Where("id = ?", s.o.Org).Update("kid_stock_enabled", false)
	off := s.routine(s.o, kidBody)
	if packIn(mealOn("2026-11-17", "Обед малыша")) != 0 {
		t.Errorf("без флага пакет малышу")
	}
	s.admin("DELETE", fmt.Sprintf("/routines/%.0f", off), nil, 200)
	s.db.Model(&models.Organization{}).Where("id = ?", s.o.Org).Update("kid_stock_enabled", true)
	kidBody["title"] = "Обед дочки"
	s.routine(s.o, kidBody)
	if packIn(mealOn("2026-11-16", "Обед дочки")) != 0 || packIn(mealOn("2026-11-17", "Обед дочки")) != float64(kid) {
		t.Errorf("с флагом: сегодня %v, завтра %v (ждали %d)", packIn(mealOn("2026-11-16", "Обед дочки")), packIn(mealOn("2026-11-17", "Обед дочки")), kid)
	}
}

// WP-13: роли по таблице PRD 3 — помощник видит запас, кладёт пакет, «Съели / Выбросили», но в еду не ставит;
// модератор ставит; чужой дом пакетов не видит.
func TestStockRoles(t *testing.T) {
	s := newTwice(t, "stockroles")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	s.freezable(beef, fish)
	tue := s.meal(1, "Ужин", fish, 2)
	if r := s.api(s.h, "GET", "/stock", nil); r["_code"] != 200 {
		t.Errorf("помощник видит: %v", r)
	}
	r := s.pack(s.h, map[string]any{"recipe_id": beef, "servings_half": 1, "place": "freezer"})
	if r["_code"] != 201 {
		t.Fatalf("помощник кладёт: %v", r)
	}
	id := uint(r["id"].(float64))
	for _, x := range []map[string]any{
		s.api(s.h, "GET", fmt.Sprintf("/stock/%d/meals", id), nil),
		s.put(s.h, id, tue.ID, 0),
		s.api(s.h, "GET", fmt.Sprintf("/tasks/%d/packs", tue.ID), nil),
	} {
		if x["_code"] != 403 {
			t.Errorf("помощник в еду: %v", x)
		}
	}
	if x := s.put(s.m, id, tue.ID, 0); x["_code"] != 200 {
		t.Errorf("модератор в еду: %v", x)
	}
	// Чужой дом: со своим домом в заголовке пакет не найти.
	other := s.owner("stockroles-other")
	for _, x := range []map[string]any{
		s.api(other, "POST", fmt.Sprintf("/stock/%d/close", id), map[string]any{"state": "eaten"}),
		s.api(other, "PUT", fmt.Sprintf("/stock/%d/meal", id), map[string]any{"task_id": tue.ID}),
		s.api(other, "GET", fmt.Sprintf("/stock/%d/meals", id), nil),
	} {
		if x["_code"] != 404 {
			t.Errorf("чужой дом: %v", x)
		}
	}
	if len(objs(s.api(other, "GET", "/stock", nil)["packs"])) != 0 {
		t.Errorf("чужой дом видит запас")
	}
	// Пакет уже в еде: «Съели» / «Выбросили» меняют блюдо дня — только тем, кто меняет меню (ревью безопасности).
	if r := s.api(s.h, "POST", fmt.Sprintf("/stock/%d/close", id), map[string]any{"state": "eaten"}); r["_code"] != 403 {
		t.Errorf("помощник закрывает пакет из еды: %v", r)
	}
	s.wantDishes("вторник после отказа помощнику", tue.ID, "Говядина, Рыба")
	if r := s.api(s.m, "POST", fmt.Sprintf("/stock/%d/close", id), map[string]any{"state": "eaten"}); r["state"] != "eaten" {
		t.Errorf("модератор: съели: %v", r)
	}
	s.wantDishes("вторник после «Съели»", tue.ID, "Рыба")
	// Пакет в запасе помощник закрывает сам.
	r = s.pack(s.h, map[string]any{"recipe_id": fish, "servings_half": 1, "place": "freezer"})
	id2 := uint(r["id"].(float64))
	if r := s.api(s.h, "POST", fmt.Sprintf("/stock/%d/close", id2), map[string]any{"state": "discarded"}); r["state"] != "discarded" {
		t.Errorf("помощник: выбросили: %v", r)
	}
	if r := s.api(s.h, "POST", fmt.Sprintf("/stock/%d/close", id2), map[string]any{"state": "eaten"}); r["_code"] != 400 {
		t.Errorf("закрыть второй раз: %v", r)
	}
}

// Доработка 06: морозилка — только рецептам «можно заморозить»; пакет без рецепта (покупное) — в любое место.
func TestStockFreezerOK(t *testing.T) {
	s := newTwice(t, "stockfreeze")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	if got := stockCode(s.pack(s.o, map[string]any{"recipe_id": beef, "servings_half": 2, "place": "freezer"})); got != "400 freezer_not_ok" {
		t.Errorf("морозилка без «можно заморозить»: %s", got)
	}
	s.addPack(beef, "fridge", nil)
	s.freezable(beef)
	s.addPack(beef, "freezer", nil)
	if got := stockCode(s.pack(s.o, map[string]any{"label": "Пельмени", "servings_half": 2, "place": "freezer"})); got != "201 <nil>" {
		t.Errorf("покупное в морозилку: %s", got)
	}
}

// Доработка 06: пакет «просто с названием» (покупное, без рецепта) — в запасе, в еде отдельным блюдом, обратно в запас.
func TestStockNamedPack(t *testing.T) {
	s := newTwice(t, "stocknamed")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	tue := s.meal(1, "Ужин", fish, 2)
	wed := s.meal(2, "Ужин", fish, 2)
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"servings_half": 2, "place": "freezer"}, "400 bad_input"},
		{map[string]any{"label": "   ", "servings_half": 2, "place": "freezer"}, "400 bad_input"},
		{map[string]any{"label": "Пюре", "servings_half": 2, "place": "fridge", "best_before": "2026-11-15"}, "400 expired"},
	} {
		if got := stockCode(s.pack(s.o, c.body)); got != c.want {
			t.Errorf("%v: %s, ждали %s", c.body, got, c.want)
		}
	}
	puree := s.addPack(0, "freezer", map[string]any{"label": " Пюре тыквенное ", "before_salt": true})
	if p := s.packByID(puree); p["label"] != "Пюре тыквенное" || p["recipe_id"] != 0.0 || p["recipe_gone"] != nil || p["best_before"] != "2027-02-16" {
		t.Errorf("пакет без рецепта: %v", p)
	}
	// «В еду…» вместо рыбы: рыбы в еде нет, пакет — блюдо без рецепта на её месте.
	if r := s.put(s.o, puree, tue.ID, fish); r["_code"] != 200 {
		t.Fatalf("в еду: %v", r)
	}
	s.wantDishes("вторник", tue.ID, "")
	if b := s.batch(tue.ID); b["label"] != "Пюре тыквенное" || b["pack"] != true || b["recipe_id"] != 0.0 {
		t.Errorf("пакет во вторнике: %v", b)
	}
	if ds := objs(s.task(tue.ID)["dishes"]); len(ds) != 1 || ds[0]["batch_id"] != float64(puree) || ds[0]["recipe_id"] != nil {
		t.Errorf("блюда вторника: %v", ds)
	}
	var th models.ScheduleTask
	if s.db.Where("thaw_batch_id = ?", puree).First(&th).Error != nil || !strings.Contains(th.Description, "Пюре тыквенное") {
		t.Errorf("«Достать» для пакета без рецепта: %+v", th)
	}
	s.collect(s.o, 5)
	if got := sortedList(s.list(s.o)); got != sortedList("Рыба 200 г") {
		t.Errorf("покупки: %s", got)
	}
	// Сверка не принимает блюдо без рецепта за убранное.
	batches.SyncNow(s.db, s.o.Org)
	if p := s.packByID(puree); p["state"] != "cooked" || p["eat_task_id"] != float64(tue.ID) {
		t.Errorf("после сверки: %v", p)
	}
	// Второй пакет в ту же еду встаёт рядом, а не на место пакета без рецепта.
	beef := s.recipe("Говядина", "Говядина — 200 г")
	stew := s.addPack(beef, "fridge", nil)
	if r := s.put(s.o, stew, tue.ID, 0); r["_code"] != 200 {
		t.Fatalf("второй пакет: %v", r)
	}
	s.wantDishes("вторник с двумя пакетами", tue.ID, "Говядина")
	if p := s.packByID(puree); p["eat_task_id"] != float64(tue.ID) {
		t.Errorf("пакет без рецепта после второго: %v", p)
	}
	s.must("POST", fmt.Sprintf("/stock/%d/close", stew), map[string]any{"state": "eaten"})
	// «Вернуть в запас»: во вторнике снова рыба.
	var pureeBatch any
	for _, b := range objs(s.task(tue.ID)["batches"]) {
		if b["id"] == float64(puree) {
			pureeBatch = b["id"]
		}
	}
	s.cancel(pureeBatch)
	s.wantDishes("вторник после возврата", tue.ID, "Рыба")
	if p := s.packByID(puree); p["state"] != "in_stock" || p["eat_task_id"] != nil {
		t.Errorf("пакет после возврата: %v", p)
	}
	// Без замены — добавится к рыбе; еду отметили — съеден, сняли отметку — снова в еде.
	if r := s.put(s.o, puree, wed.ID, 0); r["_code"] != 200 {
		t.Fatalf("в среду: %v", r)
	}
	s.wantDishes("среда", wed.ID, "Рыба")
	if ps := objs(s.must("GET", fmt.Sprintf("/tasks/%d/packs", tue.ID), nil)["packs"]); len(ps) != 0 {
		t.Errorf("«Из запаса» во вторнике: %v", ps)
	}
	s.complete(wed.ID, true)
	if st := s.packState(puree).State; st != models.BatchDone {
		t.Errorf("съели в среду: %s", st)
	}
	s.complete(wed.ID, false)
	if st := s.packState(puree).State; st != models.BatchCooked {
		t.Errorf("отметку сняли: %s", st)
	}
	s.cancel(s.batch(wed.ID)["id"])
	s.wantDishes("среда после возврата", wed.ID, "Рыба")
	if ds := objs(s.task(wed.ID)["dishes"]); len(ds) != 0 {
		t.Errorf("блюда среды после возврата: %v", ds)
	}
}

// Задача 15: покупной пакет («просто с названием») — срок «Годен до» с упаковки. «Холодильник — только до завтра» и
// срок морозилки для него не действуют; без срока — как раньше. Пакету рецепта правила хранения те же.
func TestStockBoughtBestBefore(t *testing.T) {
	s := newTwice(t, "stockbought")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	s.freezable(beef)
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"label": "Сырники", "place": "fridge", "best_before": "2026-11-15"}, "400 expired"},
		{map[string]any{"label": "Сырники", "place": "fridge", "best_before": "2029-11-17"}, "400 bad_date"},
		{map[string]any{"recipe_id": beef, "place": "fridge", "best_before": "2026-11-18"}, "400 fridge_too_long"},
		{map[string]any{"recipe_id": beef, "place": "freezer", "best_before": "2027-06-01"}, "400 freezer_too_long"},
	} {
		c.body["servings_half"] = 2
		if got := stockCode(s.pack(s.o, c.body)); got != c.want {
			t.Errorf("%v: %s, ждали %s", c.body, got, c.want)
		}
	}
	fridge := s.addPack(0, "fridge", map[string]any{"label": "Сырники", "best_before": "2026-11-21"})
	freezer := s.addPack(0, "freezer", map[string]any{"label": "Пельмени", "best_before": "2027-09-30"})
	today := s.addPack(0, "fridge", map[string]any{"label": "Йогурт", "best_before": "2026-11-16"})
	plain := s.addPack(0, "fridge", map[string]any{"label": "Котлеты"})
	for id, want := range map[uint]string{fridge: "2026-11-21", freezer: "2027-09-30", today: "2026-11-16", plain: "2026-11-17"} {
		if p := s.packByID(id); p["best_before"] != want || p["expired"] != false {
			t.Errorf("пакет %d: %v, ждали «съесть до» %s", id, p, want)
		}
	}
	// В еду через три дня — можно: срок с упаковки, а не «до завтра».
	fri := s.meal(4, "Ужин", beef, 2)
	if r := s.put(s.o, fridge, fri.ID, beef); r["_code"] != 200 {
		t.Errorf("покупное из холодильника в еду через три дня: %v", r)
	}
	if r := s.put(s.o, plain, fri.ID, 0); stockCode(r) != "400 expired" {
		t.Errorf("покупное без срока — до завтра: %v", r)
	}
	// ANL: stock_pack_added — покупное или нет и введён ли срок, без названий.
	var props []string
	s.db.Model(&models.AppEvent{}).Where("name = ? AND organization_id = ?", "stock_pack_added", s.o.Org).Order("id").Pluck("props", &props)
	var got []string
	for _, p := range props {
		var m map[string]any
		_ = json.Unmarshal([]byte(p), &m)
		got = append(got, fmt.Sprint(m["place"], " bought=", m["bought"], " dated=", m["dated"]))
	}
	if want := "fridge bought=true dated=true; freezer bought=true dated=true; fridge bought=true dated=true; fridge bought=true dated=false"; strings.Join(got, "; ") != want {
		t.Errorf("stock_pack_added: %s, ждали %s", strings.Join(got, "; "), want)
	}
}
