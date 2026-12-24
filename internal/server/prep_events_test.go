package server

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// События готовки впрок и «Кухни» (docs/заготовки/разработка-24-12/01-требования.md, раздел 5; ANL-41, ANL-42).

var prepEventNames = []string{"prep_cook_changed", "prep_day_changed", "prep_fit_choice", "kitchen_ware_bought", "missing_ware_placed", "base_meal_done"}

// prepEvents — новые события дома: «имя поле=значение», по порядку.
func (s *sinkRec) prepEvents(home uint) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for _, e := range s.events {
		if e.HomeID != home || !slices.Contains(prepEventNames, e.Name) {
			continue
		}
		props := []string{}
		for k, v := range e.Props {
			props = append(props, fmt.Sprint(k, "=", v))
		}
		sort.Strings(props)
		out = append(out, strings.TrimSpace(e.Name+" "+strings.Join(props, " ")))
	}
	return out
}

// prepEventsHome — проверка одного дома: want — что прибавилось после шага. off — все отказались от статистики: событий нет
// вовсе, ни в витрине, ни в базе.
type prepEventsHome struct {
	*twice
	sink *sinkRec
	off  bool
	seen int
}

func watchEvents(s *twice, sink *sinkRec, off bool) *prepEventsHome {
	s.db.Model(&models.User{}).Where("id IN ?", []uint{s.o.UserID, s.h.UserID}).Update("analytics_off", off)
	return &prepEventsHome{twice: s, sink: sink, off: off}
}

func (h *prepEventsHome) want(step string, want ...string) {
	h.t.Helper()
	all := h.sink.prepEvents(h.o.Org)
	got := all[h.seen:]
	h.seen = len(all)
	if h.off {
		want = nil
	}
	if !slices.Equal(got, want) {
		h.t.Errorf("%s: события %q, ждали %q", step, got, want)
	}
	var stored int64
	h.db.Model(&models.AppEvent{}).Where("organization_id = ? AND name IN ?", h.o.Org, prepEventNames).Count(&stored)
	if int(stored) != h.seen {
		h.t.Errorf("%s: в базе %d событий, в витрине %d", step, stored, h.seen)
	}
}

func prepAmount(packs int, size float64) map[string]any {
	return map[string]any{"packs": packs, "pack_servings": size}
}

// ANL-41: одно событие на действие; повтор, отказ и правка без перемен — ни одного.
func TestPrepKitchenEvents(t *testing.T) { prepKitchenEvents(t, false) }

// ANL-42: отказались от статистики — те же действия, событий нет.
func TestPrepKitchenEventsOptOut(t *testing.T) { prepKitchenEvents(t, true) }

