package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
)

// MIG-09: проверка планов перед релизом (plans.Audit, cmd/plancheck в release-check.sh). Как на проде 12.12.2026:
// у недели 23.11 утверждённый план и черновик, ужин 24.11 поправили в дне, рецепты ужина 28.11 убраны оценкой 1 в обход
// чистки (как миграция, после которой план не заменили). Чистая неделя — без проблем; с убранными рецептами — дом, план
// и слот, без названий. Что «Снять» в таком плане падает plan_invalid (500 на проде), тест не требует: срочная правка
// 12.12 учит правку заменять убранное, а убранный рецепт в плане остаётся проблемой — его должна была заменить чистка.
func TestPlanAudit(t *testing.T) {
	s := newWP(t, "plan-audit", false)
	org := s.o.Org
	approved := s.approve(s.build("2026-11-23", 0))
	draft := s.build("2026-11-23", approved["version"])

	n, problems, err := plans.Audit(s.db, org)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || len(problems) != 0 {
		t.Fatalf("чистые планы: проверено %d, проблемы %v", n, problems)
	}

	withNow(t, "2026-11-20T07:00:00Z")
	task, was := s.dinnerOn("2026-11-24")
	s.swap(task, s.recipeID(was), s.other(was))
	var gone []uint
	for _, p := range []map[string]any{approved, draft} {
		gone = append(gone, s.recipeID(slotOf(p, "2026-11-28")["recipe_name"]))
	}
	s.db.Model(&models.Recipe{}).Where("id IN ?", gone).Updates(map[string]any{"is_active": false, "removed_reason": "rating",
		"rating": 1, "removed_at": clock.Now()})

	versions := func() []int {
		var v []int
		s.db.Model(&models.WeekPlan{}).Where("organization_id = ?", org).Order("id").Pluck("version", &v)
		return v
	}
	before := versions()
	n, problems, err = plans.Audit(s.db, org)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("проверено планов: %d", n)
	}
	out := fmt.Sprint(problems)
	for _, p := range []map[string]any{approved, draft} {
		if !strings.Contains(out, fmt.Sprintf("план %.0f ", p["id"])) {
			t.Errorf("нет плана %v в проблемах: %s", p["id"], out)
		}
	}
	if !strings.Contains(out, "убран из дома") || !strings.Contains(out, "/2026-11-28/") {
		t.Errorf("нет слота 28.11 с убранным рецептом: %s", out)
	}
	for _, id := range gone {
		if name := s.recipeRow(id).Name; strings.Contains(out, name) {
			t.Errorf("в выводе название рецепта %q: %s", name, out)
		}
	}
	if after := versions(); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("проверка что-то записала (пробные правки не откатились): версии %v → %v", before, after)
	}
}
