package server

import (
	"fmt"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
)

// hasCode — параметры причины code у слота (nil — причины нет).
func hasCode(sl map[string]any, code string) map[string]any {
	for _, r := range objs(sl["reasons"]) {
		if r["code"] == code {
			if p, ok := r["params"].(map[string]any); ok {
				return p
			}
			return map[string]any{}
		}
	}
	return nil
}

// CR-02 (PL-W10…W12): в неутверждённой неделе дома с флагом блюдо «уже в дне» — обычный кандидат: держится, пока нет
// лучше; сменилось — причина dish_changed, после утверждения день получает блюдо плана (а не закрепляет старое). Без
// флага и в утверждённой неделе — как было: блюдо дня закреплено.
func TestWeekPlanShownMovableInDraft(t *testing.T) {
	for _, flag := range []bool{true, false} {
		t.Run(fmt.Sprint("flag=", flag), func(t *testing.T) {
			s := newWP(t, fmt.Sprint("wp-cr02-", flag), false)
			if flag {
				defer features.SetPrepLinkHomes(s.o.Org)()
			}
			_, bad := s.dinnerOn("2026-11-18")
			_, keep := s.dinnerOn("2026-11-19")
			if bad == "" || keep == "" || bad == keep {
				t.Fatalf("дни до автоплана: %q, %q", bad, keep)
			}
			// Блюдо 18-го оценили на 1★: подбор такое не ставит — план с флагом его сменит.
			if err := s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name = ?", s.o.Org, bad).Update("rating", 1).Error; err != nil {
				t.Fatal(err)
			}
			p := s.build("2026-11-16", 0)
			sl := slotOf(p, "2026-11-18")
			if flag {
				ch := hasCode(sl, "dish_changed")
				if sl["recipe_name"] == bad || ch == nil || ch["from_recipe_name"] != bad || sl["fixed"] == true {
					t.Fatalf("черновик с флагом: блюдо дня %q не сменилось: %v", bad, sl)
				}
			} else if sl["recipe_name"] != bad || hasCode(sl, "dish_changed") != nil {
				t.Fatalf("без флага блюдо дня сменилось: %v", sl)
			}
			if k := slotOf(p, "2026-11-19"); k["recipe_name"] != keep || hasCode(k, "in_day") == nil {
				t.Errorf("блюдо без причины менять сменилось: %v", k)
			}
			a := s.approve(p)
			if a["needs_rebuild"] != false {
				t.Fatalf("после утверждения «нужно пересобрать»: %v", a["rebuild"])
			}
			want := slotOf(a, "2026-11-18")["recipe_name"]
			if _, got := s.dinnerOn("2026-11-18"); got != want {
				t.Errorf("день после утверждения: %q, в плане %v", got, want)
			}
			if sl := slotOf(a, "2026-11-18"); sl["pinned"] == true {
				t.Errorf("смену плана закрепили как правку человека: %v", sl)
			}
			// Утверждённая неделя: пересборка блюда дня больше не двигает.
			again := s.build("2026-11-16", a["version"])
			if k := slotOf(again, "2026-11-18"); k["recipe_name"] != want {
				t.Errorf("утверждённая неделя: пересборка сдвинула блюдо дня: %v", k)
			}
			if !flag {
				return
			}
			// Человек вернул в день старое блюдо: это её правка (pin), сверка не меняет его обратно на блюдо плана.
			task, _ := s.dinnerOn("2026-11-18")
			var from, to uint
			s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name = ?", s.o.Org, want).Pluck("id", &from)
			s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name = ?", s.o.Org, bad).Pluck("id", &to)
			s.swap(task, from, to)
			if _, now := s.dinnerOn("2026-11-18"); now != bad {
				t.Fatalf("вернула %q, в дне %q", bad, now)
			}
			if sl := slotOf(s.plan(a["id"]), "2026-11-18"); sl["recipe_name"] != bad || sl["pinned"] != true {
				t.Errorf("возврат старого блюда не закреплён как правка человека: %v", sl)
			}
		})
	}
}

// packDates — даты слотов плана, которые берут пакет id.
func packDates(p map[string]any, id uint) []string {
	var out []string
	for _, sl := range objs(p["slots"]) {
		src, _ := sl["source"].(map[string]any)
		if src["kind"] == "pack" && src["pack_id"] == float64(id) {
			out = append(out, fmt.Sprint(sl["key"].(map[string]any)["date"]))
		}
	}
	return out
}

// CR-06 (PL-W20, W26): с флагом заготовка из морозилки встаёт в обычный ужин (не «Из запаса»), одна заготовка — только
// в одной неделе; утверждение ставит её в день.
func TestWeekPlanFreezerPackAnyMeal(t *testing.T) {
	s := newWP(t, "wp-cr06", true)
	defer features.SetPrepLinkHomes(s.o.Org)()
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "fresh_dinners": 0})
	var kotl models.Recipe
	s.db.Where("organization_id = ? AND name = ?", s.o.Org, "Котлеты").First(&kotl)
	s.freezable(kotl.ID)
	id := s.addPack(kotl.ID, "freezer", map[string]any{"servings_half": 4})
	p := s.build("2026-11-16", 0)
	got := packDates(p, id)
	if len(got) != 1 {
		t.Fatalf("заготовка не встала в ужин: %v", slots(p))
	}
	// Прошлая утверждённая неделя, где заготовка когда-то стояла (еду потом сменили руками): заготовку не держит.
	old := models.WeekPlan{OrganizationID: s.o.Org, Week: time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC), State: models.PlanApproved, BuiltAt: time.Now()}
	if err := s.db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&models.WeekPlanSlot{WeekPlanID: old.ID, RoutineID: 1, Date: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC),
		Time: "19:00", Source: "pack", PackID: &id}).Error; err != nil {
		t.Fatal(err)
	}
	if p = s.build("2026-11-16", p["version"]); len(packDates(p, id)) != 1 {
		t.Fatalf("заготовку держит прошлая неделя: %v", packDates(p, id))
	}
	got = packDates(p, id)
	if next := s.build("2026-11-23", 0); len(packDates(next, id)) != 0 {
		t.Fatalf("одна заготовка в двух неделях: %v", packDates(next, id))
	}
	a := s.approve(p)
	if a["needs_rebuild"] != false {
		t.Fatalf("после утверждения «нужно пересобрать»: %v", a["rebuild"])
	}
	if _, dish := s.dinnerOn(got[0]); dish != "Котлеты" {
		t.Errorf("ужин %s: %q, в плане заготовка", got[0], dish)
	}
}

