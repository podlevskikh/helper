package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/models"
)

// fakeClaude — вместо api.anthropic.com: считает обращения, отдаёт answer. Настоящий клиент и настоящий разбор ответа.
type fakeClaude struct {
	calls  atomic.Int32
	mu     sync.Mutex
	status int
	stop   string
	answer string
	delay  time.Duration
	last   string
}

const pasta = `{"recipes":[{"name":"Паста","short_name":"","description":"","dish_type":"обед","servings":2,"servings_known":true,"prep_min":5,"cook_min":15,"time_known":true,
"kcal_per_serving":500,"kcal_known":false,"ingredients":[{"section":"","name":"Паста","amount_stated":true,"amount":400,"exact":true,"unit":"г","note":""},
{"section":"","name":"Соль","amount_stated":false,"amount":0,"exact":true,"unit":"","note":""}],"steps":["Сварить."],"equipment_known":true,"equipment":[]}]}`

func linkEnv(t *testing.T, scale int, monthly string) (*env, *fakeClaude) {
	f := &fakeClaude{status: 200, stop: "end_turn", answer: pasta}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		f.mu.Lock()
		f.last = b.String()
		status, stop, answer, delay := f.status, f.stop, f.answer, f.delay
		f.mu.Unlock()
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status != 200 {
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"x"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "m", "type": "message", "role": "assistant", "model": "claude-haiku-5-5", "stop_reason": stop,
			"content": []any{map[string]any{"type": "text", "text": answer}}, "usage": map[string]any{"input_tokens": 1000, "output_tokens": 500}})
	}))
	t.Cleanup(s.Close)
	t.Setenv("ANTHROPIC_BASE_URL", s.URL)
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	t.Setenv("RECIPE_LINK", "on")
	t.Setenv("RECIPE_LINK_MODEL", "")
	t.Setenv("RECIPE_LINK_MONTHLY_USD", monthly)
	t.Setenv("YOUTUBE_API_KEY", "")
	e := newEnv(t, scale)
	e.db.Exec("DELETE FROM recipe_link_calls")
	e.db.Exec("DELETE FROM recipe_link_spends") // потолок общий на сервер
	return e, f
}

func (e *env) verified(a acct) acct {
	e.db.Model(&models.User{}).Where("id = ?", a.UserID).Update("email_verified_at", time.Now())
	return a
}

// shot — новый снимок каждый раз: повтор того же бесплатный.
var shotNo atomic.Int32

