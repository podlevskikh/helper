package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// RT-68 (05.12.2026, прод): «в обед был кэббидж-суп, а потом рецепт сам поменялся». Правка повторяющейся задачи
// убирала невыполненные задачи с сегодняшнего дня и ставила их заново — рецепт на сегодня (и на неделю) выбирался
// заново, наугад. Теперь пересобранная задача берёт те же рецепты; обед, разделённый на «в будни» и «в выходные»,
// сохраняет сегодняшний суп в любом порядке правок. RT-69: журнал рецептов — кто, когда и почему.

const lunchDay = "2026-12-05" // суббота

type soupHome struct {
	e    *env
	hm   rtHome
	soup float64
	rec  map[float64]string
}

func newSoupHome(t *testing.T, tag string) *soupHome {
	e := newEnv(t, 1000)
	hm := rtSetup(e, tag)
	withNow(t, "2026-12-05T08:00:00Z")
	x := &soupHome{e: e, hm: hm, soup: e.dishType(hm.o, "Суп"), rec: map[float64]string{}}
	for _, n := range []string{"Cabbage soup", "Борщ", "Щи", "Солянка", "Уха", "Рассольник", "Гороховый"} {
		x.rec[e.recipe(hm.o, n, x.soup)] = n
	}
	return x
}

func (x *soupHome) lunch(title string, days []int, servings int) map[string]any {
	return map[string]any{"kind": "food", "title": title, "repeat_kind": "weekdays", "weekdays": days,
		"time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": x.hm.o.UserID,
		"dishes": []map[string]any{{"dish_type_id": x.soup, "servings": servings}}}
}

func (x *soupHome) put(id float64, body map[string]any) {
	x.e.expect("правка", x.e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%v", id), token: x.hm.o.Token,
		org: x.hm.o.Org, body: body}), 200)
}

// soup — рецепт первого блюда задачи title в день date (0 — задачи нет).
func (x *soupHome) soupOn(date, title string) float64 {
	task := findTask(x.e.dayTasks(x.hm.o, date), title)
	if task == nil {
		return 0
	}
	dishes, _ := task["dishes"].([]any)
	if len(dishes) == 0 {
		return -1
	}
	id, _ := dishes[0].(map[string]any)["recipe_id"].(float64)
	return id
}

var week = []string{"2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10", "2026-12-11"}

func TestRoutineEditKeepsTodayRecipe(t *testing.T) {
	x := newSoupHome(t, "rtkeep")
	all := []int{1, 2, 3, 4, 5, 6, 7}
	id := x.e.routine(x.hm.o, x.lunch("Обед", all, 2))
	was := map[string]float64{}
	for _, d := range week {
		if was[d] = x.soupOn(d, "Обед"); was[d] <= 0 {
			t.Fatalf("%s: обед без рецепта", d)
		}
	}
	// Правим задачу несколько раз (порции): рецепты всей недели — те же.
	for i, s := range []int{3, 4, 2, 3, 4} {
		x.put(id, x.lunch("Обед", all, s))
		for _, d := range week {
			if got := x.soupOn(d, "Обед"); got != was[d] {
				t.Fatalf("правка %d, %s: рецепт %s → %s", i+1, d, x.rec[was[d]], x.rec[got])
			}
		}
	}
	// Журнал: пересборка — removed (rebuild) и тот же рецепт обратно (carry_over), кто — владелица.
	var rows []models.RecipeChange
	x.e.db.Where("organization_id = ? AND task_date = ?", x.hm.o.Org, lunchDay).Order("id").Find(&rows)
	var picks, rebuilds, carries int
	for _, r := range rows {
		switch {
		case r.Action == "added" && r.Reason == "auto_pick":
			picks++
			if r.Cause != "routine_create" || r.ActorKind != "user" || r.ActorUserID == nil || *r.ActorUserID != x.hm.o.UserID {
				t.Errorf("подбор при заведении: %+v", r)
			}
		case r.Action == "removed" && r.Reason == "rebuild":
			rebuilds++
			if r.Cause != "routine_edit" || r.ActorKind != "user" || r.OldName != x.rec[was[lunchDay]] {
				t.Errorf("пересборка: %+v", r)
			}
		case r.Action == "added" && r.Reason == "carry_over":
			carries++
			if r.NewName != x.rec[was[lunchDay]] || r.TaskTitle != "Обед" || r.TaskDate == nil {
				t.Errorf("тот же рецепт: %+v", r)
			}
		default:
			t.Errorf("лишняя строка журнала: %+v", r)
		}
	}
	if picks != 1 || rebuilds != 5 || carries != 5 {
		t.Errorf("журнал дня: подбор %d, пересборок %d, вернули %d", picks, rebuilds, carries)
	}
}