func prepKitchenEvents(t *testing.T, off bool) {
	sink := withSink(t)
	tag := map[bool]string{false: "pkev", true: "pkoff"}[off]

	t.Run("количество и посуда", func(t *testing.T) {
		s, prep, cook := sauceDay(t, tag+"1", 6)
		h := watchEvents(s, sink, off)
		change := func(code int, body map[string]any) {
			t.Helper()
			if r := s.change(s.o, cook, body); r["_code"] != code {
				t.Fatalf("%v: %v", body, r)
			}
		}
		change(200, prepAmount(7, 2))
		h.want("больше", "prep_cook_changed dir=more")
		change(200, prepAmount(7, 2))
		h.want("повтор")
		change(200, prepAmount(6, 2))
		h.want("меньше", "prep_cook_changed dir=less")
		change(200, prepAmount(12, 1))
		h.want("другие заготовки", "prep_cook_changed dir=same")
		change(200, map[string]any{"place": "fridge"})
		h.want("только место")
		change(400, prepAmount(99, 2))
		s.wantCode("помощница", s.change(s.h, cook, prepAmount(3, 2)), 403, "")
		h.want("отказы")
		change(200, map[string]any{"packs": 6, "pack_servings": 2, "place": "freezer"})
		h.want("обратно", "prep_cook_changed dir=same")

		s.wantCode("оставить", s.choose(s.o, cook, "keep"), 200, "")
		h.want("оставить", "prep_fit_choice choice=keep ware=pot")
		s.wantCode("оставить ещё раз", s.choose(s.o, cook, "keep"), 200, "")
		s.wantCode("второй кастрюли нет", s.choose(s.o, cook, "two_pots"), 409, "fit_changed")
		s.wantCode("не выбор", s.choose(s.o, cook, "explode"), 400, "bad_choice")
		h.want("повтор и отказы")
		op := uniq()
		s.wantCode("купить", s.buyPot(s.o, cook, pot8, op), 200, "")
		h.want("купить", "prep_fit_choice choice=buy ware=pot")
		s.wantCode("тот же запрос", s.buyPot(s.o, cook, pot8, op), 200, "")
		s.wantCode("уже в покупках", s.buyPot(s.o, cook, pot8, uniq()), 200, "")
		h.want("купить ещё раз")

		id := s.potID()
		s.wantCode("не куплена", s.answer(s.o, id, true, uniq()), 409, "not_bought")
		s.expect("отметить", s.tick(s.o, id, true), 200)
		h.want("купили, не ответили")
		op = uniq()
		s.wantCode("добавить", s.answer(s.o, id, true, op), 200, "")
		h.want("добавить", "kitchen_ware_bought answer=add")
		s.wantCode("тот же запрос", s.answer(s.o, id, true, op), 200, "")
		s.wantCode("другой ответ потом", s.answer(s.o, id, false, uniq()), 200, "")
		h.want("ответили раньше")

		s.putKitchen(map[string]any{"pots": 2, "max_pot_l": 5})
		s.wantCode("две кастрюли", s.choose(s.o, cook, "two_pots"), 200, "")
		h.want("две кастрюли", "prep_fit_choice choice=two_pots ware=pot")
		s.wantCode("меньше", s.choose(s.o, cook, "reduce"), 200, "")
		h.want("меньше", "prep_fit_choice choice=less ware=pot")
		s.wantCode("меньше ещё раз", s.choose(s.o, cook, "reduce"), 200, "")
		h.want("повтор")

		move := func(date, at string, code int) {
			t.Helper()
			if r := s.movePrep(prep, date, at); r["_code"] != code {
				t.Fatalf("%s %s: %v", date, at, r)
			}
		}
		move("2026-11-17", "10:00", 200)
		h.want("другой день", "prep_day_changed how=day")
		move("2026-11-17", "10:00", 200)
		move("2026-11-22", "10:00", 409) // выходной
		move("2026-11-30", "10:00", 400)
		h.want("повтор и закрытые дни")
		move("2026-11-17", "11:00", 200)
		h.want("только время", "prep_day_changed how=time")
		for _, want := range [][]string{{"prep_day_changed how=cancel"}, nil} { // второй раз — ни одного
			if r := s.cancelPrep(prep); r["_code"] != 200 {
				t.Fatalf("отмена: %v", r)
			}
			h.want("отмена", want...)
		}
	})

	// Первое «Не нужно» — событие, хотя кастрюли не прибавилось; второе — нет.
	t.Run("кастрюля не нужна", func(t *testing.T) {
		s, _, cook := sauceDay(t, tag+"2", 6)
		h := watchEvents(s, sink, off)
		s.wantCode("купить", s.buyPot(s.o, cook, pot8, uniq()), 200, "")
		h.want("купить", "prep_fit_choice choice=buy ware=pot")
		id := s.potID()
		s.expect("отметить", s.tick(s.o, id, true), 200)
		op := uniq()
		s.wantCode("не нужно", s.answer(s.o, id, false, op), 200, "")
		h.want("не нужно", "kitchen_ware_bought answer=no")
		s.wantCode("тот же запрос", s.answer(s.o, id, false, op), 200, "")
		s.wantCode("второй раз", s.answer(s.o, id, false, uniq()), 200, "")
		h.want("повтор")
	})

	t.Run("блюдо не под кухню", func(t *testing.T) {
		w := newWareHome(t, tag+"3", noWaffle, true)
		s := w.twice
		h := watchEvents(s, sink, off)
		waf, own := w.waffles, w.shakshuka
		meal := s.mealAt(1, "Полдник", "16:00", own, 2)
		path := fmt.Sprintf("/tasks/%d", meal.ID)
		s.swap(meal.ID, own, waf)
		h.want("замена в дне", "missing_ware_placed where=meal")
		s.must("POST", path+"/swap/undo", map[string]any{"recipe_id": waf})
		h.want("вернули")
		s.wantCode("блюда ещё нет", s.api(s.o, "POST", path+"/swap", map[string]any{"from_recipe_id": waf, "to_recipe_id": own}), 400, "not_in_meal")
		edit := map[string]any{"time": "16:00", "title": "Полдник", "recipe_ids": []uint{own, waf}}
		s.must("PUT", path, edit)
		h.want("список блюд", "missing_ware_placed where=meal")
		s.must("PUT", path, edit)
		h.want("тот же список")
		other := s.mealAt(2, "Полдник", "16:00", own, 2)
		for range 2 {
			s.must("POST", fmt.Sprintf("/tasks/%d/recipes", other.ID), map[string]any{"recipe_id": waf})
		}
		h.want("добавили блюдо дважды", "missing_ware_placed where=meal")

		s.prepRoutine(4)
		prep := s.prepID("2026-11-19")
		s.wantCode("в готовку впрок", s.addCook(s.o, prep, map[string]any{"recipe_id": waf, "packs": 1, "pack_servings": 2}), 200, "")
		s.wantCode("шакшуку", s.addCook(s.o, prep, map[string]any{"recipe_id": own, "packs": 1, "pack_servings": 2}), 200, "")
		h.want("в готовку впрок", "missing_ware_placed where=prep")

		p := w.build(wareNext, 0)
		slot := objs(p["slots"])[0]["key"]
		put := func(recipe uint) {
			t.Helper()
			p = s.must("POST", fmt.Sprintf("/week-plans/%.0f/edit", p["id"]), map[string]any{"version": p["version"], "action": "replace", "slot": slot, "recipe_id": recipe})
		}
		put(waf)
		h.want("в неделю", "missing_ware_placed where=week")
		put(waf)
		put(own)
		h.want("то же и под кухню")

		s.putKitchen(map[string]any{"items": []string{"waffle_maker"}})
		s.swap(s.mealAt(3, "Полдник", "16:00", own, 2).ID, own, waf)
		h.want("вафельницу купили")
	})

	// Блюдо из основы. Брони ставит сверка (B9); здесь — уже потраченные заготовки, как она их оставляет.
	t.Run("блюдо из основы", func(t *testing.T) {
		s := newTwice(t, tag+"4")
		s.prepLink()
		sauce, pasta := s.sauce(), s.recipe("Паста", "Спагетти — 100 г")
		meal, plain := s.mealAt(0, "Обед", "13:00", pasta, 2), s.mealAt(0, "Ужин", "19:00", pasta, 2)
		h := watchEvents(s, sink, off)
		yesterday := clock.OrgToday(s.db, s.o.Org).AddDate(0, 0, -1)
		used := func() {
			s.db.Where("organization_id = ? AND label = 'Соус'", s.o.Org).Delete(&models.Batch{})
			cook := models.Cook{OrganizationID: s.o.Org, RecipeID: sauce, RecipeName: "Соус", Prep: true, Date: yesterday,
				Total: 8, State: models.CookCooked}
			if err := s.db.Create(&cook).Error; err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := s.db.Create(&models.Batch{OrganizationID: s.o.Org, CookID: cook.ID, RecipeID: sauce, Label: "Соус", EatDate: yesterday, Servings: 4,
					Place: models.PlaceFreezer, State: models.BatchDone, BaseTaskID: &meal.ID, BaseRecipeID: &pasta}).Error; err != nil {
					t.Fatal(err)
				}
			}
		}
		used()
		s.complete(meal.ID, true)
		h.want("сделали", "base_meal_done packs=2")
		s.complete(meal.ID, true)
		h.want("ещё раз")
		s.complete(meal.ID, false)
		used()
		s.complete(meal.ID, true)
		h.want("сняли отметку и поставили")
		s.complete(plain.ID, true)
		h.want("обычная еда")
	})
}