func shot() string {
	img := image.NewGray(image.Rect(0, 0, 40, 40))
	n := shotNo.Add(1)
	for i := 0; i < 24; i++ {
		img.Pix[i] = uint8(n>>(i%24)&1) * 255
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

const reel = "https://www.instagram.com/reel/abc/"

func (e *env) link(a acct, body map[string]any) map[string]any {
	e.t.Helper()
	w := e.do(req{method: "POST", path: "/admin/api/recipe-links", token: a.Token, org: a.Org, body: body})
	if w.Code != 200 {
		e.t.Fatalf("разбор: %d %s", w.Code, w.Body.String())
	}
	return e.json(w)
}

func (e *env) shots(a acct, imgs ...string) map[string]any {
	e.t.Helper()
	return e.link(a, map[string]any{"url": reel, "images": imgs})
}

func TestRecipeLink(t *testing.T) {
	e, f := linkEnv(t, 1000, "20")
	o := e.owner("link")
	status := func(a acct) map[string]any {
		w := e.do(req{method: "GET", path: "/admin/api/recipe-links", token: a.Token, org: a.Org})
		e.expect("состояние", w, 200)
		return e.json(w)
	}
	// Почта не подтверждена — функции нет: аккаунты пачкой ничего не дают.
	if s := status(o); s["enabled"] != false {
		t.Fatalf("неподтверждённая почта: %v", s)
	}
	if r := e.shots(o, shot()); r["status"] != "unavailable" || f.calls.Load() != 0 {
		t.Fatalf("неподтверждённая почта: %v", r)
	}
	e.db.Exec("UPDATE users SET created_at = '2026-12-01' WHERE id = ?", o.UserID)
	if s := status(o); s["enabled"] != true {
		t.Fatalf("давний аккаунт без подтверждения: %v", s)
	}
	e.verified(o)
	lunch := e.dishType(o, "Обед")
	if s := status(o); s["enabled"] != true || s["left"] != 20.0 {
		t.Fatalf("состояние: %v", s)
	}
	// Без модели и без попытки: рилс, YouTube без ключа, не ссылка, не картинка.
	for _, c := range []struct {
		body           map[string]any
		status, reason string
	}{
		{map[string]any{"url": reel}, "need_screenshot", "social"},
		{map[string]any{"url": "https://vm.tiktok.com/x"}, "need_screenshot", "social"},
		{map[string]any{"url": "https://youtu.be/dQw4w9WgXcQ"}, "need_screenshot", "site"},
		{map[string]any{"url": "борщ"}, "bad_url", ""},
		{map[string]any{"url": "http://169.254.169.254/latest"}, "bad_url", ""},
		{map[string]any{"url": reel, "images": []string{base64.StdEncoding.EncodeToString([]byte("<svg>"))}}, "bad_image", ""},
		{map[string]any{"url": reel, "images": []string{shot(), shot(), shot(), shot(), shot(), shot()}}, "bad_image", ""},
	} {
		if r := e.link(o, c.body); r["status"] != c.status || fmt.Sprint(r["reason"]) != c.reason || r["left"] != 20.0 {
			t.Errorf("%v: %v", c.body["url"], r)
		}
	}
	if f.calls.Load() != 0 {
		t.Fatal("модель звать было незачем")
	}
	// Рецепт со снимка: на одну порцию, тип дома, что проверить.
	img := shot()
	r := e.shots(o, img)
	d := objs(r["recipes"])
	if r["status"] != "ok" || r["left"] != 19.0 || len(d) != 1 {
		t.Fatalf("разбор: %v", r)
	}
	if d[0]["ingredients"] != "Паста — 200 г\nСоль" || d[0]["dish_type_id"] != lunch || d[0]["video_url"] != reel || fmt.Sprint(d[0]["missing"]) != "[Соль]" || d[0]["duplicate_of"] != nil {
		t.Fatalf("черновик: %v", d[0])
	}
	if !strings.Contains(f.last, `"image/jpeg"`) || strings.Contains(f.last, "instagram") || strings.Contains(f.last, o.Email) {
		t.Error("модели уходят только снимки и названия: ни ссылки, ни почты")
	}
	// Тот же снимок ещё раз — готовый ответ, без попытки и денег.
	if r = e.shots(o, img); r["status"] != "ok" || r["left"] != 19.0 || f.calls.Load() != 1 {
		t.Fatalf("повтор: %v, обращений %d", r, f.calls.Load())
	}
	// Рецепта нет — попытка потрачена.
	f.answer = `{"recipes":[]}`
	if r = e.shots(o, shot()); r["status"] != "no_recipe" || r["left"] != 18.0 {
		t.Fatalf("нет рецепта: %v", r)
	}
	// Наш сбой попытку не тратит.
	f.status = 500
	if r = e.shots(o, shot()); r["status"] != "unavailable" || r["left"] != 18.0 {
		t.Fatalf("сбой: %v", r)
	}
	// Модель ответила отказом: за ответ заплачено, попытка потрачена.
	f.status, f.stop = 200, "refusal"
	if r = e.shots(o, shot()); r["status"] != "unavailable" || r["left"] != 17.0 {
		t.Fatalf("отказ модели: %v", r)
	}
	// Сохранили — та же ссылка узнаётся; «Прочитать заново» идёт дальше.
	f.stop, f.answer = "end_turn", pasta
	e.expect("сохранить", e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org, body: d[0]}), 201)
	if r = e.link(o, map[string]any{"url": "http://instagram.com/reel/abc?igsh=1"}); r["status"] != "exists" || r["recipe"].(map[string]any)["name"] != "Паста" {
		t.Fatalf("та же ссылка: %v", r)
	}
	if r = e.link(o, map[string]any{"url": reel, "again": true}); r["status"] != "need_screenshot" {
		t.Fatalf("заново: %v", r)
	}
	r = e.link(o, map[string]any{"url": reel, "again": true, "images": []string{shot()}})
	if fmt.Sprint(objs(r["recipes"])[0]["duplicate_of"].(map[string]any)["name"]) != "Паста" {
		t.Fatalf("одноимённый: %v", r)
	}
	// Чужой дом ссылку не видит, помощник и менеджер функции не имеют.
	other := e.verified(e.owner("linkOther"))
	if r = e.link(other, map[string]any{"url": reel}); r["status"] != "need_screenshot" {
		t.Fatalf("чужой дом: %v", r)
	}
	for _, role := range []string{"helper", "manager"} {
		m := e.verified(e.member(o, role, "link"))
		e.expect(role, e.do(req{method: "POST", path: "/admin/api/recipe-links", token: m.Token, org: m.Org, body: map[string]any{"url": reel}}), 403)
		e.expect(role, e.do(req{method: "POST", path: "/admin/api/recipe-links/save", token: m.Token, org: m.Org, body: map[string]any{}}), 403)
	}
	// Большое тело: пять снимков проходят, больше предела — нет.
	if r = e.link(o, map[string]any{"url": reel, "again": true, "images": []string{strings.Repeat("A", 2<<20)}}); r["status"] != "bad_image" {
		t.Fatalf("большой снимок: %v", r)
	}
	if r = e.link(o, map[string]any{"url": reel, "again": true, "images": []string{strings.Repeat("A", 10<<20)}}); r["status"] != "bad_image" {
		t.Fatalf("больше предела: %v", r)
	}
}

