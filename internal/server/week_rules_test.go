package server

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/routines"
)

// Правила недели и строка готовки впрок в плане (docs/заготовки/разработка-24-12, кейсы KIT-06, KIT-08, KIT-10, PB-13).

func (s *wp) draftOf(week string) map[string]any {
	s.t.Helper()
	d, _ := s.weekPlans(s.o, week)["draft"].(map[string]any)
	if d == nil {
		s.t.Fatalf("неделя %s: нет черновика", week)
	}
	return d
}

func (s *wp) approvedOf(a acct, week string) map[string]any {
	s.t.Helper()
	p, _ := s.weekPlans(a, week)["approved"].(map[string]any)
	if p == nil {
		s.t.Fatalf("неделя %s: нет утверждённого плана", week)
	}
	return p
}

// KIT-10: «вручную» — черновик ждёт после срока, накануне закупки и собранный поздно, обещания утвердить нет; снова
// включили — утверждает ближайший обход.
func TestApproveAuto(t *testing.T) {
	for _, flag := range []bool{false, true} {
		t.Run(fmt.Sprintf("флаг %v", flag), func(t *testing.T) {
			s := newWP(t, fmt.Sprintf("approve-auto-%v", flag), true)
			if flag { // дом ходит в магазин по пятницам: сам утвердился бы в пт 09:00
				t.Cleanup(features.SetPrepLinkHomes(s.o.Org))
				for _, d := range []int{6, 13} {
					at := time.Date(2026, 11, d, 8, 30, 0, 0, time.UTC)
					s.db.Create(&models.ShoppingList{OrganizationID: s.o.Org, ListDate: at.Format(time.DateOnly), Status: models.ShoppingListClosed,
						ClosedAt: &at, CreatedByUserID: s.o.UserID})
				}
			}
			rules := func() map[string]any { return s.must("GET", "/kitchen-rules", nil) }
			if rules()["approve_auto"] != true {
				t.Fatalf("дом без поля: %v", rules())
			}
			promised := func() bool {
				at, err := time.Parse(time.RFC3339, fmt.Sprint(s.weekPlans(s.o, wareNext)["auto_approve_at"]))
				if err != nil {
					t.Fatal(err)
				}
				return at.After(clock.Now())
			}
			if !promised() {
				t.Error("автоматически, а срока нет")
			}
			s.must("PUT", "/kitchen-rules", map[string]any{"approve_auto": false})
			// Прежнее приложение шлёт форму целиком, но этого поля не знает.
			old := rules()
			for _, k := range []string{"approve_auto", "prep_link", "_code"} {
				delete(old, k)
			}
			old["budget_min"] = 45
			if r := s.must("PUT", "/kitchen-rules", old); r["approve_auto"] != false || r["budget_min"] != 45.0 {
				t.Fatalf("форма прежнего приложения: %v", r)
			}
			if promised() {
				t.Error("«вручную», а срок в будущем")
			}

			s.runPlans(1) // эта неделя собрана поздно, после своего срока
			withNow(t, "2026-11-16T12:00:00Z")
			s.runPlans(1)
			withNow(t, "2026-11-19T16:05:00Z") // чт 18:05: собралась следующая
			s.runPlans(1)
			draft := func(when string) {
				t.Helper()
				for _, week := range []string{"2026-11-16", wareNext} {
					if rows := s.plansOf(week); len(rows) != 1 || rows[0].State != models.PlanDraft || rows[0].Version != 1 {
						t.Fatalf("%s, неделя %s: %+v", when, week, rows)
					}
				}
			}
			draft("собрались")
			withNow(t, "2026-11-20T07:05:00Z") // пт 09:05: канун закупки у дома с флагом
			s.runPlans(1)
			draft("канун закупки")
			withNow(t, "2026-11-20T16:05:00Z") // пт 18:05: срок
			s.runPlans(1)
			draft("срок")
			if n := s.notes("plan_auto"); n != 0 {
				t.Errorf("«Встал сам»: %d", n)
			}
			var params []string
			s.db.Model(&models.Notification{}).Where("organization_id = ? AND kind = 'plan_ready'", s.o.Org).Pluck("params", &params)
			if len(params) != 2 || !strings.Contains(strings.Join(params, ""), `"manual":true`) {
				t.Errorf("«План готов»: %v", params)
			}

			// Неделя началась: в среду утвердить можно, понедельник и вторник прежние.
			withNow(t, "2026-11-25T07:00:00Z")
			routines.EnsureDays(s.db, s.o.Org, 2)
			day := func(date string) string { _, name := s.dinnerOn(date); return name }
			before := s.draftOf(wareNext)
			mon, tue := slotOf(before, "2026-11-23"), slotOf(before, "2026-11-24")
			s.must("PUT", "/kitchen-rules", map[string]any{"approve_auto": true})
			if r := rules(); r["approve_weekday"] != 5.0 || r["approve_at"] != "18:00" {
				t.Errorf("включили обратно: %v", r)
			}
			s.must("PUT", "/kitchen-rules", map[string]any{"approve_auto": false})
			p := s.approve(before)
			if p["state"] != "approved" || slotOf(p, "2026-11-23")["recipe_name"] != mon["recipe_name"] ||
				slotOf(p, "2026-11-24")["recipe_name"] != tue["recipe_name"] || day("2026-11-27") == "" {
				t.Errorf("утвердили в среду: %v → %v", slots(before), slots(p))
			}

			// Снова сами: срок прошёл — утверждает ближайший обход.
			withNow(t, "2026-11-27T16:30:00Z")
			s.runPlans(1)
			if rows := s.plansOf("2026-11-30"); len(rows) != 1 || rows[0].State != models.PlanDraft {
				t.Fatalf("неделя 30.11: %+v", rows)
			}
			s.must("PUT", "/kitchen-rules", map[string]any{"approve_auto": true})
			withNow(t, "2026-11-27T19:00:00Z")
			s.runPlans(1)
			if rows := s.plansOf("2026-11-30"); rows[0].State != models.PlanApproved || !rows[0].AutoApproved {
				t.Errorf("включили после срока: %+v", rows)
			}
		})
	}
}