// Два блюда одного типа (суп на 1 и на 2 порции): после правки каждый рецепт остаётся на своём месте, порции не
// меняются местами (смоук RT-68 на выкатке 11 поймал перестановку [A, B] → [B, A]).
func TestRoutineEditKeepsDishOrder(t *testing.T) {
	x := newSoupHome(t, "rtorder")
	all := []int{1, 2, 3, 4, 5, 6, 7}
	two := func(s1, s2 int) map[string]any {
		b := x.lunch("Обед", all, s1)
		b["dishes"] = []map[string]any{{"dish_type_id": x.soup, "servings": s1}, {"dish_type_id": x.soup, "servings": s2}}
		return b
	}
	ids := func() []float64 {
		task := findTask(x.e.dayTasks(x.hm.o, lunchDay), "Обед")
		if task == nil {
			return nil
		}
		dishes, _ := task["dishes"].([]any)
		var out []float64
		for _, d := range dishes {
			id, _ := d.(map[string]any)["recipe_id"].(float64)
			out = append(out, id)
		}
		return out
	}
	id := x.e.routine(x.hm.o, two(1, 2))
	was := ids()
	if len(was) != 2 || was[0] <= 0 || was[1] <= 0 || was[0] == was[1] {
		t.Fatalf("обед из двух супов: %v", was)
	}
	for i := 0; i < 3; i++ {
		x.put(id, two(1, 2))
		if got := ids(); len(got) != 2 || got[0] != was[0] || got[1] != was[1] {
			t.Fatalf("правка %d: %v → %v", i+1, was, got)
		}
	}
}

// Обед на все дни делят на «в будни» и «в выходные». Сегодня суббота: сегодняшний суп остаётся, в каком бы
// порядке ни правили — сначала старую задачу или сначала завели новую.
func TestRoutineSplitKeepsTodaySoup(t *testing.T) {
	for _, newFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("новая_первой=%v", newFirst), func(t *testing.T) {
			x := newSoupHome(t, fmt.Sprintf("rtsplit%v", newFirst))
			old := x.e.routine(x.hm.o, x.lunch("Обед", []int{1, 2, 3, 4, 5, 6, 7}, 2))
			was := x.soupOn(lunchDay, "Обед")
			if newFirst {
				x.e.routine(x.hm.o, x.lunch("Обед в выходные", []int{6, 7}, 2))
				x.put(old, x.lunch("Обед в будни", []int{1, 2, 3, 4, 5}, 2))
			} else {
				x.put(old, x.lunch("Обед в будни", []int{1, 2, 3, 4, 5}, 2))
				x.e.routine(x.hm.o, x.lunch("Обед в выходные", []int{6, 7}, 2))
			}
			if x.soupOn(lunchDay, "Обед") != 0 || x.soupOn(lunchDay, "Обед в будни") != 0 {
				t.Fatalf("в субботу остался будничный обед")
			}
			if got := x.soupOn(lunchDay, "Обед в выходные"); got != was {
				t.Fatalf("сегодняшний суп: был «%s», стал «%s»", x.rec[was], x.rec[got])
			}
			var rows []models.RecipeChange
			x.e.db.Where("organization_id = ? AND task_date = ? AND task_title = ?", x.hm.o.Org, lunchDay, "Обед в выходные").
				Order("id").Find(&rows)
			var why []string
			for _, r := range rows {
				why = append(why, r.Reason)
			}
			want := "carry_over"
			if newFirst {
				want = "auto_pick,handover" // завели раньше — сначала подбор, потом суп перешёл от убранного обеда
				if len(rows) == 1 && rows[0].NewName == x.rec[was] {
					want = "auto_pick" // подбор сам выбрал тот же суп — передавать нечего
				}
			}
			if strings.Join(why, ",") != want {
				t.Errorf("журнал обеда в выходные: %v, ждали %s", why, want)
			}
		})
	}
}

