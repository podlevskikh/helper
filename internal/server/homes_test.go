package server

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
)

// myHomes — дома человека по порядку ответа.
func (e *env) myHomes(a acct) (out []map[string]any) {
	e.t.Helper()
	w := e.do(req{method: "GET", path: "/auth/me", token: a.Token})
	e.expect("свои дома", w, 200)
	for _, x := range e.json(w)["memberships"].([]any) {
		out = append(out, x.(map[string]any))
	}
	return
}

func (e *env) createHome(a acct, name string) *httptest.ResponseRecorder {
	return e.do(req{method: "POST", path: "/orgs", token: a.Token, body: map[string]string{"name": name, "timezone": "Asia/Dubai"}})
}

// HOME-10: ещё один дом заводит любой вошедший, в нём он основной админ; прежний дом и роль не меняются.
func TestCreateSecondHome(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("homes")
	e.expect("без входа", e.do(req{method: "POST", path: "/orgs", body: map[string]string{"name": "X"}}), 401)
	for _, a := range []acct{o, e.member(o, "admin", "hc"), e.member(o, "manager", "hc"), e.member(o, "helper", "hc")} {
		was := e.myHomes(a)
		w := e.createHome(a, "  Моя \n дача ")
		e.expect("завести дом", w, 201)
		js := e.json(w)
		id := uint(js["organization_id"].(float64))
		homes := e.myHomes(a)
		if len(homes) != 2 || homes[0]["role"] != was[0]["role"] || homes[0]["organization_id"] != was[0]["organization_id"] {
			t.Fatalf("прежний дом изменился: %v → %v", was, homes)
		}
		if homes[1]["organization_id"] != float64(id) || homes[1]["role"] != "owner" || homes[1]["org_name"] != "Моя дача" {
			t.Errorf("новый дом: %v", homes[1])
		}
		if len(js["memberships"].([]any)) != 2 {
			t.Errorf("в ответе дома: %v", js["memberships"])
		}
		own := acct{Token: a.Token, Org: id}
		w = e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/task-categories", id), token: own.Token, org: id})
		if n := len(e.jsonList(w)); n != 4 {
			t.Errorf("категорий %d", n)
		}
		w = e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/settings", id), token: own.Token, org: id})
		if e.json(w)["timezone"] != "Asia/Dubai" {
			t.Errorf("пояс: %v", e.json(w)["timezone"])
		}
		// Новый дом — только его: тот, кто вёл прежний, туда не попадает.
		if a.UserID != o.UserID {
			e.expect("чужой дом", e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/settings", id), token: o.Token, org: id}), 403)
		}
	}
}

// HOME-11: название — 1…120 видимых символов; одинаково при регистрации, «Завести дом» и переименовании.
func TestHomeName(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("hname")
	rename := func(name string) *httptest.ResponseRecorder {
		return e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d", o.Org), token: o.Token, org: o.Org, body: map[string]string{"name": name}})
	}
	for _, bad := range []string{"", "   ", "\u200d", "\u202e", "\u3164\u2800", "a\x00b", "a\u0007", strings.Repeat("д", 121)} {
		e.expect(fmt.Sprintf("завести %q", bad), e.createHome(o, bad), 400)
		e.expect(fmt.Sprintf("переименовать %q", bad), rename(bad), 400)
		w := e.do(req{method: "POST", path: "/auth/register", body: map[string]string{"email": "hn-" + uniq() + "@test.local", "password": "long-enough-1", "org_name": bad}})
		e.expect(fmt.Sprintf("регистрация %q", bad), w, 400)
	}
	for in, want := range map[string]string{
		strings.Repeat("д", 120): strings.Repeat("д", 120),
		"Da\u202echa\u200f":      "Dacha",
		"👨‍👩‍👧 дом":              "👨‍👩‍👧 дом",
		"ශ්‍රී නිවස":             "ශ්‍රී නිවස",
	} {
		w := rename(in)
		e.expect("переименовать", w, 200)
		if got := e.json(w)["name"]; got != want || e.myHomes(o)[0]["org_name"] != want {
			t.Errorf("%q → %q, ждали %q", in, got, want)
		}
	}
	if n := len(e.myHomes(o)); n != 1 {
		t.Errorf("домов %d: отказ завёл дом", n)
	}
}

// HOME-12: переименовывают основной админ и админ; участник и помощник — 403, чужой дом — 403.
func TestRenameHome(t *testing.T) {
	e := newEnv(t, 1000)
	o, other := e.owner("hren"), e.owner("hren2")
	path := fmt.Sprintf("/orgs/%d", o.Org)
	do := func(a acct, org uint, name string) *httptest.ResponseRecorder {
		return e.do(req{method: "PATCH", path: path, token: a.Token, org: org, body: map[string]string{"name": name}})
	}
	e.expect("основной админ", do(o, o.Org, "Первое"), 200)
	e.expect("админ", do(e.member(o, "admin", "hr"), o.Org, "Второе"), 200)
	m := e.member(o, "manager", "hr")
	e.expect("участник", do(m, o.Org, "Нет"), 403)
	e.expect("помощник", do(e.member(o, "helper", "hr"), o.Org, "Нет"), 403)
	e.expect("чужой дом", do(other, o.Org, "Нет"), 403)
	e.expect("свой дом в заголовке, чужой в адресе", do(other, other.Org, "Нет"), 403)
	if got := e.myHomes(m)[0]["org_name"]; got != "Второе" {
		t.Errorf("команда видит %q", got)
	}
}

// HOME-13: больше десяти своих домов не завести, в том числе запросами сразу.
func TestHomesLimit(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("hlimit")
	codes := make([]int, 14)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = e.createHome(o, fmt.Sprintf("Дом %d", i)).Code
		}()
	}
	wg.Wait()
	if n := len(e.myHomes(o)); n != 10 {
		t.Errorf("домов %d, ответы %v", n, codes)
	}
	w := e.createHome(o, "Ещё")
	e.expect("сверх предела", w, 409)
	if e.json(w)["code"] != "too_many_homes" {
		t.Errorf("код: %v", e.json(w))
	}
}

