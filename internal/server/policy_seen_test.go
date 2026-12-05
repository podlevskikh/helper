package server

import "testing"

// CAL-29: «Мы обновили политику» прочитано — отметка в аккаунте (users.policy_seen), а не на устройстве:
// отметила на телефоне — в браузере сообщение не появляется снова. Дата только растёт, неверная — 400.
func TestPolicySeen(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("policy")
	seen := func(name string) string {
		t.Helper()
		w := e.do(req{method: "GET", path: "/auth/me", token: o.Token})
		e.expect(name, w, 200)
		u, _ := e.json(w)["user"].(map[string]any)
		v, _ := u["policy_seen"].(string)
		return v
	}
	patch := func(name, v string, want int) {
		t.Helper()
		e.expect(name, e.do(req{method: "PATCH", path: "/auth/me", token: o.Token, body: map[string]any{"policy_seen": v}}), want)
	}

	if v := seen("новый аккаунт"); v != "" {
		t.Fatalf("новый аккаунт: policy_seen = %q, ждали пусто", v)
	}
	patch("прочитала", "2026-12-05", 200)
	if v := seen("после отметки"); v != "2026-12-05" {
		t.Fatalf("после отметки: %q", v)
	}
	patch("старое устройство со старой датой", "2026-11-30", 200)
	if v := seen("назад не идёт"); v != "2026-12-05" {
		t.Fatalf("дата ушла назад: %q", v)
	}
	patch("не дата", "вчера", 400)
	patch("не та форма даты", "05.12.2026", 400)
	if v := seen("после ошибок"); v != "2026-12-05" {
		t.Fatalf("после неверных запросов: %q", v)
	}
}