// Удалили рецепт, который стоит сегодня: блюдо ждёт человека, наугад не заполняется. Удалили завтрашний — завтра
// сразу похожий суп, как при «Убрать» (recipe-cleanup), а не пустое блюдо.
func TestDeletedRecipeLeavesTodayEmpty(t *testing.T) {
	x := newSoupHome(t, "rtdel")
	x.e.routine(x.hm.o, x.lunch("Обед", []int{1, 2, 3, 4, 5, 6, 7}, 2))
	today, tomorrow := x.soupOn(lunchDay, "Обед"), x.soupOn("2026-12-06", "Обед")
	for _, id := range []float64{today, tomorrow} {
		x.e.expect("удалить рецепт", x.e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipes/%v", id),
			token: x.hm.o.Token, org: x.hm.o.Org}), 200)
	}
	if got := x.soupOn("2026-12-06", "Обед"); got <= 0 || got == tomorrow || got == today {
		t.Errorf("завтра после удаления: %v", got)
	}
	// Новый рецепт супа — заполнение пустых блюд в заведённых днях; сегодняшнее остаётся пустым.
	x.rec[x.e.recipe(x.hm.o, "Минестроне", x.soup)] = "Минестроне"
	if got := x.soupOn(lunchDay, "Обед"); got > 0 {
		t.Errorf("сегодня блюдо заполнилось само: «%s»", x.rec[got])
	}
	var n int64
	x.e.db.Model(&models.RecipeChange{}).Where("organization_id = ? AND action = 'removed' AND reason = 'recipe_deleted' AND cause = 'recipe_delete' AND actor_kind = 'user'",
		x.hm.o.Org).Count(&n)
	if n < 1 {
		t.Errorf("удаление рецепта в журнале: %d строк", n)
	}
	x.e.db.Model(&models.RecipeChange{}).Where("organization_id = ? AND action = 'replaced' AND reason = 'recipe_removed' AND cause = 'recipe_delete' AND old_recipe_id = ?",
		x.hm.o.Org, uint(tomorrow)).Count(&n)
	if n < 1 {
		t.Errorf("замена удалённого завтра в журнале: %d строк", n)
	}
	x.e.db.Model(&models.RecipeChange{}).Where("organization_id = ? AND action = 'recipe_deleted' AND task_id = 0", x.hm.o.Org).Count(&n)
	if n != 2 {
		t.Errorf("удалённые рецепты в журнале библиотеки: %d", n)
	}
}

// RT-69: журнал отдаётся тем, кто ведёт дом, — списком и CSV; помощнику — нет. Замена блюда — одна строка «было → стало».
func TestRecipeChangesLog(t *testing.T) {
	x := newSoupHome(t, "rtlog")
	x.e.routine(x.hm.o, x.lunch("Обед", []int{1, 2, 3, 4, 5, 6, 7}, 2))
	task := findTask(x.e.dayTasks(x.hm.o, lunchDay), "Обед")
	from := x.soupOn(lunchDay, "Обед")
	var to float64
	for id := range x.rec {
		if id != from {
			to = id
			break
		}
	}
	x.e.expect("замена", x.e.do(req{method: "POST", path: fmt.Sprintf("/admin/api/tasks/%v/swap", task["id"]), token: x.hm.o.Token,
		org: x.hm.o.Org, body: map[string]any{"from_recipe_id": from, "to_recipe_id": to}}), 200)
	// Правка рецепта в библиотеке — тоже в журнале, с тем, что поменяли.
	x.e.expect("правка рецепта", x.e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/recipes/%v", to), token: x.hm.o.Token,
		org: x.hm.o.Org, body: map[string]any{"name": "Щи зелёные", "is_active": true, "dish_type_id": x.soup, "servings": 1,
			"ingredients": "Щавель — 200 г"}}), 200)

	// Часы в тесте стоят на lunchDay, а время записи ставит база по настоящим: окно — вокруг настоящего «сейчас»,
	// с обеих сторон (окно от lunchDay до настоящего завтра через год с небольшим упёрлось бы в предел 400 дней).
	now := time.Now()
	period := "&from=" + now.AddDate(0, 0, -1).Format("2006-01-02") + "&to=" + now.AddDate(0, 0, 1).Format("2006-01-02")
	w := x.e.do(req{method: "GET", path: "/admin/api/recipe-changes?date=" + lunchDay + period, token: x.hm.o.Token, org: x.hm.o.Org})
	x.e.expect("журнал", w, 200)
	list, _ := x.e.json(w)["changes"].([]any)
	var swap, edit map[string]any
	for _, it := range list {
		m := it.(map[string]any)
		if m["reason"] == "swap" {
			swap = m
		}
	}
	if swap == nil || swap["action"] != "replaced" || swap["old_recipe"] != x.rec[from] || swap["new_recipe"] != x.rec[to] ||
		swap["actor"] != "user" || swap["actor_name"] == "" || swap["date"] != lunchDay {
		t.Fatalf("замена в журнале: %v", swap)
	}
	w = x.e.do(req{method: "GET", path: fmt.Sprintf("/admin/api/recipe-changes?recipe_id=%v%s", to, period), token: x.hm.o.Token, org: x.hm.o.Org})
	for _, it := range x.e.json(w)["changes"].([]any) {
		if m := it.(map[string]any); m["action"] == "recipe_edited" {
			edit = m
		}
	}
	if edit == nil || edit["fields"] != "name,ingredients" || edit["old_recipe"] != x.rec[to] || edit["new_recipe"] != "Щи зелёные" {
		t.Fatalf("правка рецепта в журнале: %v", edit)
	}
	w = x.e.do(req{method: "GET", path: "/admin/api/recipe-changes?format=csv" + period, token: x.hm.o.Token, org: x.hm.o.Org})
	x.e.expect("CSV", w, 200)
	if body := w.Body.String(); !strings.Contains(body, "when,task_date,task") || !strings.Contains(body, "swap") ||
		!strings.Contains(w.Header().Get("Content-Disposition"), "recipe-changes-") {
		t.Fatalf("CSV: %s", body)
	}
	x.e.expect("помощнику журнал не отдаём", x.e.do(req{method: "GET", path: "/admin/api/recipe-changes", token: x.hm.h.Token,
		org: x.hm.h.Org}), 403)
	// Подписан каждый путь, который прошёл тест: «unknown» — новый путь, его надо подписать (recipelog.Tag).
	var unknown []models.RecipeChange
	x.e.db.Where("organization_id = ? AND (cause = 'unknown' OR reason = 'unknown')", x.hm.o.Org).Find(&unknown)
	if len(unknown) > 0 {
		t.Errorf("неподписанные изменения: %+v", unknown)
	}
}

