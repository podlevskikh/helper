package server

import (
	"fmt"
	"strings"
	"testing"
)

// MCP-65: своя запись инструмента меню после вызова приложения не прошла (закрепить порции, снять закрепление) —
// ИИ-приложение получает server_error, а не «готово»; текст базы наружу не уходит.
func TestMCPMenuWriteErrors(t *testing.T) {
	x := newMCPHome(t, "mcpMenuErr", "kitchen")
	dt := x.dishType(x.o, "Обед")
	x.expect("рецепт", x.do(req{method: "POST", path: "/admin/api/recipes", token: x.o.Token, org: x.o.Org, body: map[string]any{"name": "Борщ",
		"ingredients": "Свёкла — 80 г", "servings": 1, "dish_type_id": dt}}), 201)
	x.expect("обед", x.do(req{method: "POST", path: "/admin/api/routines", token: x.o.Token, org: x.o.Org, body: map[string]any{"kind": "food", "title": "Обед",
		"repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7}, "time_mode": "exact", "times": []string{"23:30"},
		"assigned_to_user_id": x.h.UserID, "dishes": []map[string]any{{"dish_type_id": dt, "servings": 2}}}}), 201)
	servings := func(n int) map[string]any {
		m := x.ok("get_menu", map[string]any{"from": x.day(0), "days": 7})["meals"].([]any)[1].(map[string]any)
		return map[string]any{"task_id": m["task_id"], "version": m["version"], "servings": n}
	}

	// Сбой записи в meal_pins этого дома — и на вставку (закрепить), и на удаление (снять).
	fn := "fail_pin_" + uniq()
	if err := x.db.Exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF (CASE WHEN TG_OP = 'DELETE' THEN OLD.organization_id ELSE NEW.organization_id END) = %d THEN
				RAISE EXCEPTION 'injected failure in %s';
			END IF;
			RETURN CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
		END $$`, fn, x.o.Org, fn)).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		x.db.Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON meal_pins", fn))
		x.db.Exec(fmt.Sprintf("DROP FUNCTION IF EXISTS %s()", fn))
	})
	failing := func(on bool) {
		t.Helper()
		q := fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON meal_pins", fn)
		if on {
			q = fmt.Sprintf("CREATE TRIGGER %s BEFORE INSERT OR DELETE ON meal_pins FOR EACH ROW EXECUTE FUNCTION %s()", fn, fn)
		}
		if err := x.db.Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}

	failing(true)
	txt, isErr := x.tool(x.tok, "set_servings", servings(5))
	if !isErr || !strings.Contains(txt, `"server_error"`) || strings.Contains(txt, "injected") {
		t.Errorf("закрепить не вышло — ждали server_error без текста базы: %v %s", isErr, txt)
	}

	failing(false)
	x.ok("set_servings", servings(4))
	failing(true)
	x.fail("server_error", "set_servings", servings(0)) // «как обычно» — снять закрепление не вышло
}