// KIT-08: сервер принимает 10–600 минут, прочие правила их не трогают; утверждённую неделю новое число не меняет; права.
func TestKitchenRulesKept(t *testing.T) {
	s := newWP(t, "rules-kept", true)
	s.must("PUT", "/kitchen-rules", map[string]any{"budget_min": 45, "refusal_weeks": 6, "fresh_dinners": 5})
	r := s.must("PUT", "/kitchen-rules", map[string]any{"build_weekday": 3})
	if r["budget_min"] != 45.0 || r["refusal_weeks"] != 6.0 || r["fresh_dinners"] != 5.0 || r["approve_auto"] != true {
		t.Errorf("сохранили только день сбора: %v", r)
	}
	for v, code := range map[int]float64{10: 200, 600: 200, 9: 400, 601: 400} {
		if r := s.api(s.o, "PUT", "/kitchen-rules", map[string]any{"budget_min": v}); float64(r["_code"].(int)) != code ||
			code == 400 && r["code"] != "bad_rules" {
			t.Errorf("%d минут: %v", v, r)
		}
	}
	p := s.approve(s.build(wareNext, 0))
	s.must("PUT", "/kitchen-rules", map[string]any{"budget_min": 30})
	plans.SyncFrom(s.db, s.o.Org)
	now := s.approvedOf(s.o, wareNext)
	if fmt.Sprint(slots(now)) != fmt.Sprint(slots(p)) || now["version"] != p["version"] || now["needs_rebuild"] != false {
		t.Errorf("60 → 30 изменило утверждённую неделю: %v → %v", slots(p), slots(now))
	}
	if r := s.api(s.h, "PUT", "/kitchen-rules", map[string]any{"approve_auto": false}); r["_code"] != 403 {
		t.Errorf("помощник меняет правила: %v", r)
	}
	if s.must("GET", "/kitchen-rules", nil)["approve_auto"] != true {
		t.Error("после 403 правило сменилось")
	}
}

// prepLine — «дата время: Блюдо порции, …» по готовкам впрок плана.
func prepLine(p map[string]any) string {
	var out []string
	for _, d := range objs(p["preps"]) {
		var cooks []string
		for _, c := range objs(d["cooks"]) {
			cooks = append(cooks, fmt.Sprint(c["name"], " ", c["servings"]))
		}
		slices.Sort(cooks)
		out = append(out, fmt.Sprint(d["date"], " ", d["time"], ": ", strings.Join(cooks, ", ")))
	}
	return strings.Join(out, "; ")
}