// HOME-23: ответ не дошёл, «Готово» нажали ещё раз (и даже сразу дважды) — дом один; позже такое же название можно.
func TestCreateHomeTwice(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("htwice")
	got := make([]float64, 4)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], _ = e.json(e.createHome(o, "Дача"))["organization_id"].(float64)
		}()
	}
	wg.Wait()
	if n := len(e.myHomes(o)); n != 2 || got[0] == 0 || got[0] != got[1] || got[1] != got[3] {
		t.Errorf("домов %d, номера %v", n, got)
	}
	e.db.Exec("UPDATE organizations SET created_at = created_at - interval '2 minutes' WHERE id = ?", uint(got[0]))
	e.expect("ещё одна дача", e.createHome(o, "Дача"), 201)
	if n := len(e.myHomes(o)); n != 3 {
		t.Errorf("домов %d", n)
	}
}

// HOME-14: порядок домов постоянный (по вступлению), что бы ни меняли в самих членствах.
func TestHomesOrder(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("horder")
	for i := range 3 {
		e.expect("дом", e.createHome(o, fmt.Sprintf("Дом %d", i)), 201)
	}
	// По индексу строки и так шли бы по порядку — заставляем базу читать таблицу подряд, как она делает, пока та мала.
	if sqlDB, err := e.db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	e.db.Exec("SET enable_indexscan = off")
	e.db.Exec("SET enable_bitmapscan = off")
	want := fmt.Sprint(ids(e.myHomes(o)))
	for range 5 { // каждая правка переставляет строку в файле таблицы
		e.db.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ?", o.UserID, o.Org).Update("display_name", uniq())
		if got := fmt.Sprint(ids(e.myHomes(o))); got != want {
			t.Fatalf("порядок %s, был %s", got, want)
		}
	}
}

func ids(homes []map[string]any) (out []any) {
	for _, h := range homes {
		out = append(out, h["organization_id"])
	}
	return
}

// HOME-15: пуш называет дом, только если у человека домов больше одного.
func TestPushNamesHome(t *testing.T) {
	e := webEnv(t)
	o := e.owner("hpush")
	e.expect("подписка", e.do(req{method: "POST", path: "/me/devices", token: o.Token, body: subscription(t, fcm())}), 200)
	web := &recordWeb{}
	w := &notify.Worker{DB: e.db, Sender: &recordSender{}, Web: web}
	e.drain(w, o)
	if strings.Contains(web.msg.Title, "Дом hpush") || web.msg.Title == "" {
		t.Errorf("один дом, а заголовок %q", web.msg.Title)
	}
	one := web.msg.Title
	e.expect("второй дом", e.createHome(o, strings.Repeat("Д", 60)), 201)
	e.drain(w, o)
	if web.msg.Title != "\u2068Дом hpush\u2069 · "+one || fmt.Sprint(web.msg.Data["org_id"]) != fmt.Sprint(o.Org) {
		t.Errorf("два дома: %q %v", web.msg.Title, web.msg.Data)
	}
	// Название, записанное до проверки: чужая смена направления и перевод строки заголовок не ломают.
	e.db.Model(&models.Organization{}).Where("id = ?", o.Org).Update("name", "Da\u2069\ncha")
	e.drain(w, o)
	if web.msg.Title != "\u2068Da cha\u2069 · "+one {
		t.Errorf("старое название: %q", web.msg.Title)
	}
	second := o
	second.Org = uint(e.myHomes(o)[1]["organization_id"].(float64))
	e.drain(w, second)
	if !strings.HasPrefix(web.msg.Title, "\u2068"+strings.Repeat("Д", 23)+"…\u2069 · ") {
		t.Errorf("длинное название: %q", web.msg.Title)
	}
}