// Лимит недели: на дом и на человека, пачкой одновременных запросов не обойти; удалением дома потраченное не стереть.
func TestRecipeLinkLimits(t *testing.T) {
	e, f := linkEnv(t, 1000, "20")
	o := e.verified(e.owner("lim"))
	f.delay = 30 * time.Millisecond
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		img := shot()
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.do(req{method: "POST", path: "/admin/api/recipe-links", token: o.Token, org: o.Org, body: map[string]any{"url": reel, "images": []string{img}}})
		}()
	}
	wg.Wait()
	if n := f.calls.Load(); n > 20 {
		t.Fatalf("пачка обошла лимит: %d", n)
	}
	f.delay = 0
	for i := 0; i < 25; i++ {
		e.shots(o, shot())
	}
	if n := f.calls.Load(); n != 20 {
		t.Fatalf("обращений %d, а лимит 20", n)
	}
	if r := e.shots(o, shot()); r["status"] != "week_limit" || r["left"] != 0.0 {
		t.Fatalf("после лимита: %v", r)
	}
	// Второй человек того же дома и второй дом того же человека.
	adm := e.verified(e.member(o, "admin", "lim"))
	if r := e.shots(adm, shot()); r["status"] != "week_limit" {
		t.Fatalf("второй человек: %v", r)
	}
	second := o
	second.Org = uint(e.json(e.createHome(o, "Второй"))["organization_id"].(float64))
	if r := e.shots(second, shot()); r["status"] != "week_limit" {
		t.Fatalf("второй дом: %v", r)
	}
	// Новая неделя — снова можно.
	e.db.Exec("UPDATE recipe_link_calls SET created_at = created_at - interval '7 days' WHERE organization_id = ?", o.Org)
	if r := e.shots(o, shot()); r["status"] != "ok" || r["left"] != 19.0 {
		t.Fatalf("новая неделя: %v", r)
	}
	// Одинаковый запрос дважды разом — одно обращение.
	before, img := f.calls.Load(), shot()
	f.delay = 200 * time.Millisecond
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := e.do(req{method: "POST", path: "/admin/api/recipe-links", token: o.Token, org: o.Org, body: map[string]any{"url": reel, "images": []string{img}}})
			if !strings.Contains(w.Body.String(), `"status":"ok"`) {
				t.Errorf("двойное нажатие: %s", w.Body.String())
			}
		}()
	}
	wg.Wait()
	if n := f.calls.Load() - before; n != 1 {
		t.Errorf("двойное нажатие: обращений %d", n)
	}
}