// PB-13: черновик показывает свои готовки впрок, утверждённая неделя — живую задачу дня.
func TestWeekPreps(t *testing.T) {
	s := newWP(t, "week-preps", true)
	t.Cleanup(features.SetPrepLinkHomes(s.o.Org))
	s.db.Model(&models.Recipe{}).Where("organization_id = ?", s.o.Org).
		Updates(map[string]any{"active_min": 20, "keeps_days": 3, "fridge_days": 3, "freezer_ok": true, "freezer_months": 3})
	num := func(n int) *int { return &n }
	perServing, pack := kitchen.Litres(900), kitchen.Halves(4)
	s.db.Model(&models.Recipe{}).Where("organization_id = ?", s.o.Org).Update("batch", &kitchen.Batch{V: 1, Kind: kitchen.KindReady, Default: 24,
		PackServings: &pack, ActiveMin: num(70), Vessels: []kitchen.Vessel{{Code: kitchen.Pot, LPerServing: &perServing}}})
	setKitchen(t, s.db, s.o.Org, `{"pots": 1, "max_pot_l": 1.5}`) // входит 1 порция
	s.prepRoutine(2)

	d := s.build(wareNext, 0)
	days := objs(d["preps"])
	if len(days) != 1 || days[0]["date"] != "2026-11-24" || days[0]["time"] != "12:30" || days[0]["task_id"] != nil || len(objs(days[0]["cooks"])) < 2 {
		t.Fatalf("черновик: %v", d["preps"])
	}
	if _, ok := days[0]["task_id"]; !ok {
		t.Error("task_id должен быть null, а не пропущен")
	}
	total := map[string]any{}
	for _, c := range objs(d["cooks"]) {
		if c["slot"] == nil {
			total[c["recipe_name"].(string)] = c["total"]
		}
	}
	sum := 0.0
	for _, c := range objs(days[0]["cooks"]) {
		fit, _ := c["fit"].(map[string]any)
		if c["servings"] != total[c["name"].(string)] || c["batch"] == nil || fit["code"] != "pot_small" || fit["holds"] != 1.0 {
			t.Errorf("блюдо черновика: %v", c)
		}
		if _, ok := fit["options"]; ok {
			t.Errorf("в черновике варианты посуды: %v", fit)
		}
		want := kitchen.BatchMin(70, kitchen.Halves(2*c["servings"].(float64)), 24)
		if c["active_min"] != float64(want) {
			t.Errorf("минуты %v, ждали %d", c["active_min"], want)
		}
		sum += c["active_min"].(float64)
	}
	if days[0]["active_min"] != sum {
		t.Errorf("минуты дня %v, ждали %v", days[0]["active_min"], sum)
	}
	// P9-AC8: предупреждение в черновике — по новой посуде.
	setKitchen(t, s.db, s.o.Org, `{"pots": 1, "max_pot_l": 20}`)
	if f := objs(objs(s.draftOf(wareNext)["preps"])[0]["cooks"])[0]["fit"].(map[string]any); f["code"] != "ok" {
		t.Errorf("кастрюля 20 л: %v", f)
	}

	// Утвердили, день ещё не заведён: готовки плана без номера задачи и без полей просмотра.
	line := prepLine(d)
	p := s.approve(d)
	if got := objs(p["preps"]); prepLine(p) != line || got[0]["task_id"] != nil || got[0]["active_min"] != nil || objs(got[0]["cooks"])[0]["batch"] != nil {
		t.Errorf("утверждённая до дня: %v, было %s", p["preps"], line)
	}
	withNow(t, "2026-11-20T07:00:00Z")
	routines.EnsureDays(s.db, s.o.Org, 10)
	prep := s.prepID("2026-11-24")
	row := func(a acct) map[string]any {
		t.Helper()
		l := objs(s.approvedOf(a, wareNext)["preps"])
		if len(l) != 1 {
			t.Fatalf("строк %d: %v", len(l), l)
		}
		return l[0]
	}
	if r := row(s.o); r["task_id"] != float64(prep) || prepLine(s.approvedOf(s.o, wareNext)) != line {
		t.Errorf("заведённый день: %v, было %s", r, line)
	}

	// Чужая задача помощнику не видна, своя и ничья — видна.
	if r := row(s.h); r["visible"] != nil {
		t.Errorf("своя готовка впрок: %v", r)
	}
	s.db.Model(&models.ScheduleTask{}).Where("id = ?", prep).Update("assigned_to_user_id", s.o.UserID)
	if r := row(s.h); r["visible"] != false || len(objs(r["cooks"])) < 2 {
		t.Errorf("чужая готовка впрок: %v", r)
	}
	if r := row(s.o); r["visible"] != nil {
		t.Errorf("владелице видно всё: %v", r)
	}

	// Количество поменяли в задаче — в плане оно же (P1-AC5); убрали все блюда — строки нет (P1-AC6).
	var cooks []models.Cook
	s.db.Where("task_id = ? AND state = ?", prep, models.CookPlanned).Order("id").Find(&cooks)
	s.db.Model(&cooks[0]).Update("total_half", models.Halves(16))
	if got := prepLine(s.approvedOf(s.o, wareNext)); !strings.Contains(got, cooks[0].RecipeName+" 8") {
		t.Errorf("стало 8 порций: %s", got)
	}
	// Прямо в базе: после ✕ запросом сверка плана может поставить готовку в день снова (plans/sync.go fill) — это не о строке.
	s.db.Model(&models.Cook{}).Where("task_id = ?", prep).Update("state", models.CookCancelled)
	if got := s.approvedOf(s.o, wareNext)["preps"]; asJSON(got) != "[]" {
		t.Errorf("блюд нет, а строка есть: %v", got)
	}
}

