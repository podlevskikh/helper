package server

import (
	"fmt"
	"strings"
	"testing"
)

// ROLE-02: матрица «маршрут × роль» на настоящем роутере. Падает, если у нового маршрута нет строки в матрице.
//
// Политики:
//   public  — без входа;
//   auth    — любой вошедший, без дома;
//   member  — любой участник дома (owner, admin, manager, helper);
//   иначе — список ролей, которым маршрут разрешён.
// Разрешено = ответ не 401/403. Запрещено участнику = ровно 403. Без входа = ровно 401.
// Чужой дом (X-Org-Id дома, где человек не участник) = ровно 403.

var (
	all       = []string{"owner", "admin", "manager", "helper"}
	schedule  = []string{"owner", "admin", "manager"}
	team      = []string{"owner", "admin"}
	recipes   = []string{"owner", "admin"}
	settings  = []string{"owner", "admin"}
	ownerOnly = []string{"owner"}
)

type policy struct {
	kind  string // public | auth | org
	roles []string
}

func pub() policy           { return policy{kind: "public"} }
func authOnly() policy      { return policy{kind: "auth"} }
func org(r []string) policy { return policy{kind: "org", roles: r} }

var routePolicy = map[string]policy{
	// без входа
	"POST /auth/register": pub(), "POST /auth/login": pub(), "POST /auth/refresh": pub(), "POST /auth/logout": pub(),
	"POST /auth/password/forgot": pub(), "POST /auth/password/reset": pub(),
	"GET /system/sealing-key": pub(), "GET /invites/:token": pub(), "POST /invites/:token/accept": pub(), "POST /invites/:token/join": authOnly(),
	"GET /healthz": pub(), "GET /version": pub(),
	"GET /app": pub(), "GET /app/*path": pub(), "HEAD /app/*path": pub(),
	"GET /": pub(), "HEAD /": pub(), "GET /en": pub(), "GET /en/": pub(), "GET /site/*path": pub(), "HEAD /site/*path": pub(),
	"GET /robots.txt": pub(), "GET /sitemap.xml": pub(), "GET /favicon.ico": pub(), // лендинг
	"HEAD /en": pub(), "HEAD /en/": pub(), "HEAD /robots.txt": pub(), "HEAD /sitemap.xml": pub(),
	"GET /llms.txt": pub(), "HEAD /llms.txt": pub(), // справка для ИИ-ассистентов
	// анкета helperday.app/tool: страница, счётчик без людей, подписка по ссылке из письма (токен в ссылке)
	"GET /tool": pub(), "HEAD /tool": pub(), "GET /tool/": pub(), "HEAD /tool/": pub(), "POST /tool/event": pub(), "POST /tool/subscribe": pub(),
	"GET /tool/confirm": pub(), "GET /tool/unsubscribe": pub(), "POST /tool/unsubscribe": pub(),
	// кнопка «Да, готово» в уведомлении: право — одноразовый токен из пуша (handlers/notify_done.go)
	"POST /notify/done":                 pub(),
	"GET /yandex_845a191336ad7b04.html": pub(), "HEAD /yandex_845a191336ad7b04.html": pub(), // подтверждение прав в Яндекс Вебмастере
	"GET /admin2/": pub(), "GET /helper2/": pub(), "GET /admin/": pub(), "GET /helper/": pub(),
	"GET /static/*filepath": pub(), "HEAD /static/*filepath": pub(), "GET /static2/*filepath": pub(), "HEAD /static2/*filepath": pub(),
	// вошедший, без дома
	"GET /auth/me": authOnly(), "PATCH /auth/me": authOnly(), "DELETE /auth/me": authOnly(), "GET /auth/me/homes": authOnly(), "POST /auth/password": authOnly(), "POST /auth/email": authOnly(), "GET /auth/email": authOnly(), "DELETE /auth/email": authOnly(),
	"POST /auth/email/resend": authOnly(), "POST /auth/email/check": pub(), "POST /auth/email/confirm": pub(), "POST /auth/email/cancel": pub(), "POST /auth/email/revert": pub(),
	// Вход через Apple, Google и код из письма
	"GET /auth/providers": pub(), "POST /auth/nonce": pub(), "POST /auth/social/:provider": pub(), "POST /auth/apple/callback": pub(),
	"POST /auth/code": pub(), "POST /auth/code/verify": pub(), "POST /auth/ticket/signup": pub(), "POST /auth/ticket/link": pub(),
	// Вход на сайт по QR: сайт без входа (секрет опроса — в заголовке), подтверждает вошедшее приложение
	"POST /auth/qr": pub(), "GET /auth/qr/:id": pub(), "POST /auth/qr/scan": authOnly(), "POST /auth/qr/approve": authOnly(), "POST /auth/qr/decline": authOnly(),
	"GET /auth/methods": authOnly(), "POST /auth/methods/:provider": authOnly(), "DELETE /auth/methods/:provider": authOnly(),
	"POST /auth/reauth/social/:provider": authOnly(), "POST /auth/reauth/code": authOnly(), "POST /auth/reauth/password": authOnly(), "POST /auth/reauth/code/verify": authOnly(),
	"GET /me/web-push": authOnly(), "POST /me/devices": authOnly(), "DELETE /me/devices/:token": authOnly(),
	// Коннектор для Claude: OAuth (публичные точки — по стандарту), согласие и «Подключения» — после входа; /mcp — по OAuth-токену.
	"GET /.well-known/oauth-protected-resource": pub(), "GET /.well-known/oauth-protected-resource/mcp": pub(),
	"GET /.well-known/apple-app-site-association": pub(), // универсальные ссылки iOS
	"GET /.well-known/change-password":            pub(), // «Сменить пароль» в менеджерах паролей → «Забыли пароль?»
	"GET /.well-known/oauth-authorization-server": pub(), "POST /oauth/register": pub(), "GET /oauth/authorize": pub(),
	"POST /oauth/token": pub(), "POST /oauth/revoke": pub(), "GET /oauth/requests/:id": authOnly(), "POST /oauth/requests/:id/decision": authOnly(), "POST /oauth/requests/:id/release": authOnly(),
	"GET /me/connections": authOnly(), "DELETE /me/connections/:id": authOnly(), "PUT /me/connections/:id/rights": authOnly(),
	"POST /mcp": authOnly(), "GET /mcp": authOnly(), "DELETE /mcp": authOnly(), "POST /me/client-errors": authOnly(), "POST /me/feedback": authOnly(),
	"GET /me/support": authOnly(), "GET /me/support/thread": authOnly(), "POST /me/support/messages": authOnly(), "POST /me/support/photos": authOnly(), "POST /me/support/seen": authOnly(),
	"POST /telegram/support/:secret": pub(), // право — секрет в адресе и в заголовке
	// дом
	"POST /orgs": authOnly(), "PATCH /orgs/:orgId": org(settings),
	"POST /orgs/:orgId/invites": org(team), "GET /orgs/:orgId/members": org(schedule),
	"POST /orgs/:orgId/plan": org(recipes), "POST /events": authOnly(), "POST /auth/attribution": authOnly(), // онбординг: manage_routines + manage_recipes; события без личных данных
	"PATCH /orgs/:orgId/members/:userId": org(team), "DELETE /orgs/:orgId/members/:userId": org(team),
	"POST /orgs/:orgId/leave": org(all), "POST /orgs/:orgId/transfer-ownership": org(ownerOnly),
	"GET /orgs/:orgId/invites": org(team), "GET /orgs/:orgId/invites/history": org(team), "DELETE /orgs/:orgId/invites/:id": org(team), "PATCH /orgs/:orgId/invites/:id": org(team),
	"POST /auth/password/reset/check":                    pub(),
	"GET /orgs/:orgId/calendar":                          org(all),
	"GET /orgs/:orgId/members/:userId/schedule-settings": org(team), "PATCH /orgs/:orgId/members/:userId/schedule-settings": org(team), "POST /orgs/:orgId/members/:userId/day-setup/hide": org(team),
	"GET /orgs/:orgId/members/:userId/day-overrides": org(team), "POST /orgs/:orgId/members/:userId/day-overrides": org(team), "DELETE /orgs/:orgId/members/:userId/day-overrides/:id": org(team),
	"GET /orgs/:orgId/task-categories": org(all), "POST /orgs/:orgId/task-categories": org(settings),
	"PUT /orgs/:orgId/task-categories/:id": org(settings), "DELETE /orgs/:orgId/task-categories/:id": org(settings),
	"GET /orgs/:orgId/settings": org(all), "PUT /orgs/:orgId/settings": org(settings),
	"GET /orgs/:orgId/notification-prefs": org(all), "PUT /orgs/:orgId/notification-prefs": org(all),
	"POST /orgs/:orgId/notification-prefs/test": org(all),

	"GET /admin/api/recipes": org(all), "GET /admin/api/recipes/:id": org(all),
	"POST /admin/api/recipes": org(recipes), "PUT /admin/api/recipes/:id": org(all), "DELETE /admin/api/recipes/:id": org(recipes), "PUT /admin/api/recipes/:id/rating": org(recipes), // оценка — одна, у того, кто ведёт дом
	// Убранные рецепты и «Поправить» (recipe-cleanup): только тот, кто ведёт дом.
	"GET /admin/api/recipes/:id/menu-use": org(recipes), "POST /admin/api/recipes/:id/remove": org(recipes),
	"POST /admin/api/recipes/:id/restore": org(recipes), "POST /admin/api/recipes/:id/fix-done": org(recipes),
	"GET /admin/api/recipe-links": org(recipes), "POST /admin/api/recipe-links": org(recipes), "POST /admin/api/recipe-links/save": org(recipes),
	"GET /admin/api/recipe-imports": org(recipes), "POST /admin/api/recipe-imports": org(recipes), "POST /admin/api/recipe-imports/csv": org(recipes), "DELETE /admin/api/recipe-imports/:id": org(recipes),
	// фото готового блюда — любой участник, как правка рецепта
	"POST /admin/api/recipes/:id/photos/uploads": org(all), "POST /admin/api/recipes/:id/photos": org(all), "DELETE /admin/api/recipes/:id/photos/:photo_id": org(all),
	"GET /admin/api/recipe-changes": org(team), // журнал рецептов (RT-69): manage_routines
	"GET /admin/api/mealtimes":      org(all), "GET /admin/api/mealtimes/:id": org(all),
	"POST /admin/api/mealtimes": org(schedule), "PUT /admin/api/mealtimes/:id": org(schedule), "DELETE /admin/api/mealtimes/:id": org(schedule),
	"GET /admin/api/zones": org(all), "GET /admin/api/zones/:id": org(all),
	"POST /admin/api/zones": org(schedule), "PUT /admin/api/zones/:id": org(schedule), "DELETE /admin/api/zones/:id": org(schedule),
	"GET /admin/api/childcare": org(all), "GET /admin/api/childcare/:id": org(all),
	"POST /admin/api/childcare": org(schedule), "PUT /admin/api/childcare/:id": org(schedule), "DELETE /admin/api/childcare/:id": org(schedule),
	"GET /admin/api/tasks/:id": org(all), "PUT /admin/api/tasks/:id": org(schedule),
	"POST /admin/api/tasks/:id/recipes": org(schedule), "DELETE /admin/api/tasks/:id/recipes/:recipe_id": org(schedule),
	"PUT /admin/api/tasks/:id/day-decision": org(schedule),
	"PUT /admin/api/tasks/:id/servings":     org(schedule), "POST /admin/api/tasks/:id/swap": org(schedule),
	"POST /admin/api/tasks/:id/swap/undo": org(schedule),
	"GET /admin/api/tasks/:id/batch-days": org(schedule), "PUT /admin/api/tasks/:id/batch": org(schedule),
	"DELETE /admin/api/batches/:id": org(schedule), "POST /admin/api/batches/:id/answer": org(all),
	// Запас (задача 06): видят все; положить и закрыть пакет — manage_stock (и помощник); в еду — manage_schedule.
	"GET /admin/api/stock": org(all), "POST /admin/api/stock": org(all), "POST /admin/api/stock/:id/close": org(all),
	"POST /admin/api/stock/:id/left": org(all), // «Осталось N» (CR-09): manage_stock, как закрыть пакет
	"PUT /admin/api/stock/:id/type":  org(all), // тип и роль готовой еды (NEW-06): manage_stock
	"GET /admin/api/stock/:id/meals": org(schedule), "PUT /admin/api/stock/:id/meal": org(schedule), "GET /admin/api/tasks/:id/packs": org(schedule),
	// День заготовки (07): видят и отмечают все (помощник — свой день); готовки задумывает manage_schedule.
	"GET /admin/api/tasks/:id/prep": org(all), "GET /admin/api/tasks/:id/prep/meals": org(schedule), "POST /admin/api/tasks/:id/prep/cooks": org(schedule),
	"DELETE /admin/api/prep-cooks/:id": org(schedule), "POST /admin/api/prep-cooks/:id/done": org(all), "DELETE /admin/api/prep-cooks/:id/done": org(all),
	// Еда без лишнего (CR-08): «Вышло меньше / больше» — все, кто видит еду готовки (помощник тоже).
	"GET /admin/api/cooks/:id/yield": org(all), "POST /admin/api/cooks/:id/yield": org(all),
	"POST /admin/api/cooks/:id/left":       org(all),                                               // «Осталось N» у готовки (NEW-03)
	"POST /admin/api/cooks/:id/yield/undo": org(all), "POST /admin/api/stock/:id/reopen": org(all), // «Вернуть» (X1–X4, A5)
	// «Не сделано» (NEW-08): отметить и снять — все, кто видит задачу; выбрать вариант — manage_schedule.
	"POST /admin/api/cooks/:id/not-done": org(all), "DELETE /admin/api/cooks/:id/not-done": org(all),
	"POST /admin/api/cooks/:id/not-done/choice": org(schedule),
	// «Дома» (задача 13): видят и правят все (помощник тоже); подсказка перед заменой — manage_schedule.
	// План недели (задача 09): видят все; собрать, править, утвердить, «Кухня» — manage_routines; «Не ела» — manage_stock.
	"GET /admin/api/week-plans": org(all), "POST /admin/api/week-plans/build": org(team),
	"POST /admin/api/week-plans/:id/approve": org(team), "POST /admin/api/week-plans/:id/edit": org(team),
	"POST /admin/api/week-plans/:id/prep-missed": org(team),
	"POST /admin/api/week-plans/:id/discard":     org(team), // «Оставить как было» (CR-20)
	"GET /admin/api/kitchen-rules":               org(all), "PUT /admin/api/kitchen-rules": org(team),
	// «Посуда и техника» и новое в готовке впрок (контракт §10, решение С3): смотрят все, меняет manage_routines.
	"GET /admin/api/kitchen-equipment": org(all), "PUT /admin/api/kitchen-equipment": org(team),
	"POST /admin/api/kitchen-equipment/later": org(team), "POST /admin/api/kitchen-equipment/recalculate": org(team),
	"PUT /admin/api/prep-cooks/:id": org(team), "PUT /admin/api/prep-cooks/:id/fit": org(team),
	"GET /admin/api/tasks/:id/prep/days": org(team), "POST /admin/api/tasks/:id/prep/move": org(team),
	"POST /admin/api/tasks/:id/prep/cancel": org(team), "POST /helper/api/shopping/items/:id/equipment": org(team),
	"GET /admin/api/recipes/:id/fit": org(all), "POST /admin/api/recipes/needs-suggest": org(recipes),
	"POST /admin/api/tasks/:id/refused": org(all), "DELETE /admin/api/tasks/:id/refused": org(all),
	"GET /admin/api/pantry": org(all), "POST /admin/api/pantry": org(all), "PUT /admin/api/pantry/:id": org(all),
	"GET /admin/api/tasks/:id/pantry": org(schedule),
	"POST /admin/api/tasks/:id/zones": org(schedule), "DELETE /admin/api/tasks/:id/zones/:zone_id": org(schedule),
	"POST /admin/api/custom-tasks": org(schedule), "DELETE /admin/api/custom-tasks/:id": org(schedule),
	// «Ритм дома»
	"GET /admin/api/routines": org(schedule), "GET /admin/api/routines/day-off": org(schedule), "GET /admin/api/routines/:id": org(schedule),
	"POST /admin/api/routines": org(team), "PUT /admin/api/routines/:id": org(team), "PATCH /admin/api/routines/:id/active": org(team),
	"DELETE /admin/api/routines/:id": org(team), "PUT /admin/api/routines/:id/day-decision": org(schedule),
	"GET /admin/api/dish-types": org(all), "POST /admin/api/dish-types": org(recipes), "PUT /admin/api/dish-types/:id": org(recipes),
	"DELETE /admin/api/dish-types/:id": org(recipes), "POST /helper/api/tasks/:id/checklist/:index": org(all),
	"GET /admin/api/recurring-tasks": org(all), "POST /admin/api/recurring-tasks": org(schedule),
	"DELETE /admin/api/recurring-tasks/:id": org(schedule), "POST /admin/api/regenerate-schedule": org(schedule),

	"GET /helper/api/schedule/today": org(all), "GET /helper/api/schedule/date/:date": org(all),
	"GET /helper/api/schedule/upcoming":   org(all),
	"POST /helper/api/tasks/:id/complete": org(all), "POST /helper/api/tasks/:id/uncomplete": org(all),
	"GET /helper/api/shopping": org(all), "POST /helper/api/shopping/items": org(all),
	"PATCH /helper/api/shopping/items/:id": org(all), "DELETE /helper/api/shopping/items/:id": org(all),
	"POST /helper/api/shopping/items/:id/tick": org(all), "POST /helper/api/shopping/finish": org(all),
	"POST /helper/api/shopping/items/:id/keep": org(all), "POST /helper/api/shopping/past/clear": org(all),
	"GET /helper/api/shopping/history": org(all), "GET /helper/api/shopping/history/:id": org(all),
	"GET /helper/api/shopping/menu": org(all), "POST /helper/api/shopping/menu": org(all), "POST /helper/api/shopping/pantry": org(all),
	"GET /helper/api/shopping-lists": org(all), "POST /helper/api/shopping-lists": org(all),
	"GET /helper/api/shopping-lists/suggestions": org(all), "GET /helper/api/shopping-lists/:id": org(all),
	"GET /helper/api/shopping-lists/menu": org(all), "POST /helper/api/shopping-lists/from-menu": org(all),
	"DELETE /helper/api/shopping-lists/:id": org(all), "POST /helper/api/shopping-lists/:id/send": org(all),
	"POST /helper/api/shopping-lists/:id/viewed": org(all), "POST /helper/api/shopping-lists/:id/close": org(all),
	"POST /helper/api/shopping-lists/:id/items": org(all), "PATCH /helper/api/shopping-lists/:id/items/:itemId": org(all),
	"DELETE /helper/api/shopping-lists/:id/items/:itemId": org(all),
	"GET /helper/api/recipes/:id":                         org(all),
	"GET /helper/api/childcare/today":                     org(all), "POST /helper/api/childcare/today": org(schedule),
	"DELETE /helper/api/childcare/today": org(schedule),
}

