package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// WP-63, WP-64 (исправление проверки меню, 12.12): неделя, чьи дни уже заведены. Черновик поверх утверждённого
// плана: замена слота в заведённом дне меняет блюдо дня сразу (без 409 in_day) и закрепляет слот; повторная замена
// идёт от нового блюда; правки в днях после сборки черновика не мешают утвердить его (без plan_stale).
func TestWeekPlanEditInDay(t *testing.T) {
	s := newWP(t, "wp-inday", false)
	p := s.approve(s.build("2026-11-16", 0))
	d := s.draftBeside("2026-11-16", p) // черновик поверх утверждённого («Обновить меню», с новой едой: CR-20)
	if d["state"] != "draft" {
		t.Fatalf("черновик: %v", d["state"])
	}
	id := func(name string) uint {
		var x uint
		s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name = ?", s.o.Org, name).Pluck("id", &x)
		return x
	}
	other := func(not ...string) string {
		for _, n := range []string{"Суп", "Плов", "Рагу", "Паста", "Котлеты"} {
			ok := true
			for _, x := range not {
				if x == n {
					ok = false
				}
			}
			if ok {
				return n
			}
		}
		return ""
	}
	// Замена в черновике, день 18-го заведён: блюдо дня меняется сразу.
	_, was := s.dinnerOn("2026-11-18")
	to := other(was)
	e := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/edit", d["id"]), map[string]any{"version": d["version"], "action": "replace",
		"slot": slotOf(d, "2026-11-18")["key"], "recipe_id": id(to)})
	if e["_code"] != 200 {
		t.Fatalf("замена в заведённом дне: %v", e)
	}
	if _, now := s.dinnerOn("2026-11-18"); now != to {
		t.Errorf("в дне %q, ждали %q", now, to)
	}
	if sl := slotOf(e, "2026-11-18"); sl["recipe_name"] != to || sl["pinned"] != true {
		t.Errorf("слот после замены: %v", sl)
	}
	// Повторная замена (⟳ ещё раз) — от нового блюда, без «Вернуть».
	to2 := other(was, to)
	e2 := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/edit", d["id"]), map[string]any{"version": e["version"], "action": "replace",
		"slot": slotOf(e, "2026-11-18")["key"], "recipe_id": id(to2)})
	if e2["_code"] != 200 {
		t.Fatalf("повторная замена: %v", e2)
	}
	if _, now := s.dinnerOn("2026-11-18"); now != to2 {
		t.Errorf("повторная замена: в дне %q, ждали %q", now, to2)
	}
	// «Вернуть» — назад к исходному блюду дня: замены в дне больше нет.
	e3 := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/edit", d["id"]), map[string]any{"version": e2["version"], "action": "replace",
		"slot": slotOf(e2, "2026-11-18")["key"], "recipe_id": id(was)})
	if e3["_code"] != 200 {
		t.Fatalf("вернуть: %v", e3)
	}
	task, now := s.dinnerOn("2026-11-18")
	var swaps int64
	s.db.Model(&models.MealSwap{}).Where("task_id = ?", task).Count(&swaps)
	if now != was || swaps != 0 {
		t.Errorf("вернуть: в дне %q (было %q), замен %d", now, was, swaps)
	}
	// Правка в дне руками после сборки черновика — черновик всё равно утверждается, правка остаётся.
	t19, w19 := s.dinnerOn("2026-11-19")
	to19 := other(w19)
	s.swap(t19, id(w19), id(to19))
	a := s.api(s.o, "POST", fmt.Sprintf("/week-plans/%.0f/approve", d["id"]), map[string]any{"version": e3["version"]})
	if a["_code"] != 200 {
		t.Fatalf("утвердить после правки в дне: %v", a)
	}
	if _, now := s.dinnerOn("2026-11-19"); now != to19 {
		t.Errorf("утверждение отменило правку дня: %q, ждали %q", now, to19)
	}
	if sl := slotOf(a, "2026-11-19"); sl["recipe_name"] != to19 {
		t.Errorf("план после утверждения: %v", sl)
	}
	if a["needs_rebuild"] != false {
		t.Errorf("после утверждения «нужно пересобрать»: %v", a["rebuild"])
	}
}