// CR-16 (PL-W33, W35): готовка впрок в сб кормит пн–вт следующей недели — её план видит прошлый день готовки впрок;
// неделя с этой готовкой просит утвердить следующую, пока та не утверждена.
func TestWeekPlanPrepFromLastWeek(t *testing.T) {
	s := newWP(t, "wp-cr16", true)
	defer features.SetPrepLinkHomes(s.o.Org)()
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "fresh_dinners": 0})
	s.db.Model(&models.Recipe{}).Where("organization_id = ?", s.o.Org).Updates(map[string]any{"fridge_days": 3, "keeps_days": 3})
	s.prepRoutine(6)
	this := s.build("2026-11-16", 0)
	warned := func(p map[string]any) bool {
		for _, w := range objs(p["warnings"]) {
			if w["code"] == "approve_for_fridge_food" {
				return true
			}
		}
		return false
	}
	if !warned(this) {
		t.Fatalf("нет «Утвердите меню…»: %v", this["warnings"])
	}
	next := s.build("2026-11-23", 0)
	fed := map[string]bool{}
	for _, c := range objs(next["cooks"]) {
		if c["date"] == "2026-11-21" && c["slot"] == nil {
			for _, part := range objs(c["parts"]) {
				fed[fmt.Sprint(part["slot"].(map[string]any)["date"])] = true
			}
		}
	}
	if !fed["2026-11-23"] || fed["2026-11-25"] {
		t.Fatalf("готовка впрок сб 21.11 кормит %v, ждали пн–вт", fed)
	}
	if a := s.approve(next); a["needs_rebuild"] != false {
		t.Errorf("после утверждения «нужно пересобрать»: %v", a["rebuild"])
	}
	if again := s.plan(this["id"]); warned(again) {
		t.Errorf("следующая неделя утверждена, а строка осталась: %v", again["warnings"])
	}
}

// NEW-09 (PL-W44…W47): меню до закупки — черновик встаёт сам накануне обычной закупки, но у владелицы всегда есть ночь:
// не раньше 09:00 утра после сборки (пересборка руками отодвигает срок). История походов — до сборки недели по
// расписанию (чт 18:00), поэтому поход после неё срок уже собранной недели раньше не сдвигает. Без флага — пт 18:00.
func TestWeekPlanApproveBeforeShopping(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Nicosia")
	at := func(m time.Month, d, h, min int) time.Time { return time.Date(2026, m, d, h, min, 0, 0, loc) }
	fridays := []time.Time{at(time.October, 30, 10, 30), at(time.November, 6, 10, 30), at(time.November, 13, 10, 30)}
	for _, c := range []struct {
		name    string
		flag    bool
		trips   []time.Time
		builtAt time.Time // пересобран руками в это время (нулевое — черновика нет)
		want    string
		why     string
	}{
		{"закупка по пятницам: пт 09:00, а не чт 20:00", true, fridays, time.Time{}, "2026-11-20T09:00:00+02:00", "shopping"},
		{"пересобрали в пт 10:00: срок отодвинулся", true, fridays, at(time.November, 20, 10, 0), "2026-11-20T18:00:00+02:00", "rules"},
		{"поход в пт после сборки срок раньше не сдвигает", true, []time.Time{at(time.October, 31, 11, 0), at(time.November, 7, 11, 0),
			at(time.November, 13, 10, 30), at(time.November, 20, 10, 30)}, time.Time{}, "2026-11-20T18:00:00+02:00", "rules"},
		{"без флага", false, fridays, time.Time{}, "2026-11-20T18:00:00+02:00", "rules"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newWP(t, "wp-new09", false)
			if c.flag {
				defer features.SetPrepLinkHomes(s.o.Org)()
			}
			for _, tr := range c.trips {
				tr := tr
				s.db.Create(&models.ShoppingList{OrganizationID: s.o.Org, ListDate: tr.Format(time.DateOnly), Status: models.ShoppingListClosed,
					ClosedAt: &tr, CreatedByUserID: s.o.UserID})
			}
			if !c.builtAt.IsZero() {
				s.build("2026-11-23", 0)
				s.db.Model(&models.WeekPlan{}).Where("organization_id = ?", s.o.Org).Update("built_at", c.builtAt)
			}
			got := s.weekPlans(s.o, "2026-11-23")
			if got["auto_approve_at"] != c.want || got["auto_approve_reason"] != c.why {
				t.Fatalf("утверждение %v (%v), ждали %s (%s)", got["auto_approve_at"], got["auto_approve_reason"], c.want, c.why)
			}
		})
	}
}