// Маршруты, после которых участник матрицы перестаёт быть в доме.
var destructiveTeamRoutes = map[string]bool{
	"DELETE /orgs/:orgId/members/:userId": true,
	"POST /orgs/:orgId/leave":             true,
}

func concrete(path string, orgID uint, userID uint) string {
	r := strings.NewReplacer(
		":orgId", fmt.Sprint(orgID), ":userId", fmt.Sprint(userID), ":date", "2026-11-20",
		":token", "x", ":recipe_id", "999999999", ":zone_id", "999999999", ":itemId", "999999999", ":photo_id", "999999999", ":id", "999999999",
		"*path", "login", "*filepath", "x.css")
	return r.Replace(path)
}

func TestRBACMatrix(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("rbac")
	who := map[string]acct{"owner": o}
	for _, r := range []string{"admin", "manager", "helper"} {
		who[r] = e.member(o, r, "rbac")
	}
	outsider := e.owner("rbac-out")
	if n := len(e.r.Routes()); n < 90 {
		t.Fatalf("маршрутов %d — роутер собран не полностью", n)
	}

	for _, rt := range e.r.Routes() {
		key := rt.Method + " " + rt.Path
		p, ok := routePolicy[key]
		if !ok {
			t.Errorf("маршрут без строки в матрице прав: %s", key)
			continue
		}
		path := concrete(rt.Path, o.Org, who["helper"].UserID)
		anon := e.do(req{method: rt.Method, path: path, org: o.Org, body: map[string]any{}})
		switch p.kind {
		case "public":
			if anon.Code == 401 || anon.Code == 403 {
				t.Errorf("%s без входа: %d, ждали доступ", key, anon.Code)
			}
			continue
		default:
			if anon.Code != 401 {
				t.Errorf("%s без входа: %d, ждали 401", key, anon.Code)
			}
		}
		if p.kind == "auth" || strings.HasPrefix(key, "DELETE /auth/me") {
			continue // проверено в TestTokenRevocation и smoke (удалять аккаунты здесь нельзя)
		}
		if destructiveTeamRoutes[key] {
			continue // убирают людей из команды — права проверяет TestTeamRoles (team_test.go)
		}
		for _, role := range all {
			a := who[role]
			w := e.do(req{method: rt.Method, path: path, token: a.Token, org: o.Org, body: map[string]any{}})
			allowed := false
			for _, r := range p.roles {
				allowed = allowed || r == role
			}
			if allowed && (w.Code == 401 || w.Code == 403) {
				t.Errorf("%s для %s: %d, ждали доступ", key, role, w.Code)
			}
			if !allowed && w.Code != 403 {
				t.Errorf("%s для %s: %d, ждали 403", key, role, w.Code)
			}
		}
		w := e.do(req{method: rt.Method, path: path, token: outsider.Token, org: o.Org, body: map[string]any{}})
		if w.Code != 403 {
			t.Errorf("%s из чужого дома: %d, ждали 403", key, w.Code)
		}
	}
}

// SEC-06: дом в адресе /orgs/:orgId должен совпадать с X-Org-Id.
func TestOrgPathMustMatchHeader(t *testing.T) {
	e := newEnv(t, 1000)
	a := e.owner("pathA")
	b := e.owner("pathB")
	e.expect("свой дом", e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/settings", a.Org), token: a.Token, org: a.Org}), 200)
	e.expect("чужой дом в адресе", e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/settings", b.Org), token: a.Token, org: a.Org}), 403)
}
