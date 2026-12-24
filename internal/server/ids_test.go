package server

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// SEC-33: номер в адресе — только число, на каждом маршруте с номером.
func TestIDParamsAreNumbers(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("ids")
	h := e.member(o, "helper", "ids")
	recipe := models.Recipe{OrganizationID: o.Org, Name: "Рецепт"}
	e.db.Create(&recipe)
	e.db.Create(&models.MealTime{OrganizationID: o.Org, Name: "Полдник", DefaultTime: "16:00"})

	numeric := map[string]bool{":id": true, ":itemId": true, ":recipe_id": true, ":zone_id": true, ":userId": true, ":orgId": true, ":photo_id": true}
	text := map[string]bool{":date": true, ":index": true, ":provider": true, ":token": true, ":secret": true, "*path": true, "*filepath": true}
	count := func() string {
		out := ""
		for _, tbl := range []string{"recipes", "meal_times", "schedule_tasks", "shopping_lists", "task_categories", "memberships", "dish_types"} {
			var n string
			e.db.Raw("SELECT coalesce(md5(string_agg(t::text, ',' ORDER BY t.id)), '') FROM "+tbl+" t WHERE t.organization_id = ?", o.Org).Scan(&n)
			out += tbl + "=" + n + ";"
		}
		return out
	}
	before := count()
	param := regexp.MustCompile(`[:*][A-Za-z_]+`)
	tested := 0
	for _, rt := range e.r.Routes() {
		for _, p := range param.FindAllString(rt.Path, -1) {
			if !numeric[p] && !text[p] {
				t.Errorf("%s %s: часть %s не описана — номер (middleware.idParams) или текст?", rt.Method, rt.Path, p)
			}
			if !numeric[p] || strings.HasPrefix(rt.Path, "/oauth/requests/") {
				continue
			}
			for _, bad := range []string{"true", "abc", "0", "-1", "+1", "1.0", "1x", " 1", "٣", strings.Repeat("9", 25)} {
				path := param.ReplaceAllStringFunc(rt.Path, func(x string) string {
					switch {
					case x == p:
						return url.PathEscape(bad)
					case x == ":orgId":
						return fmt.Sprint(o.Org)
					case x == ":userId":
						return fmt.Sprint(h.UserID)
					case x == ":index":
						return "0"
					}
					return fmt.Sprint(recipe.ID)
				})
				w := e.do(req{method: rt.Method, path: path, token: o.Token, org: o.Org, body: map[string]any{}})
				tested++
				if w.Code != 404 {
					t.Errorf("%s %s, %s = %q: %d, ждали 404 (%.100s)", rt.Method, rt.Path, p, bad, w.Code, w.Body.String())
				}
			}
		}
	}
	if tested < 500 {
		t.Fatalf("проверено %d — мало", tested)
	}
	if after := count(); after != before {
		t.Errorf("данные изменились:\n%s\n%s", before, after)
	}
	e.expect("обычный номер работает", e.do(req{method: "GET", path: fmt.Sprintf("/admin/api/recipes/%d", recipe.ID), token: o.Token, org: o.Org}), 200)

	// Второй слой: номер 0 (не число) не совпадает ни с одной строкой и не снимает условие.
	if res := e.db.Where("organization_id = ?", o.Org).Delete(&models.MealTime{}, uint(0)); res.Error != nil || res.RowsAffected != 0 {
		t.Errorf("номер 0: затронуто %d строк, %v", res.RowsAffected, res.Error)
	}
	if err := e.db.Where("organization_id = ?", o.Org).First(&models.Recipe{}, uint(0)).Error; err == nil {
		t.Error("номер 0 нашёл строку")
	}
}

// SEC-33: обработчики не берут номер строкой (middleware.ID или разбор числа).
func TestHandlersParseIDs(t *testing.T) {
	raw := regexp.MustCompile(`c\.Param\("(id|itemId|recipe_id|zone_id|userId)"\)`)
	for _, dir := range []string{"handlers", "oauth", "mcpserver"} {
		files, _ := filepath.Glob(filepath.Join("..", dir, "*.go"))
		for _, f := range files {
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for i, line := range strings.Split(string(src), "\n") {
				if raw.MatchString(line) && !strings.Contains(line, "strconv.ParseUint(") && !strings.Contains(line, "First(&req)") {
					t.Errorf("%s:%d: номер строкой: %s", f, i+1, strings.TrimSpace(line))
				}
			}
		}
	}
}

// SEC-34: вложенные строки в теле рецепта и приёма пищи не пишутся и не связываются: ни в чужом доме, ни в своём.
func TestNestedRowsInBodyIgnored(t *testing.T) {
	e := newEnv(t, 1000)
	a, b := e.owner("nestA"), e.owner("nestB")
	recipe := models.Recipe{OrganizationID: a.Org, Name: "Рецепт А", Ingredients: "тайна"}
	e.db.Create(&recipe)
	meal := models.MealTime{OrganizationID: a.Org, Name: "Приём А", DefaultTime: "13:00"}
	e.db.Create(&meal)
	own := models.MealTime{OrganizationID: b.Org, Name: "Приём Б", DefaultTime: "13:00"}
	e.db.Create(&own)
	rows := func() (n int64) {
		e.db.Raw(`SELECT (SELECT count(*) FROM recipes WHERE organization_id = @o) + (SELECT count(*) FROM meal_times WHERE organization_id = @o)
			+ (SELECT count(*) FROM recipe_meal_times WHERE recipe_id = @r OR meal_time_id = @m)`,
			map[string]any{"o": a.Org, "r": recipe.ID, "m": meal.ID}).Scan(&n)
		return n
	}
	before := rows()
	nested := func(key string, id uint, name string) []map[string]any {
		return []map[string]any{{"id": id, "name": name, "organization_id": a.Org, "default_time": "13:00"}, {"name": key, "organization_id": a.Org, "default_time": "13:00"}}
	}
	e.expect("новый приём пищи", e.do(req{method: "POST", path: "/admin/api/mealtimes", token: b.Token, org: b.Org, body: map[string]any{
		"name": "Новый", "default_time": "10:00", "recipes": nested("r", recipe.ID, "x")}}), 201)
	e.expect("правка приёма пищи", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/mealtimes/%d", own.ID), token: b.Token, org: b.Org, body: map[string]any{
		"name": "Приём Б", "default_time": "13:00", "recipes": nested("r", recipe.ID, "x")}}), 200)
	w := e.do(req{method: "POST", path: "/admin/api/recipes", token: b.Token, org: b.Org, body: map[string]any{
		"id": recipe.ID, "name": "Новый рецепт", "family_member": "all", "meal_times": nested("m", meal.ID, "x"), "meal_time_ids": []uint{own.ID, meal.ID}}})
	e.expect("новый рецепт", w, 201)
	if mt, _ := e.json(w)["meal_times"].([]any); len(mt) != 1 {
		t.Errorf("свой приём пищи связан, чужой — нет: %v", mt)
	}
	if after := rows(); after != before {
		t.Errorf("дом А: было %d, стало %d", before, after)
	}
	w = e.do(req{method: "GET", path: "/admin/api/mealtimes", token: b.Token, org: b.Org})
	if strings.Contains(w.Body.String(), "тайна") || strings.Contains(w.Body.String(), "Рецепт А") {
		t.Error("рецепт чужого дома виден")
	}
}