// ANL-41: через ИИ-приложение — те же события, client mcp, без второго от коннектора.
func TestPrepKitchenEventsMCP(t *testing.T) {
	sink := withSink(t)
	s, prep, cook := mcpSauce(t, "pkevmcp")
	h := watchEvents(s.twice, sink, false)
	s.ok(s.tok, "update_prep", map[string]any{"action": "fit_choice", "cook_id": cook, "choice": "reduce"})
	h.want("меньше", "prep_fit_choice choice=less ware=pot")
	s.ok(s.tok, "update_prep", map[string]any{"action": "set_quantity", "cook_id": cook, "packs": 5})
	h.want("количество", "prep_cook_changed dir=more")
	s.ok(s.tok, "update_prep", map[string]any{"action": "move", "task_id": prep, "date": "2026-11-17"})
	h.want("перенос", "prep_day_changed how=day")
	if e, ok := sink.find("prep_day_changed", byHome(s.o.Org)); !ok || e.Common.Client != "mcp" || e.Role != "owner" || e.UserID != s.o.UserID {
		t.Errorf("кто: %+v", e)
	}
}

// ANL-41: события и счётчики приложения — белый список и недельный отчёт.
func TestPrepKitchenClientEvents(t *testing.T) {
	e := newEnv(t, 1000)
	sink := withSink(t)
	o := e.owner("pkclient")
	e.expect("события", e.do(req{method: "POST", path: "/events", token: o.Token, org: o.Org, body: map[string]any{"events": []map[string]any{
		{"name": "kitchen_ware_ask", "answer": "open", "ware": "Кастрюля"}, {"name": "kitchen_ware_ask", "answer": "later"},
		{"name": "kitchen_ware_ask", "answer": "Моя кастрюля"},
		{"name": "prep_recount", "answer": "yes"}, {"name": "prep_recount", "answer": "no"}, {"name": "prep_recount", "answer": 12},
		{"name": "action_failed", "action": "prep_move", "status": "409", "code": "day_closed"},
		{"name": "action_failed", "action": "kitchen_ware", "status": "network"},
		{"name": "usage_summary", "days": 1, "recipe_from_prep": 4, "prep_fit_warned": 3, "prep_from_week": 2, "recipes_no_ware": 1},
		{"name": "prep_day_changed", "how": "day"}, {"name": "base_meal_done", "packs": 3}, // события сервера клиент не пришлёт
	}}}), 204)
	got := []string{}
	sink.mu.Lock()
	for _, ev := range sink.events {
		if ev.HomeID == o.Org && (ev.Name == "kitchen_ware_ask" || ev.Name == "prep_recount" || slices.Contains(prepEventNames, ev.Name)) {
			got = append(got, fmt.Sprint(ev.Name, " ", ev.Props))
		}
	}
	sink.mu.Unlock()
	if want := []string{"kitchen_ware_ask map[answer:open]", "kitchen_ware_ask map[answer:later]", "kitchen_ware_ask map[]",
		"prep_recount map[answer:yes]", "prep_recount map[answer:no]", "prep_recount map[]"}; !slices.Equal(got, want) {
		t.Errorf("события %q", got)
	}
	for _, a := range []string{"prep_move", "kitchen_ware"} {
		if sink.count("action_failed", func(ev analytics.Event) bool { return ev.HomeID == o.Org && ev.Props["action"] == a }) != 1 {
			t.Errorf("action_failed %s не записано", a)
		}
	}
	var rows []struct {
		Week   time.Time
		Action string
		Total  int
	}
	if err := e.db.Raw("SELECT week, action, total FROM analytics_actions_weekly(1)").Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	total := map[string]int{}
	for _, r := range rows {
		total[r.Action] += r.Total
	}
	for name, n := range map[string]int{"recipe_from_prep": 4, "prep_fit_warned": 3, "prep_from_week": 2, "recipes_no_ware": 1, "kitchen_ware_ask": 3, "prep_recount": 3} {
		if total[name] < n { // база общая с другими тестами
			t.Errorf("отчёт: %s %d, ждали не меньше %d", name, total[name], n)
		}
	}
}