// Сбои попытку не тратят, но и бесконечно платить за них нельзя.
func TestRecipeLinkFailuresCapped(t *testing.T) {
	e, f := linkEnv(t, 1000, "20")
	o := e.verified(e.owner("fail"))
	f.status = 500
	for i := 0; i < 50; i++ {
		e.shots(o, shot())
	}
	if n := f.calls.Load(); n != 40 {
		t.Fatalf("обращений со сбоем: %d, а предел 40", n)
	}
	// Ответ, за который заплатили, а рецепта в нём нет, — потраченная попытка.
	o = e.verified(e.owner("cut"))
	f.status, f.stop = 200, "max_tokens"
	f.calls.Store(0)
	for i := 0; i < 25; i++ {
		e.shots(o, shot())
	}
	if n := f.calls.Load(); n != 20 {
		t.Fatalf("обрывов на пределе: %d, а лимит 20", n)
	}
	// Обрыв на пределе: дописанные рецепты отдаём, повтор той же картинки второй раз не платим.
	o = e.verified(e.owner("whole"))
	one := strings.TrimSuffix(strings.TrimSpace(f.answer), "]}")
	f.answer = one + `,{"name":"Недопис`
	f.calls.Store(0)
	img := shot()
	for i := 0; i < 2; i++ {
		if r := e.shots(o, img); r["status"] != "ok" || len(objs(r["recipes"])) != 1 || r["left"] != 19.0 {
			t.Fatalf("обрыв после первого рецепта: %v", r)
		}
	}
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("повтор после обрыва: обращений %d", n)
	}
}

// Потолок денег общий на все дома: сутки — 15 % месяца, резерв — по худшему случаю, удаление дома его не обнуляет.
func TestRecipeLinkBudget(t *testing.T) {
	e, f := linkEnv(t, 1000, "0.2")
	spent := func() (usd float64) {
		e.db.Raw("SELECT COALESCE(SUM(usd), 0) FROM recipe_link_spends").Scan(&usd)
		return
	}
	var last map[string]any
	for h := 0; h < 6; h++ {
		o := e.verified(e.owner(fmt.Sprint("bud", h)))
		for i := 0; i < 19; i++ {
			if last = e.shots(o, shot()); last["status"] != "ok" {
				break
			}
		}
		if h == 0 {
			before := spent()
			e.expect("удалить аккаунт", e.do(req{method: "DELETE", path: "/auth/me", token: o.Token, org: o.Org, body: map[string]any{"password": o.Password}}), 204)
			if spent() != before {
				t.Fatal("удаление дома стёрло расход")
			}
		}
	}
	if last["status"] != "unavailable" || spent() > 0.03 {
		t.Fatalf("потолок суток: %v, потрачено $%.4f", last, spent())
	}
	n := f.calls.Load()
	// Неизвестный исход остаётся по худшему случаю.
	e.db.Exec("DELETE FROM recipe_link_spends")
	o := e.verified(e.owner("budX"))
	if r := e.shots(o, shot()); r["status"] != "ok" || f.calls.Load() != n+1 {
		t.Fatalf("после очистки: %v", r)
	}
	// Черновик живёт сутки.
	e.db.Exec("UPDATE recipe_link_calls SET created_at = ?", clock.Now().Add(-25*time.Hour))
	handlers.RunRetention(e.db)
	var kept int64
	e.db.Model(&models.RecipeLinkCall{}).Where("result <> ''").Count(&kept)
	if kept != 0 {
		t.Errorf("черновиков старше суток: %d", kept)
	}
}