// SHOP-46 (04.12.2026, прод): в списке покупок появлялись продукты без подписи. Список сам подстраивается под меню,
// а правка повторяющейся задачи меняла рецепты недели — в список ложились продукты новых блюд «от системы».
// Теперь правка рецепты не меняет — и список покупок остаётся прежним.
func TestRoutineEditKeepsShopping(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "rtshop")
	withNow(t, "2026-12-05T08:00:00Z")
	soup := e.dishType(hm.o, "Суп")
	for i, n := range []string{"Cabbage soup", "Борщ", "Щи", "Солянка", "Уха", "Рассольник", "Гороховый"} {
		w := e.do(req{method: "POST", path: "/admin/api/recipes", token: hm.o.Token, org: hm.o.Org, body: map[string]any{"name": n,
			"is_active": true, "dish_type_id": soup, "servings": 1, "ingredients": fmt.Sprintf("Продукт%d — 100 г", i+1)}})
		e.expect("рецепт", w, 201)
	}
	body := func(title string) map[string]any {
		return map[string]any{"kind": "food", "title": title, "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
			"time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": hm.h.UserID,
			"dishes": []map[string]any{{"dish_type_id": soup, "servings": 1}}}
	}
	id := e.routine(hm.o, body("Обед"))
	w := e.do(req{method: "POST", path: "/helper/api/shopping-lists/from-menu", token: hm.o.Token, org: hm.o.Org, body: map[string]any{"days": 3}})
	e.expect("список из меню", w, 201)
	listID := e.json(w)["id"].(float64)
	items := func() string {
		w := e.do(req{method: "GET", path: fmt.Sprintf("/helper/api/shopping-lists/%.0f", listID), token: hm.o.Token, org: hm.o.Org})
		var names []string
		list, _ := e.json(w)["items"].([]any)
		for _, x := range list {
			names = append(names, x.(map[string]any)["item"].(string))
		}
		return strings.Join(names, ", ")
	}
	was := items()
	if was == "" {
		t.Fatal("список из меню пуст")
	}
	for _, title := range []string{"Обед дома", "Обед", "Обед дома"} {
		e.expect("правка", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%v", id), token: hm.o.Token,
			org: hm.o.Org, body: body(title)}), 200)
		e.do(req{method: "GET", path: "/helper/api/shopping", token: hm.o.Token, org: hm.o.Org}) // список сверяется с меню при чтении
		if got := items(); got != was {
			t.Fatalf("после правки «%s» покупки поменялись: было %s, стало %s", title, was, got)
		}
	}
}