// P6-AC12: место в морозилке — предел новых заготовок плана; не заполнено — предела нет.
func TestFreezerCapacityInput(t *testing.T) {
	s := newWP(t, "freezer-room", true)
	room := func() any {
		t.Helper()
		in, err := plans.SnapshotInput(s.db, s.o.Org, time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if in.FreezerRoom == nil {
			return nil
		}
		return *in.FreezerRoom
	}
	best := time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC)
	today, past := clock.OrgToday(s.db, s.o.Org), clock.OrgToday(s.db, s.o.Org).AddDate(0, 0, -3)
	add := func(cookDay time.Time, state, place string, n int) {
		c := models.Cook{OrganizationID: s.o.Org, RecipeID: 1, RecipeName: "Соус", Date: cookDay, Total: 4, State: models.CookPlanned}
		s.db.Create(&c)
		for range n {
			if err := s.db.Create(&models.Batch{OrganizationID: s.o.Org, CookID: c.ID, RecipeID: 1, Label: "Соус", EatDate: cookDay, Servings: 4,
				Place: place, State: state, BestBefore: &best}).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	add(past, models.BatchInStock, models.PlaceFreezer, 9)
	add(today, models.BatchPlanned, models.PlaceFreezer, 2)
	add(past, models.BatchPlanned, models.PlaceFreezer, 5) // не сделали
	add(past, models.BatchInStock, models.PlaceFridge, 3)
	add(past, models.BatchEaten, models.PlaceFreezer, 4)
	if got := room(); got != nil {
		t.Errorf("кухню не заполняли: %v", got)
	}
	for raw, want := range map[string]any{`{}`: nil, `{"freezer_capacity": 12}`: 1, `{"freezer_capacity": 0}`: 0, `{"freezer_capacity": 11}`: 0} {
		setKitchen(t, s.db, s.o.Org, raw)
		if got := room(); got != want {
			t.Errorf("%s: место на %v, ждали %v", raw, got, want)
		}
	}
}

// P17-AC25: осталось 2 завтрака из 5 — few_recipes; больше двух, ни одного или кухня не заполнена — нет.
func TestFewRecipes(t *testing.T) {
	s := newWareHome(t, "few", noWaffle, true) // вафли (нужна вафельница) и шакшука
	few := func() string { return asJSON(s.draftOf(wareNext)["few_recipes"]) }
	s.build(wareNext, 0)
	line := func(left, hidden int) string {
		return fmt.Sprintf(`[{"dish_type_id":%.0f,"hidden":%d,"left":%d}]`, s.dinner, hidden, left)
	}
	if few() != line(1, 1) {
		t.Errorf("1 и 1: %s", few())
	}
	s.recipeOfType("Каша", "Овсянка — 80 г", uint(s.dinner))
	needWaffle(t, s.db, s.recipeOfType("Венские вафли", "Мука — 100 г", uint(s.dinner)), s.recipeOfType("Льежские вафли", "Мука — 100 г", uint(s.dinner)))
	if few() != line(2, 3) {
		t.Errorf("2 из 5: %s", few())
	}
	s.recipeOfType("Омлет", "Яйца — 3 шт", uint(s.dinner))
	if few() != "null" {
		t.Errorf("осталось 3: %s", few())
	}
	s.db.Model(&models.Recipe{}).Where("organization_id = ? AND id <> ?", s.o.Org, s.shakshuka).Update("needs", kitchen.Needs{{"waffle_maker"}})
	setKitchen(t, s.db, s.o.Org, waffle)
	if few() != "null" {
		t.Errorf("вафельница есть: %s", few())
	}
	s.db.Model(&models.KitchenEquipment{}).Where("organization_id = ?", s.o.Org).Update("filled_at", nil)
	if few() != "null" {
		t.Errorf("кухня не заполнена: %s", few())
	}
}

// Р23 целиком через «Посуду и технику»: сохранили без вафельницы — незакреплённые вафли черновика сменились; отметили
// вафельницу — место, пустое из-за неё, заполнилось. Утверждённая неделя та же, у блюда дня только missing.
func TestKitchenSaveSwapsDrafts(t *testing.T) {
	s := newWareHome(t, "ware-save", waffle, true)
	s.only(s.waffles)
	const later = "2026-11-30"
	approved := s.approve(s.build(wareNext, 0))
	draft := s.build(later, 0)
	draft = s.must("POST", fmt.Sprintf("/week-plans/%.0f/edit", draft["id"]), map[string]any{"version": draft["version"], "action": "pin",
		"slot": slotOf(draft, "2026-12-02")["key"]})
	withNow(t, "2026-11-23T05:00:00Z")
	routines.EnsureDays(s.db, s.o.Org, 6)
	s.db.Model(&models.Recipe{}).Where("id = ?", s.shakshuka).Update("is_active", true)
	missing := func() string {
		return asJSON(objs(findTask(s.dayTasks(s.o, "2026-11-24"), "Завтрак")["dishes"])[0]["missing"])
	}
	same := func(when string) {
		t.Helper()
		if now := s.approvedOf(s.o, wareNext); fmt.Sprint(slots(now)) != fmt.Sprint(slots(approved)) {
			t.Errorf("%s: утверждённая неделя %v → %v", when, slots(approved), slots(now))
		}
	}
	if missing() != "null" {
		t.Fatalf("вафельница есть, а missing %s", missing())
	}

	items := func(l ...string) { s.putKitchen(map[string]any{"items": l}) }
	items("scale")
	after := s.draftOf(later)
	for _, sl := range objs(after["slots"]) {
		want := "Шакшука"
		if sl["pinned"] == true {
			want = "Вафли"
		}
		if sl["recipe_name"] != want {
			t.Errorf("черновик без вафельницы, %v: %v, ждали %s", sl["key"], sl["recipe_name"], want)
		}
	}
	if after["version"] != draft["version"].(float64)+1 {
		t.Errorf("версия черновика %v → %v", draft["version"], after["version"])
	}
	same("без вафельницы")
	if missing() != "[[\"waffle_maker\"]]" {
		t.Errorf("missing в утверждённом дне: %s", missing())
	}

	// Только вафли и вафельницы нет: места пустые; отметили — заполнились.
	s.only(s.waffles)
	empty := s.build(later, after["version"])
	if sl := slotOf(empty, "2026-12-01"); sl["recipe_id"] != nil || hasCode(sl, "no_kitchen_match") == nil {
		t.Fatalf("место не пустое: %v", sl)
	}
	items("scale", "waffle_maker")
	for _, sl := range objs(s.draftOf(later)["slots"]) {
		if sl["recipe_name"] != "Вафли" {
			t.Errorf("вафельница появилась, %v: %v", sl["key"], sl["recipe_name"])
		}
	}
	same("вафельница вернулась")
	if missing() != "null" {
		t.Errorf("missing остался: %s", missing())
	}
}
