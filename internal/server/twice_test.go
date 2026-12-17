package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// На два раза (helper/docs/work/meal-prep/step-1-twice.md, кейсы TWICE-*).

type twice struct {
	*shop
}

// newTwice — дом, где сегодня понедельник 16 ноября 2026, 09:00 в Никосии; помощник отдыхает только в воскресенье.
func newTwice(t *testing.T, tag string) *twice {
	s := &twice{newShop(t, tag)}
	s.expect("без праздников", s.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", s.o.Org, s.h.UserID),
		token: s.o.Token, org: s.o.Org, body: map[string]any{"holiday_country": "-", "days_off": []int{7}}}), 200)
	withNow(t, "2026-11-16T07:00:00Z")
	return s
}

func (s *twice) api(a acct, method, path string, body any) map[string]any {
	s.t.Helper()
	w := s.do(req{method: method, path: "/admin/api" + path, token: a.Token, org: a.Org, body: body})
	m := s.json(w)
	if m == nil {
		m = map[string]any{}
	}
	m["_code"] = w.Code
	return m
}

func (s *twice) must(method, path string, body any) map[string]any {
	s.t.Helper()
	m := s.api(s.o, method, path, body)
	if m["_code"] != 200 {
		s.t.Fatalf("%s %s: %v", method, path, m)
	}
	return m
}

func (s *twice) set(cook, recipe, eat uint) map[string]any {
	s.t.Helper()
	return s.must("PUT", fmt.Sprintf("/tasks/%d/batch", cook), map[string]any{"recipe_id": recipe, "eat_task_id": eat})
}

func (s *twice) task(id uint) map[string]any {
	s.t.Helper()
	return s.must("GET", fmt.Sprintf("/tasks/%d", id), nil)
}

func (s *twice) dishes(id uint) string {
	s.t.Helper()
	out := []string{}
	for _, r := range objs(s.task(id)["recipes"]) {
		out = append(out, fmt.Sprint(r["name"]))
	}
	return sorted(out)
}

func sorted(l []string) string {
	for i := range l {
		for j := i + 1; j < len(l); j++ {
			if l[j] < l[i] {
				l[i], l[j] = l[j], l[i]
			}
		}
	}
	return strings.Join(l, ", ")
}

// batch — единственная партия в задаче.
func (s *twice) batch(id uint) map[string]any {
	s.t.Helper()
	list := objs(s.task(id)["batches"])
	if len(list) == 0 {
		return nil
	}
	if len(list) > 1 {
		s.t.Fatalf("партий больше одной: %v", list)
	}
	return list[0]
}

// want2 — «всего = сразу + второй раз, состояние».
func (s *twice) want2(name string, id uint, want string) {
	s.t.Helper()
	got := "нет"
	if b := s.batch(id); b != nil {
		got = fmt.Sprint(b["total"], "=", b["cook_servings"], "+", b["eat_servings"], " ", b["state"])
	}
	if got != want {
		s.t.Errorf("%s: партия %q, ждали %q", name, got, want)
	}
}

func (s *twice) wantDishes(name string, id uint, want string) {
	s.t.Helper()
	if got := s.dishes(id); got != want {
		s.t.Errorf("%s: блюда %q, ждали %q", name, got, want)
	}
}

