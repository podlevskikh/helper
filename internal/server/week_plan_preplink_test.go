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
			if k := slotOf(again, "2026-11-18"); k["recipe_name"] != want || hasCode(k, "dish_changed") != nil {
				t.Errorf("утверждённая неделя: пересборка сдвинула блюдо дня: %v", k)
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

// NEW-09 (PL-W44, W45): меню до закупки — черновик встаёт сам накануне обычной закупки. Дом закупается по пятницам
// утром: следующая неделя утвердится в чт, через 2 часа после сборки (чт 18:00 → 20:00); без флага — пт 18:00.
func TestWeekPlanApproveBeforeShopping(t *testing.T) {
	for _, flag := range []bool{true, false} {
		t.Run(fmt.Sprint("flag ", flag), func(t *testing.T) {
			s := newWP(t, fmt.Sprint("wp-new09-", flag), false)
			if flag {
				defer features.SetPrepLinkHomes(s.o.Org)()
			}
			loc, _ := time.LoadLocation("Asia/Nicosia")
			for _, d := range []int{30, 6, 13} { // пт 30.10, 6.11, 13.11 в 10:30
				m := time.November
				if d == 30 {
					m = time.October
				}
				at := time.Date(2026, m, d, 10, 30, 0, 0, loc)
				s.db.Create(&models.ShoppingList{OrganizationID: s.o.Org, ListDate: at.Format(time.DateOnly), Status: models.ShoppingListClosed,
					ClosedAt: &at, CreatedByUserID: s.o.UserID})
			}
			got := s.weekPlans(s.o, "2026-11-23")
			want, why := "2026-11-19T20:00:00+02:00", "shopping"
			if !flag {
				want, why = "2026-11-20T18:00:00+02:00", "rules"
			}
			if got["auto_approve_at"] != want || got["auto_approve_reason"] != why {
				t.Fatalf("утверждение %v (%v), ждали %s (%s)", got["auto_approve_at"], got["auto_approve_reason"], want, why)
			}
		})
	}
}