func TestSaveRecipeLinks(t *testing.T) {
	e := newEnv(t, 1000)
	o, other := e.owner("save"), e.owner("saveOther")
	lunch, foreign := e.dishType(o, "Обед"), e.dishType(other, "Обед")
	e.recipe(o, "Борщ", lunch)
	save := func(list ...map[string]any) (int, map[string]any) {
		w := e.do(req{method: "POST", path: "/admin/api/recipe-links/save", token: o.Token, org: o.Org, body: map[string]any{"recipes": list}})
		return w.Code, e.json(w)
	}
	rec := func(name string, more map[string]any) map[string]any {
		m := map[string]any{"name": name, "ingredients": "Рис — 70 г", "dish_type_id": lunch, "source_url": "https://eda.ru/x", "needs": []any{[]string{"blender"}}}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	for name, m := range map[string]map[string]any{"чужой тип": {"dish_type_id": foreign}, "ссылка": {"source_url": "javascript:alert(1)"}, "вещь": {"needs": []any{[]string{"rocket"}}},
		"без состава": {"ingredients": " "}, "ккал": {"kcal": 99999}, "время": {"cook_time": -5}} {
		if code, _ := save(rec("Плов", m)); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, _ := save(); code != 400 {
		t.Error("пустой список")
	}
	code, m := save(rec("Плов", nil), rec("борщ", nil), rec("Суп", map[string]any{"needs": nil}))
	if code != 201 || m["created"] != 2.0 || fmt.Sprint(m["existing"]) != "[борщ]" {
		t.Fatalf("сохранить: %d %v", code, m)
	}
	if code, m := save(rec("Плов", nil)); code != 201 || m["created"] != 0.0 || m["import_id"] != 0.0 {
		t.Fatalf("второе нажатие: %d %v", code, m)
	}
	var plov, soup models.Recipe
	e.db.Where("organization_id = ? AND name = ?", o.Org, "Плов").First(&plov)
	e.db.Where("organization_id = ? AND name = ?", o.Org, "Суп").First(&soup)
	if len(plov.Needs) != 1 || soup.Needs != nil || plov.Servings != 1 || plov.SourceURL != "https://eda.ru/x" || plov.UpdatedByName == "" {
		t.Fatalf("плов: %+v", plov)
	}
	l := e.jsonList(e.do(req{method: "GET", path: "/admin/api/recipe-imports", token: o.Token, org: o.Org}))
	if len(l) != 1 || l[0]["source"] != "link" {
		t.Fatalf("недавние: %v", l)
	}
	w := e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipe-imports/%.0f", m["import_id"]), token: o.Token, org: o.Org})
	if e.expect("отмена", w, 200); e.json(w)["deleted"] != 2.0 {
		t.Fatalf("отмена: %v", e.json(w))
	}
}

// Лимит недели не обнулить: ни удалением аккаунта (та же почта), ни удалением дома, ни сменой пояса.
func TestRecipeLinkLimitSticks(t *testing.T) {
	e, f := linkEnv(t, 1000, "20")
	email, pw := "same-"+uniq()+"@test.local", "owner-pass-"+uniq()
	join := func(email string) acct {
		w := e.do(req{method: "POST", path: "/auth/register", body: map[string]string{"email": email, "password": pw, "org_name": "Д", "locale": "ru"}})
		e.expect("регистрация", w, 201)
		return e.verified(authAcct(e, e.json(w), email, pw))
	}
	a := join(email)
	for i := 0; i < 20; i++ {
		e.shots(a, shot())
	}
	e.db.Exec("UPDATE organizations SET timezone = 'Pacific/Kiritimati' WHERE id = ?", a.Org)
	if r := e.shots(a, shot()); r["status"] != "week_limit" {
		t.Fatalf("другой пояс: %v", r)
	}
	e.expect("удалить аккаунт", e.do(req{method: "DELETE", path: "/auth/me", token: a.Token, org: a.Org, body: map[string]any{"password": pw}}), 204)
	var left int64
	e.db.Model(&models.RecipeLinkCall{}).Where("user_id = ? OR organization_id = ? OR (user_id = 0 AND result <> '')", a.UserID, a.Org).Count(&left)
	if left != 0 {
		t.Errorf("после удаления аккаунта остались его строки: %d", left)
	}
	if r := e.shots(join(strings.ToUpper(email[:1])+email[1:]), shot()); r["status"] != "week_limit" || f.calls.Load() != 20 {
		t.Fatalf("та же почта заново: %v, обращений %d", r, f.calls.Load())
	}
	// Отпечаток живёт до конца недели лимита.
	e.db.Exec("UPDATE recipe_link_calls SET created_at = created_at - interval '7 days' WHERE user_id = 0")
	handlers.RunRetention(e.db)
	e.db.Model(&models.RecipeLinkCall{}).Where("user_id = 0").Count(&left)
	if left != 0 {
		t.Errorf("отпечатков старше недели: %d", left)
	}
}

// Самые дорогие ответы подряд: один человек получает не больше 3 % месяца, остальным хватает.
func TestRecipeLinkPersonShare(t *testing.T) {
	e, _ := linkEnv(t, 1000, "3")
	o, other := e.verified(e.owner("rich")), e.verified(e.owner("poor"))
	n := 0
	for ; n < 30; n++ {
		if e.shots(o, shot())["status"] != "ok" {
			break
		}
		e.db.Exec("UPDATE recipe_link_calls SET usd = 0.02 WHERE organization_id = ?", o.Org)
		e.db.Exec("UPDATE recipe_link_spends SET usd = 0.02")
	}
	if n < 2 || n > 5 {
		t.Errorf("дорогих разборов у одного дома: %d", n)
	}
	if r := e.shots(other, shot()); r["status"] != "ok" {
		t.Errorf("другому дому не хватило: %v", r)
	}
}

// Управляющие знаки в сохраняемом рецепте — не ошибка сервера и не попадают в рецепт.
func TestSaveRecipeLinkControls(t *testing.T) {
	e, _ := linkEnv(t, 1000, "20")
	o := e.verified(e.owner("nul"))
	w := e.do(req{method: "POST", path: "/admin/api/recipe-links/save", token: o.Token, org: o.Org, body: map[string]any{"recipes": []any{
		map[string]any{"name": "Суп\x00\u202eabc", "ingredients": "Вода\x00 — 1 л\nСоль"}}}})
	e.expect("сохранить", w, 201)
	var r models.Recipe
	e.db.Where("organization_id = ?", o.Org).Last(&r)
	if r.Name != "Супabc" || r.Ingredients != "Вода — 1 л\nСоль" {
		t.Errorf("%q %q", r.Name, r.Ingredients)
	}
}

// Доля разборов, которые закончились сохранённым рецептом: попытки и сохранения видны в событиях.
func TestRecipeLinkEvents(t *testing.T) {
	e, _ := linkEnv(t, 1000, "20")
	o := e.verified(e.owner("linkEvents"))
	r := e.shots(o, shot())
	d := objs(r["recipes"])[0]
	d["link"] = true
	e.expect("сохранить", e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org, body: d}), 201)
	e.link(o, map[string]any{"url": "https://www.instagram.com/reel/other/"})
	count := func(where string) (n int64) {
		e.db.Model(&models.AppEvent{}).Where("organization_id = ?", o.Org).Where(where).Count(&n)
		return
	}
	for where, want := range map[string]int64{
		`name = 'recipe_link_parsed' AND props::jsonb ->> 'kind' = 'shots' AND props::jsonb ->> 'result' = 'ok'`:              1,
		`name = 'recipe_link_parsed' AND props::jsonb ->> 'kind' = 'video' AND props::jsonb ->> 'result' = 'need_screenshot'`: 1,
		`name = 'recipes_imported' AND props::jsonb ->> 'kind' = 'link'`:                                                      1,
	} {
		if n := count(where); n != want {
			t.Errorf("%s: %d, нужно %d", where, n, want)
		}
	}
}