func (s *twice) complete(id uint, done bool) {
	s.t.Helper()
	act := "complete"
	if !done {
		act = "uncomplete"
	}
	// Будущее не отметить (task_in_future): отмечают в сам день — на это время и переводим часы.
	var day time.Time
	s.db.Raw("SELECT ds.date FROM schedule_tasks t JOIN daily_schedules ds ON ds.id = t.schedule_id WHERE t.id = ?", id).Scan(&day)
	if old := clock.Now; day.After(clock.Day(old())) {
		clock.Now = func() time.Time { return day.Add(7 * time.Hour) }
		defer func() { clock.Now = old }()
	}
	s.expect(act, s.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%d/%s", id, act), token: s.h.Token, org: s.h.Org}), 200)
}

func (s *twice) cancel(batch any) {
	s.t.Helper()
	s.must("DELETE", fmt.Sprintf("/batches/%.0f", batch), nil)
}

func (s *twice) servings(id uint, n int) {
	s.t.Helper()
	s.must("PUT", fmt.Sprintf("/tasks/%d/servings", id), map[string]any{"servings": n})
}

func (s *twice) swap(id, from, to uint) {
	s.t.Helper()
	s.must("POST", fmt.Sprintf("/tasks/%d/swap", id), map[string]any{"from_recipe_id": from, "to_recipe_id": to})
}

// TWICE-01, 02, 03, 04: выбор дня, порции, покупки, смена дня, отмена, права.
func TestTwiceBasics(t *testing.T) {
	s := newTwice(t, "basics")
	beef := s.recipe("Говядина", "Говядина — 200 г\nСоль")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	chicken := s.recipe("Курица", "Курица — 150 г\nСоль")
	soup := s.recipe("Суп", "Овощи — 50 г")
	mon := s.meal(0, "Ужин", beef, 2)
	tue := s.meal(1, "Ужин", fish, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	fri := s.meal(4, "Ужин", soup, 3)
	far := s.meal(7, "Ужин", soup, 2)
	s.collect(s.o, 5)
	base := "Говядина 400 г; Курица 300 г; Рыба 200 г; Овощи 150 г"
	list := func() string { return sortedList(s.list(s.o)) }
	base = sortedList(base)
	if list() != base {
		t.Fatalf("до: %s", list())
	}
	pantry := fmt.Sprint(s.ok(s.o, "GET", "", nil, 200)["pantry"])

	days := s.must("GET", fmt.Sprintf("/tasks/%d/batch-days?recipe_id=%d", mon.ID, beef), nil)
	got := []string{}
	for _, d := range objs(days["days"]) {
		got = append(got, fmt.Sprint(d["date"], " ", d["place"], " ", d["replaces"], " ", d["servings"]))
	}
	if strings.Join(got, "; ") != "2026-11-17 fridge Рыба 2; 2026-11-18 freezer Курица 2; 2026-11-20 freezer Суп 3" || days["servings"] != 2.0 {
		t.Errorf("дни: %v", days)
	}
	// Помощник видит, но не меняет; модератор меняет.
	path := fmt.Sprintf("/tasks/%d/batch", mon.ID)
	for _, r := range []map[string]any{
		s.api(s.h, "GET", path+"-days?recipe_id=1", nil),
		s.api(s.h, "PUT", path, map[string]any{"recipe_id": beef, "eat_task_id": wed.ID}),
		s.api(s.h, "DELETE", "/batches/1", nil),
	} {
		if r["_code"] != 403 {
			t.Errorf("помощник: %v", r)
		}
	}
	if r := s.api(s.m, "PUT", path, map[string]any{"recipe_id": beef, "eat_task_id": wed.ID}); r["_code"] != 200 {
		t.Fatalf("модератор: %v", r)
	}
	s.want2("понедельник", mon.ID, "4=2+2 planned")
	s.want2("среда", wed.ID, "4=2+2 planned")
	s.wantDishes("среда", wed.ID, "Говядина")
	if b := s.batch(wed.ID); b["role"] != "eat" || b["place"] != "freezer" || b["cook_date"] != "2026-11-16" || b["eat_date"] != "2026-11-18" {
		t.Errorf("среда: %v", b)
	}
	// Сам список не докупает (SHOP-48): курица среды ушла, вторая говядина ждёт «Взять из меню».
	if got := list(); got != sortedList("Говядина 400 г; Рыба 200 г; Овощи 150 г") {
		t.Errorf("до кнопки: %s", got)
	}
	s.collect(s.o, 5)
	doubled := sortedList("Говядина 800 г; Рыба 200 г; Овощи 150 г")
	if list() != doubled {
		t.Errorf("покупки на два раза: %s", list())
	}
	// Видит помощник.
	found := false
	for _, x := range s.dayTasks(s.h, "2026-11-18") {
		found = found || (x["id"] == float64(wed.ID) && len(objs(x["batches"])) == 1)
	}
	if !found {
		t.Error("помощник не видит «готовое»")
	}
	// Повтор ничего не меняет; на занятое готовым место второе блюдо не встаёт.
	s.set(mon.ID, beef, wed.ID)
	if r := s.api(s.o, "GET", fmt.Sprintf("/tasks/%d/batch-days?recipe_id=%d", tue.ID, fish), nil); len(objs(r["days"])) != 1 {
		t.Errorf("среда занята готовым: %v", r)
	}
	if r := s.api(s.o, "PUT", fmt.Sprintf("/tasks/%d/batch", tue.ID), map[string]any{"recipe_id": fish, "eat_task_id": wed.ID}); r["code"] != "bad_day" {
		t.Errorf("на готовое: %v", r)
	}
	if r := s.api(s.o, "PUT", fmt.Sprintf("/tasks/%d/batch", wed.ID), map[string]any{"recipe_id": beef, "eat_task_id": fri.ID}); r["code"] != "is_ready" {
		t.Errorf("готовое на два раза: %v", r)
	}
	for _, bad := range []uint{mon.ID, far.ID, 999999999} {
		if r := s.api(s.o, "PUT", path, map[string]any{"recipe_id": beef, "eat_task_id": bad}); r["code"] != "bad_day" {
			t.Errorf("еда %d: %v", bad, r)
		}
	}
	s.want2("ошибка ничего не меняет", mon.ID, "4=2+2 planned")
	if r := s.api(s.o, "PUT", path, map[string]any{"recipe_id": fish, "eat_task_id": wed.ID}); r["code"] != "not_in_meal" {
		t.Errorf("нет в еде: %v", r)
	}

	// Порции до готовки: пересчитали.
	s.servings(wed.ID, 3)
	s.want2("среда ×3", mon.ID, "5=2+3 planned")
	s.servings(mon.ID, 1)
	s.want2("понедельник ×1", mon.ID, "4=1+3 planned")
	s.collect(s.o, 5)
	if it := s.item("Говядина"); it["quantity"] != "800 г" {
		t.Errorf("говядина на 4 порции: %v", it["quantity"])
	}
	s.servings(mon.ID, 2)
	s.servings(wed.ID, 2)

	// Другой день: среда возвращает своё, пятница — готовое из морозилки.
	s.set(mon.ID, beef, fri.ID)
	s.wantDishes("среда снова своя", wed.ID, "Курица")
	s.wantDishes("пятница", fri.ID, "Говядина")
	s.want2("пятница", fri.ID, "5=2+3 planned")
	if b := s.batch(fri.ID); b["place"] != "freezer" {
		t.Errorf("пятница: %v", b)
	}
	s.collect(s.o, 5)
	if got := list(); got != sortedList("Говядина 1 кг; Курица 300 г; Рыба 200 г") {
		t.Errorf("покупки: %s", got)
	}
	// Отмена.
	s.cancel(s.batch(fri.ID)["id"])
	s.want2("отменили", mon.ID, "нет")
	s.wantDishes("пятница снова своя", fri.ID, "Суп")
	s.collect(s.o, 5)
	if list() != base || fmt.Sprint(s.ok(s.o, "GET", "", nil, 200)["pantry"]) != pantry {
		t.Errorf("после отмены: %s", list())
	}
	if r := s.api(s.o, "DELETE", "/batches/999999999", nil); r["_code"] != 404 {
		t.Errorf("чужая партия: %v", r)
	}
}

func sortedList(s string) string { return sorted(strings.Split(s, "; ")) }

// TWICE-02: готовое в дне, который соберут в покупки потом; вернули прежнее — продукты дописываются по «Взять из меню».
func TestTwiceCollectLater(t *testing.T) {
	s := newTwice(t, "later")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	chicken := s.recipe("Курица", "Курица — 150 г\nСоль")
	mon := s.meal(0, "Ужин", beef, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	s.set(mon.ID, beef, wed.ID)
	s.collect(s.o, 3)
	s.want("собрали с готовым", "Говядина 800 г")
	if p := fmt.Sprint(s.ok(s.o, "GET", "", nil, 200)["pantry"]); p != "[]" {
		t.Errorf("у готового ничего не проверяем: %s", p)
	}
	s.cancel(s.batch(mon.ID)["id"])
	s.collect(s.o, 3)
	if got := sortedList(s.list(s.o)); got != sortedList("Говядина 400 г; Курица 300 г") {
		t.Errorf("после отмены: %s", got)
	}
	// То же блюдо стоит в среду и само: готовое на его месте, продукты второго раза уходят в первый.
	s.swap(wed.ID, chicken, beef)
	s.collect(s.o, 3)
	s.want("говядина два дня", "Говядина 800 г")
	s.set(mon.ID, beef, wed.ID)
	s.collect(s.o, 3)
	s.want("всё в первый день", "Говядина 800 г")
	s.want2("среда", wed.ID, "4=2+2 planned")
	s.cancel(s.batch(mon.ID)["id"])
	s.wantDishes("среда", wed.ID, "Говядина")
	s.collect(s.o, 3)
	s.want("снова по отдельности", "Говядина 800 г")
}

// TWICE-05: отменили или заменили первое — второй день возвращает прежнее; заменили второе — первое на свои порции.
func TestTwiceSwapAndRemove(t *testing.T) {
	s := newTwice(t, "swap")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.meal(0, "Ужин", beef, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	s.collect(s.o, 3)

	s.set(mon.ID, beef, wed.ID)
	s.swap(mon.ID, beef, fish)
	s.wantDishes("заменили первое", wed.ID, "Курица")
	s.want2("заменили первое", wed.ID, "нет")
	s.collect(s.o, 3)
	if got := sortedList(s.list(s.o)); got != sortedList("Рыба 200 г; Курица 300 г") {
		t.Errorf("заменили первое: %s", got)
	}
	s.must("POST", fmt.Sprintf("/tasks/%d/swap/undo", mon.ID), map[string]any{"recipe_id": fish})

	s.set(mon.ID, beef, wed.ID)
	s.swap(wed.ID, beef, fish)
	s.wantDishes("заменили второе", wed.ID, "Рыба")
	s.want2("заменили второе", mon.ID, "нет")
	if sw := objs(s.task(wed.ID)["swaps"]); len(sw) != 1 || sw[0]["original_name"] != "Курица" {
		t.Errorf("исходное блюдо среды: %v", sw)
	}
	s.collect(s.o, 3)
	s.want("заменили второе", sortedItems(s, "Говядина 400 г; Рыба 200 г"))
	s.must("POST", fmt.Sprintf("/tasks/%d/swap/undo", wed.ID), map[string]any{"recipe_id": fish})
	s.wantDishes("вернули", wed.ID, "Курица")

	// Замена, поверх которой встало готовое: «Вернуть» не добавляет второе блюдо; отменили готовое — замена на месте.
	s.swap(wed.ID, chicken, fish)
	s.set(mon.ID, beef, wed.ID)
	if r := s.api(s.o, "POST", fmt.Sprintf("/tasks/%d/swap/undo", wed.ID), map[string]any{"recipe_id": fish}); r["_code"] != 404 || r["code"] != "no_swap" {
		t.Errorf("вернуть под готовым: %v", r)
	}
	s.wantDishes("под готовым", wed.ID, "Говядина")
	s.want2("партия держится", wed.ID, "4=2+2 planned")
	s.cancel(s.batch(wed.ID)["id"])
	s.wantDishes("замена на месте", wed.ID, "Рыба")
	s.must("POST", fmt.Sprintf("/tasks/%d/swap/undo", wed.ID), map[string]any{"recipe_id": fish})
	s.wantDishes("вернули исходное", wed.ID, "Курица")

	// Заменили второе на то, что там и стояло.
	s.set(mon.ID, beef, wed.ID)
	s.swap(wed.ID, beef, chicken)
	s.wantDishes("вернулось прежнее", wed.ID, "Курица")
	if sw := objs(s.task(wed.ID)["swaps"]); len(sw) != 0 {
		t.Errorf("лишняя замена: %v", sw)
	}

	// Первое убрали из еды (правка задачи), потом удалили рецепт прежнего блюда.
	s.set(mon.ID, beef, wed.ID)
	s.must("PUT", fmt.Sprintf("/tasks/%d", mon.ID), map[string]any{"title": "Ужин", "time": "13:00", "recipe_ids": []uint{fish}})
	s.wantDishes("первое убрали", wed.ID, "Курица")
	s.must("PUT", fmt.Sprintf("/tasks/%d", mon.ID), map[string]any{"title": "Ужин", "time": "13:00", "recipe_ids": []uint{beef}})
	s.set(mon.ID, beef, wed.ID)
	s.must("DELETE", fmt.Sprintf("/recipes/%d", chicken), nil)
	s.cancel(s.batch(mon.ID)["id"])
	s.wantDishes("возвращать нечего", wed.ID, "")
	// Удалили само блюдо.
	thu := s.meal(3, "Ужин", fish, 2)
	s.set(mon.ID, beef, thu.ID)
	s.must("DELETE", fmt.Sprintf("/recipes/%d", beef), nil)
	s.wantDishes("удалили блюдо", thu.ID, "Рыба")

	// Вместо блюда, которое само готовили на два раза: его вторая часть тоже возвращается.
	beef = s.recipe("Говядина 2", "Говядина — 200 г")
	chicken = s.recipe("Курица 2", "Курица — 150 г")
	a, b, c := s.meal(1, "Обед", beef, 2), s.meal(2, "Обед", fish, 2), s.meal(3, "Обед", chicken, 2)
	s.set(b.ID, fish, c.ID)
	s.wantDishes("рыба на четверг", c.ID, "Рыба")
	s.set(a.ID, beef, b.ID)
	s.wantDishes("говядина на среду", b.ID, "Говядина 2")
	s.wantDishes("четверг снова свой", c.ID, "Курица 2")
}

func mustDay(s string) time.Time {
	d, _ := time.Parse("2006-01-02", s)
	return d
}

func sortedItems(s *twice, want string) string {
	if sortedList(s.list(s.o)) == sortedList(want) {
		return s.list(s.o)
	}
	return want
}

// TWICE-04, 06: отметили готовку — дальше меняется только, сколько разогреть; отмена не трогает первое.
func TestTwiceCooked(t *testing.T) {
	s := newTwice(t, "cooked")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	mon := s.meal(0, "Ужин", beef, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	s.collect(s.o, 3)
	s.set(mon.ID, beef, wed.ID)

	s.complete(mon.ID, true)
	s.want2("готово", wed.ID, "4=2+2 cooked")
	s.complete(mon.ID, false)
	s.want2("отметили по ошибке", wed.ID, "4=2+2 planned")
	s.complete(mon.ID, true)
	before := s.list(s.o)
	s.servings(wed.ID, 5)
	s.want2("греем на пятерых", wed.ID, "4=2+2 cooked")
	if tk := s.task(wed.ID); tk["servings"] != 5.0 {
		t.Errorf("порции среды: %v", tk["servings"])
	}
	if s.list(s.o) != before {
		t.Errorf("покупки после готовки: %s", s.list(s.o))
	}
	if r := s.api(s.o, "PUT", fmt.Sprintf("/tasks/%d/batch", mon.ID), map[string]any{"recipe_id": beef, "eat_task_id": wed.ID}); r["code"] != "completed" {
		t.Errorf("меняем после готовки: %v", r)
	}
	// Съели, сняли отметку.
	s.complete(wed.ID, true)
	s.want2("съели", wed.ID, "4=2+2 done")
	if r := s.api(s.o, "DELETE", fmt.Sprintf("/batches/%.0f", s.batch(wed.ID)["id"]), nil); r["_code"] != 404 {
		t.Errorf("отмена съеденного: %v", r)
	}
	s.complete(wed.ID, false)
	s.want2("не съели", wed.ID, "4=2+2 cooked")
	// Первое убрали после готовки — еда уже лежит.
	s.must("PUT", fmt.Sprintf("/tasks/%d", mon.ID), map[string]any{"title": "Ужин", "time": "13:00", "recipe_ids": []uint{fish}})
	s.wantDishes("лежит готовое", wed.ID, "Говядина")
	s.cancel(s.batch(wed.ID)["id"])
	s.wantDishes("отменили второе", wed.ID, "Курица")
	s.collect(s.o, 3)
	if it := s.item("Курица"); it == nil || it["quantity"] != "750 г" {
		t.Errorf("продукты прежнего на 5 порций: %v", it)
	}
}

// TWICE-07: готовку не отметили — во второй день «приготовили?»; «Нет» возвращает блюдо и продукты, «Да» — греем.
func TestTwiceNotCooked(t *testing.T) {
	s := newTwice(t, "ask")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.meal(0, "Ужин", beef, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	thu := s.meal(3, "Ужин", chicken, 2)
	s.collect(s.o, 4)
	s.set(mon.ID, beef, wed.ID)
	answer := func(a acct, cooked any) map[string]any {
		t.Helper()
		return s.api(a, "POST", fmt.Sprintf("/batches/%.0f/answer", s.batch(wed.ID)["id"]), map[string]any{"cooked": cooked})
	}
	assign := func(to *uint) {
		t.Helper()
		if err := s.db.Model(&models.ScheduleTask{}).Where("id = ?", wed.ID).Update("assigned_to_user_id", to).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Помощник отвечает, только когда настал второй день: раньше «нет» было бы отменой.
	withNow(t, "2026-11-17T07:00:00Z")
	for _, cooked := range []bool{true, false} {
		if r := answer(s.h, cooked); r["_code"] != 400 || r["code"] != "not_yet" {
			t.Errorf("помощник накануне: %v", r)
		}
	}
	withNow(t, "2026-11-18T07:00:00Z") // среда
	s.want2("среда", wed.ID, "4=2+2 planned")
	if r := answer(s.o, nil); r["_code"] != 400 {
		t.Errorf("пустой ответ: %v", r)
	}
	// Еда не его: 404; отмечена: 400; партия на месте.
	assign(&s.o.UserID)
	if r := answer(s.h, false); r["_code"] != 404 {
		t.Errorf("помощник о чужой еде: %v", r)
	}
	assign(&s.h.UserID)
	s.db.Model(&models.ScheduleTask{}).Where("id = ?", wed.ID).Update("completed", true)
	if r := s.api(s.h, "POST", fmt.Sprintf("/batches/%.0f/answer", s.batch(wed.ID)["id"]), map[string]any{"cooked": false}); r["_code"] != 400 || r["code"] != "completed" {
		t.Errorf("помощник о съеденном: %v", r)
	}
	s.db.Model(&models.ScheduleTask{}).Where("id = ?", wed.ID).Update("completed", false)
	s.want2("партия на месте", wed.ID, "4=2+2 planned")
	if r := answer(s.h, false); r["_code"] != 200 {
		t.Fatalf("помощник: не готовили: %v", r)
	}
	s.wantDishes("вернулось", wed.ID, "Курица")
	s.collect(s.o, 4)
	if it := s.item("Курица"); it == nil || it["quantity"] != "600 г" {
		t.Errorf("продукты вернулись: %v", it)
	}
	// «Да»: партия готова, хоть задачу понедельника и не отметили.
	s.set(wed.ID, chicken, thu.ID)
	if r := s.api(s.m, "POST", fmt.Sprintf("/batches/%.0f/answer", s.batch(thu.ID)["id"]), map[string]any{"cooked": true}); r["_code"] != 200 {
		t.Fatalf("приготовили: %v", r)
	}
	s.want2("приготовили", thu.ID, "4=2+2 cooked")
	for _, want := range []int{200, 400} {
		if r := s.api(s.o, "POST", fmt.Sprintf("/batches/%.0f/answer", s.batch(thu.ID)["id"]), map[string]any{"cooked": want == 200}); r["_code"] != want {
			t.Errorf("повторный ответ: %v", r)
		}
	}
	// Прошло — больше не активна, но в прошлом дне видно, что было готовое.
	withNow(t, "2026-11-21T07:00:00Z")
	s.must("GET", fmt.Sprintf("/tasks/%d", thu.ID), nil)
	s.want2("прошло", thu.ID, "4=2+2 done")
}

// TWICE-08: морозилка — накануне в 20:00 «Достать из морозилки» тому, кто делает еду; у него выходной — кто поставил.
func TestTwiceThaw(t *testing.T) {
	s := newTwice(t, "thaw")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	soup := s.recipe("Суп", "Овощи — 50 г")
	mon := s.meal(0, "Ужин", beef, 2)
	fri := s.meal(4, "Ужин", soup, 2)
	sun := s.meal(6, "Ужин", soup, 2)
	s.db.Model(&models.ScheduleTask{}).Where("id IN ?", []uint{mon.ID, fri.ID, sun.ID}).Update("assigned_to_user_id", s.h.UserID)
	thaw := func(date string) map[string]any {
		for _, x := range s.dayTasks(s.o, date) {
			if x["thaw_batch_id"] != nil {
				return x
			}
		}
		return nil
	}
	s.set(mon.ID, beef, fri.ID)
	tk := thaw("2026-11-19")
	if tk == nil || tk["time"] != "20:00" || tk["title"] != "Достать заготовку" || tk["assigned_to_user_id"] != float64(s.h.UserID) ||
		tk["description"] != "«Говядина» на завтра, 2 порции. Переложите в холодильник, размораживать на столе нельзя. Съесть в течение суток." {
		t.Fatalf("достать: %v", tk)
	}
	if th, _ := tk["thaw"].(map[string]any); th["recipe"] != "Говядина" || th["servings"] != 2.0 || th["eat_meal"] != "Ужин" || th["eat_date"] != "2026-11-20" ||
		th["eat_time"] != "13:00" || th["eat_by"] != "2026-11-20T20:00" {
		t.Errorf("достать: %v", tk["thaw"])
	}
	// CR-07 (PL-B14): задача со старым названием получает новое при сверке; своё название человека не трогаем.
	s.db.Model(&models.ScheduleTask{}).Where("id = ?", uint(tk["id"].(float64))).Update("title", "Достать из морозилки")
	s.servings(fri.ID, 5)
	if tk = thaw("2026-11-19"); tk["title"] != "Достать заготовку" {
		t.Errorf("старое название: %v", tk["title"])
	}
	if tk = thaw("2026-11-19"); tk["description"] != "«Говядина» на завтра, 5 порций. Переложите в холодильник, размораживать на столе нельзя. Съесть в течение суток." {
		t.Errorf("порции: %v", tk["description"])
	}
	// Еду отдали другому — напоминание тоже ему; поменяли руками — не трогаем.
	s.db.Model(&models.ScheduleTask{}).Where("id = ?", fri.ID).Update("assigned_to_user_id", s.m.UserID)
	if tk = thaw("2026-11-19"); tk["assigned_to_user_id"] != float64(s.m.UserID) {
		t.Errorf("еду отдали: %v", tk["assigned_to_user_id"])
	}
	s.db.Model(&models.ScheduleTask{}).Where("id = ?", uint(tk["id"].(float64))).Update("assigned_to_user_id", s.o.UserID)
	if tk = thaw("2026-11-19"); tk["assigned_to_user_id"] != float64(s.o.UserID) {
		t.Errorf("поменяли руками: %v", tk["assigned_to_user_id"])
	}
	// Удалили руками — не возвращается.
	s.must("DELETE", fmt.Sprintf("/custom-tasks/%.0f", tk["id"]), nil)
	if thaw("2026-11-19") != nil {
		t.Error("удалённое вернулось")
	}
	// Вечером накануне у помощника выходной (воскресенье): достаёт тот, кто оставил вторую часть.
	mon2 := s.meal(7, "Ужин", soup, 2)
	s.db.Model(&models.ScheduleTask{}).Where("id = ?", mon2.ID).Update("assigned_to_user_id", s.h.UserID)
	withNow(t, "2026-11-17T07:00:00Z")
	tue := s.meal(0, "Обед", beef, 2)
	s.set(tue.ID, beef, mon2.ID)
	tk = thaw("2026-11-22")
	if tk == nil || tk["assigned_to_user_id"] != float64(s.o.UserID) {
		t.Fatalf("выходной: %v", tk)
	}
	// Послезавтра — морозилка, напоминание завтра; на завтра — холодильник, напоминания нет.
	thu := s.meal(2, "Обед", soup, 2)
	s.set(tue.ID, beef, thu.ID)
	if thaw("2026-11-22") != nil || thaw("2026-11-18") == nil || s.batch(thu.ID)["place"] != "freezer" {
		t.Errorf("послезавтра: %v, %v", s.batch(thu.ID), thaw("2026-11-18"))
	}
	wed := s.meal(1, "Обед", soup, 2)
	s.set(tue.ID, beef, wed.ID)
	if thaw("2026-11-18") != nil || s.batch(wed.ID)["place"] != "fridge" {
		t.Errorf("завтра: %v, %v", s.batch(wed.ID), thaw("2026-11-18"))
	}
	// Отменили — напоминание ушло.
	s.set(tue.ID, beef, sun.ID)
	if thaw("2026-11-21") == nil {
		t.Error("нет напоминания в субботу")
	}
	s.cancel(s.batch(tue.ID)["id"])
	if thaw("2026-11-21") != nil {
		t.Error("отменили, а напоминание осталось")
	}
}

// TWICE-09: еда «Распорядка» — место по номеру блюда, круг рецептов, правка и удаление регулярной задачи.
func TestTwiceRoutine(t *testing.T) {
	e := newTwice(t, "routine")
	main := e.dishType(e.o, "Второе")
	side := e.dishType(e.o, "Гарнир")
	for _, n := range []string{"Мясо 1", "Мясо 2", "Мясо 3"} {
		e.recipe2(n, main)
	}
	for _, n := range []string{"Гарнир 1", "Гарнир 2"} {
		e.recipe2(n, side)
	}
	dinner := map[string]any{"kind": "food", "title": "Ужин", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"19:00"}, "assigned_to_user_id": e.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": main, "servings": 2}, {"dish_type_id": side, "servings": 3}}}
	rid := e.routine(e.o, dinner)
	lunch := map[string]any{"kind": "food", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": e.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": main, "servings": 2}}}
	e.routine(e.o, lunch)
	get := func(date, title string) models.ScheduleTask {
		t.Helper()
		e.dayTasks(e.o, date)
		var tk models.ScheduleTask
		if err := e.db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").Preload("Recipes").
			Where("schedule_tasks.organization_id = ? AND ds.date = ? AND schedule_tasks.title = ?", e.o.Org, mustDay(date), title).First(&tk).Error; err != nil {
			t.Fatalf("%s %s: %v", date, title, err)
		}
		return tk
	}
	row := func(task uint, pos int) models.TaskDish {
		var d models.TaskDish
		e.db.Where("task_id = ? AND position = ?", task, pos).First(&d)
		return d
	}
	mon, wed, wedLunch := get("2026-11-16", "Ужин"), get("2026-11-18", "Ужин"), get("2026-11-18", "Обед")
	meat, garnish := *row(mon.ID, 1).RecipeID, *row(mon.ID, 2).RecipeID
	was := *row(wed.ID, 2).RecipeID
	// Второе блюдо встаёт вторым, порции — гарнира.
	e.set(mon.ID, garnish, wed.ID)
	d := row(wed.ID, 2)
	if d.RecipeID == nil || *d.RecipeID != garnish || d.BatchID == nil {
		t.Errorf("гарнир среды: %+v", d)
	}
	e.want2("гарнир", mon.ID, "6=3+3 planned")
	// Оба блюда на один день — можно: у каждого своё место.
	e.set(mon.ID, meat, wed.ID)
	if list := objs(e.task(wed.ID)["batches"]); len(list) != 2 {
		t.Errorf("оба блюда: %v", list)
	}
	if tk := e.task(wed.ID); tk["description"] != nil && strings.Contains(fmt.Sprint(tk["description"]), " · ") {
		for _, r := range objs(tk["recipes"]) {
			if !strings.Contains(fmt.Sprint(tk["description"]), fmt.Sprint(r["name"])) {
				t.Errorf("описание из названий блюд отстало: %v", tk["description"])
			}
		}
	}
	// Круг рецептов: готовое среды считается приготовленным.
	var n int64
	e.db.Model(&models.TaskDish{}).Where("task_id = ? AND recipe_id = ?", wed.ID, meat).Count(&n)
	if n != 1 {
		t.Error("круг рецептов не видит готовое")
	}
	// Гарнира в обеде нет: добавляется вторым номером и уходит при отмене.
	thuLunch := get("2026-11-19", "Обед")
	tue := get("2026-11-17", "Ужин")
	g2 := *row(tue.ID, 2).RecipeID
	e.set(tue.ID, g2, thuLunch.ID)
	if d := row(thuLunch.ID, 2); d.RecipeID == nil || *d.RecipeID != g2 {
		t.Errorf("добавился: %+v", d)
	}
	for _, b := range objs(e.task(thuLunch.ID)["batches"]) {
		e.cancel(b["id"])
	}
	e.db.Model(&models.TaskDish{}).Where("task_id = ?", thuLunch.ID).Count(&n)
	if n != 1 || len(get("2026-11-19", "Обед").Recipes) != 1 {
		t.Errorf("после отмены осталось блюд: %d", n)
	}
	// Правка «Распорядка» без смены времени день с партией не трогает.
	dinner["title"] = "Ужин"
	dinner["description"] = "Тише"
	e.must("PUT", fmt.Sprintf("/routines/%.0f", rid), dinner)
	if len(objs(e.task(wed.ID)["batches"])) != 2 || len(objs(e.task(mon.ID)["batches"])) != 2 {
		t.Error("правка стёрла партии")
	}
	cnt := func(date string) int {
		n := 0
		for _, x := range e.dayTasks(e.o, date) {
			if x["title"] == "Ужин" {
				n++
			}
		}
		return n
	}
	if cnt("2026-11-16") != 1 || cnt("2026-11-18") != 1 {
		t.Error("ужин задвоился")
	}
	// Обед на ту же среду из обеда понедельника: другая регулярная задача.
	monLunch := get("2026-11-16", "Обед")
	e.set(monLunch.ID, monLunch.Recipes[0].ID, wedLunch.ID)
	// Отменили еду понедельника — среда возвращает своё.
	e.must("DELETE", fmt.Sprintf("/custom-tasks/%d", mon.ID), nil)
	if d := row(wed.ID, 2); d.RecipeID == nil || *d.RecipeID != was || d.BatchID != nil {
		t.Errorf("среда после отмены первого: %+v, было %d", d, was)
	}
	// Сменили время ужина (второй админ): партия не отменяется молча (PRD автоплана 6.6) — ужины с партией переехали на
	// новое время, ужин один, «Достать» на месте; владелице уведомление.
	tue = get("2026-11-17", "Ужин")
	fri := get("2026-11-20", "Ужин")
	e.set(tue.ID, *row(tue.ID, 1).RecipeID, fri.ID)
	dinner["times"] = []string{"20:30"}
	admin := e.member(e.o, "admin", "routine-admin")
	if r := e.api(admin, "PUT", fmt.Sprintf("/routines/%.0f", rid), dinner); r["_code"] != 200 {
		t.Fatalf("смена времени: %v", r)
	}
	if cnt("2026-11-17") != 1 || cnt("2026-11-20") != 1 || get("2026-11-20", "Ужин").Time != "20:30" || get("2026-11-17", "Ужин").Time != "20:30" {
		t.Error("смена времени: ужин")
	}
	e.db.Model(&models.Batch{}).Where("eat_task_id = ? AND state <> ?", fri.ID, models.BatchCancelled).Count(&n)
	if n != 1 {
		t.Error("смена времени отменила партию")
	}
	thaw := false
	for _, x := range e.dayTasks(e.o, "2026-11-19") {
		thaw = thaw || x["thaw_batch_id"] != nil
	}
	if !thaw {
		t.Error("«Достать из морозилки» пропало")
	}
	var note models.Notification
	if err := e.db.Where("user_id = ? AND kind = ?", e.o.UserID, "meal_time_kept").First(&note).Error; err != nil {
		t.Errorf("владелице не сказали: %v", err)
	} else if !strings.Contains(note.Params, "20:30") {
		t.Errorf("уведомление: %s", note.Params)
	}
	// Пауза убирает и дни с партиями.
	tue, fri = get("2026-11-17", "Ужин"), get("2026-11-20", "Ужин")
	e.must("PATCH", fmt.Sprintf("/routines/%.0f/active", rid), map[string]any{"active": false})
	if cnt("2026-11-17") != 0 || cnt("2026-11-20") != 0 {
		t.Error("на паузе ужин остался")
	}
}

func (s *twice) recipe2(name string, typeID float64) float64 { return s.env.recipe(s.o, name, typeID) }

// TWICE-10: «Не делать» в выходной помощника отменяет партию; решение «другому» меняет исполнителя и у еды с партией.
func TestTwiceDayOff(t *testing.T) {
	e := newTwice(t, "dayoff")
	main := e.dishType(e.o, "Второе")
	for _, n := range []string{"Мясо 1", "Мясо 2", "Мясо 3"} {
		e.recipe2(n, main)
	}
	rid := e.routine(e.o, map[string]any{"kind": "food", "title": "Ужин", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"19:00"}, "assigned_to_user_id": e.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": main, "servings": 2}}})
	var sat, sun models.ScheduleTask
	for date, tk := range map[string]*models.ScheduleTask{"2026-11-21": &sat, "2026-11-22": &sun} {
		e.dayTasks(e.o, date)
		e.db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").Preload("Recipes").
			Where("schedule_tasks.organization_id = ? AND ds.date = ?", e.o.Org, mustDay(date)).First(tk)
	}
	if sun.ID == 0 || *sun.AssignedToUserID != e.o.UserID {
		t.Fatalf("воскресенье: %+v", sun)
	}
	e.set(sat.ID, sat.Recipes[0].ID, sun.ID)
	e.expect("модератор работает в воскресенье", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", e.o.Org, e.m.UserID),
		token: e.o.Token, org: e.o.Org, body: map[string]any{"holiday_country": "-", "days_off": []int{1}}}), 200)
	dec := func(action string, user any) {
		e.must("PUT", fmt.Sprintf("/routines/%.0f/day-decision", rid), map[string]any{"date": "2026-11-22", "action": action, "user_id": user})
	}
	dec("user", e.m.UserID)
	var got models.ScheduleTask
	e.db.First(&got, sun.ID)
	if got.AssignedToUserID == nil || *got.AssignedToUserID != e.m.UserID {
		t.Errorf("передали: %v", got.AssignedToUserID)
	}
	e.want2("партия держится", sun.ID, "4=2+2 planned")
	// Партия не отменилась — нет и решения: ужин и вторая часть на месте.
	fail := fmt.Sprintf("twice_fail_%d", e.o.Org)
	e.db.Exec("CREATE FUNCTION " + fail + "() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'нельзя'; END $$")
	e.db.Exec(fmt.Sprintf("CREATE TRIGGER %s BEFORE UPDATE ON batches FOR EACH ROW WHEN (NEW.organization_id = %d AND NEW.state = 'cancelled') EXECUTE FUNCTION %s()",
		fail, e.o.Org, fail))
	if r := e.api(e.o, "PUT", fmt.Sprintf("/routines/%.0f/day-decision", rid), map[string]any{"date": "2026-11-22", "action": "skip"}); r["_code"] != 500 {
		t.Errorf("партия не отменилась: %v", r)
	}
	if r := e.api(e.o, "DELETE", fmt.Sprintf("/routines/%.0f", rid), nil); r["_code"] != 500 {
		t.Errorf("удаление без отмены партии: %v", r)
	}
	e.db.Exec("DROP TRIGGER " + fail + " ON batches")
	e.db.Exec("DROP FUNCTION " + fail + "()")
	e.want2("ничего не поменялось", sun.ID, "4=2+2 planned")
	var kept models.RoutineDayDecision
	e.db.Where("routine_id = ? AND date = ?", uint(rid), mustDay("2026-11-22")).First(&kept)
	if kept.Action != models.DecisionUser {
		t.Errorf("решение: %+v", kept)
	}
	dec("skip", nil)
	e.want2("не делать", sat.ID, "нет")
	if l := e.dayTasks(e.o, "2026-11-22"); len(l) != 0 {
		t.Errorf("воскресенье после «не делать»: %v", l)
	}
	// Передумали: ужин вернулся со своим блюдом, партии нет.
	dec("me", nil)
	var back models.ScheduleTask
	e.db.Preload("Recipes").Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND ds.date = ?", e.o.Org, mustDay("2026-11-22")).First(&back)
	if len(back.Recipes) != 1 || back.Recipes[0].ID != sun.Recipes[0].ID {
		t.Errorf("вернули ужин: %+v", back.Recipes)
	}
	e.want2("вернули ужин без партии", back.ID, "нет")
	if clock.OrgToday(e.db, e.o.Org).Format("2006-01-02") != "2026-11-16" {
		t.Error("сегодня не понедельник")
	}
}

// TWICE-03: чужой дом — 404.
func TestTwiceOtherHome(t *testing.T) {
	s := newTwice(t, "mine")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	mon, wed := s.meal(0, "Ужин", beef, 2), s.meal(2, "Ужин", beef, 2)
	s.set(mon.ID, beef, wed.ID)
	id := s.batch(mon.ID)["id"]
	x := s.owner("alien")
	for _, r := range []map[string]any{
		s.api(x, "GET", fmt.Sprintf("/tasks/%d/batch-days?recipe_id=%d", mon.ID, beef), nil),
		s.api(x, "PUT", fmt.Sprintf("/tasks/%d/batch", mon.ID), map[string]any{"recipe_id": beef, "eat_task_id": wed.ID}),
		s.api(x, "DELETE", fmt.Sprintf("/batches/%.0f", id), nil),
		s.api(x, "POST", fmt.Sprintf("/batches/%.0f/answer", id), map[string]any{"cooked": false}),
	} {
		if r["_code"] != 404 {
			t.Errorf("чужой дом: %v", r)
		}
	}
	s.want2("не тронули", mon.ID, "4=2+2 planned")
}
