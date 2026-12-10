package server

import (
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/auth"
	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/models"
)

func (e *env) login(a acct) acct {
	e.t.Helper()
	w := e.do(req{method: "POST", path: "/auth/login", body: map[string]string{"email": a.Email, "password": a.Password}})
	e.expect("вход", w, 200)
	b := authAcct(e, e.json(w), a.Email, a.Password)
	b.Org = a.Org
	return b
}

func (e *env) phone(a acct, token string) *httptest.ResponseRecorder {
	return e.do(req{method: "POST", path: "/me/devices", token: a.Token, body: map[string]string{"token": token, "platform": "ios"}})
}

func (e *env) deviceOwner(token string) uint {
	var d models.PushDevice
	e.db.Where("token = ?", token).Limit(1).Find(&d)
	return d.UserID
}

func pushToken() string { return "ExponentPushToken[" + uniq() + "]" }

// NOTIF-20: вход кончился — уведомлений на этом устройстве нет, и следующий человек подключает свои сразу; пока вход
// действует, перехватить нельзя (SEC-15).
func TestDeviceFollowsSession(t *testing.T) {
	e := newEnv(t, 1000)
	a, b := e.owner("dev1"), e.owner("dev2")

	t.Run("выход без отвязки телефона", func(t *testing.T) {
		tok, s := pushToken(), e.login(a)
		e.expect("свой", e.phone(s, tok), 200)
		e.expect("перехват при живом входе", e.phone(b, tok), 409)
		e.expect("выход", e.do(req{method: "POST", path: "/auth/logout", body: map[string]string{"refresh": s.Refresh}}), 204)
		if e.deviceOwner(tok) != 0 {
			t.Error("вход кончился, а телефон привязан")
		}
		e.expect("токен доступа ещё жив, но вход кончился — не привязать", e.phone(s, tok), 401)
		e.expect("следующий человек", e.phone(b, tok), 200)
	})

	t.Run("досланный выход — отпечатком, хоть токен уже сменился", func(t *testing.T) {
		tok, s := pushToken(), e.login(a)
		e.expect("свой", e.phone(s, tok), 200)
		w := e.do(req{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh": s.Refresh}})
		e.expect("обновление", w, 200)
		next := acct{Token: e.json(w)["access"].(string), Refresh: e.json(w)["refresh"].(string)}
		e.expect("после обновления вход тот же", e.phone(next, tok), 200)
		e.expect("отпечаток для входа не годится", e.do(req{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh": auth.HashToken(next.Refresh)}}), 401)
		e.expect("выход", e.do(req{method: "POST", path: "/auth/logout", body: map[string]string{"refresh_hash": auth.HashToken(s.Refresh)}}), 204)
		e.expect("вход закончен весь", e.do(req{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh": next.Refresh}}), 401)
		e.expect("следующий человек", e.phone(b, tok), 200)
		e.expect("повтор безвреден", e.do(req{method: "POST", path: "/auth/logout", body: map[string]string{"refresh_hash": auth.HashToken(s.Refresh)}}), 204)
		if e.deviceOwner(tok) != b.UserID {
			t.Error("повтор выхода отвязал чужое устройство")
		}
		for _, body := range []map[string]string{{}, {"refresh": ""}} {
			e.expect("пустой выход", e.do(req{method: "POST", path: "/auth/logout", body: body}), 400)
		}
	})

	t.Run("другие входы того же человека не страдают", func(t *testing.T) {
		t1, t2, s1, s2 := pushToken(), pushToken(), e.login(a), e.login(a)
		e.expect("1", e.phone(s1, t1), 200)
		e.expect("2", e.phone(s2, t2), 200)
		e.expect("выход", e.do(req{method: "POST", path: "/auth/logout", body: map[string]string{"refresh": s1.Refresh}}), 204)
		if e.deviceOwner(t1) != 0 || e.deviceOwner(t2) != a.UserID {
			t.Error("выход на одном телефоне затронул другой")
		}
	})

	t.Run("смена пароля: этот телефон остаётся, другие нет", func(t *testing.T) {
		c := e.owner("dev3")
		here, there, other := pushToken(), pushToken(), e.login(c)
		e.expect("здесь", e.phone(c, here), 200)
		e.expect("там", e.phone(other, there), 200)
		w := e.do(req{method: "POST", path: "/auth/password", token: c.Token, body: map[string]string{"current_password": c.Password, "new_password": "brand-new-pass"}})
		e.expect("смена пароля", w, 200)
		if e.deviceOwner(here) != c.UserID || e.deviceOwner(there) != 0 {
			t.Errorf("здесь %d, там %d", e.deviceOwner(here), e.deviceOwner(there))
		}
		old := c.Refresh
		c.Token, c.Refresh = e.json(w)["access"].(string), e.json(w)["refresh"].(string)
		e.expect("вход продолжается", e.phone(c, here), 200)
		e.expect("отпечаток прежнего токена", e.do(req{method: "POST", path: "/auth/logout", body: map[string]string{"refresh_hash": auth.HashToken(old)}}), 204)
		if e.deviceOwner(here) != c.UserID {
			t.Error("старый отпечаток закончил новый вход")
		}
	})

	t.Run("вход истёк сам", func(t *testing.T) {
		tok, live, s := pushToken(), pushToken(), e.login(a)
		e.expect("истекающий", e.phone(s, tok), 200)
		e.expect("живой", e.phone(e.login(a), live), 200)
		e.db.Exec("UPDATE refresh_tokens SET expires_at = ? WHERE token_hash = ?", time.Now().Add(-time.Minute), auth.HashToken(s.Refresh))
		handlers.RunRetention(e.db)
		if e.deviceOwner(tok) != 0 || e.deviceOwner(live) != a.UserID {
			t.Errorf("истёкший %d, живой %d", e.deviceOwner(tok), e.deviceOwner(live))
		}
	})

	t.Run("устройство прежней версии — как раньше", func(t *testing.T) {
		tok := pushToken()
		e.db.Create(&models.PushDevice{UserID: a.UserID, Token: tok, Platform: "ios", LastSeenAt: time.Now()})
		e.expect("перехват", e.phone(b, tok), 409)
		handlers.RunRetention(e.db)
		e.expect("свой перепривязывает к входу", e.phone(e.login(a), tok), 200)
	})

	t.Run("выход навстречу регистрации", func(t *testing.T) {
		for i := range 10 {
			tok, s := pushToken(), e.login(a)
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); e.phone(s, tok) }()
			go func() {
				defer wg.Done()
				e.do(req{method: "POST", path: "/auth/logout", body: map[string]string{"refresh": s.Refresh}})
			}()
			wg.Wait()
			if e.deviceOwner(tok) != 0 {
				t.Fatalf("прогон %d: вход кончился, а телефон привязан", i)
			}
		}
	})
}

// PWD-10: «Забыли пароль?» из приглашения — после нового пароля известно, куда вернуться; само ничего не принимает.
func TestResetRemembersInvite(t *testing.T) {
	e := newEnv(t, 1000)
	o, p := e.owner("ri1"), e.owner("ri2")
	mk := func(email string) (string, uint) {
		w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/invites", o.Org), token: o.Token, org: o.Org, body: map[string]string{"role": "helper", "name": "x" + uniq(), "email": email}})
		return e.json(w)["token"].(string), uint(e.json(w)["id"].(float64))
	}
	// reset — запросить ссылку с приглашением, подменить токен (письмо в тесте не читаем), задать пароль.
	reset := func(invite string, before func()) map[string]any {
		t.Helper()
		e.db.Exec("UPDATE password_resets SET created_at = ? WHERE user_id = ?", time.Now().Add(-time.Hour), p.UserID)
		e.expect("запрос", e.do(req{method: "POST", path: "/auth/password/forgot", body: map[string]string{"email": p.Email, "invite_token": invite}}), 200)
		raw := uniq()
		e.db.Exec("UPDATE password_resets SET token_hash = ? WHERE id = (SELECT max(id) FROM password_resets WHERE user_id = ?)", auth.HashToken(raw), p.UserID)
		if before != nil {
			before()
		}
		w := e.do(req{method: "POST", path: "/auth/password/reset", body: map[string]string{"token": raw, "password": "next-pass-" + uniq()}})
		e.expect("новый пароль", w, 200)
		return e.json(w)
	}
	open, openID := mk("")
	if m := reset(open, nil); m["invite_token"] != open {
		t.Errorf("приглашение забыто: %v", m["invite_token"])
	}
	if e.roleIn(o.Org, p.UserID) != "" {
		t.Error("приглашение принялось само")
	}
	mine, _ := mk(p.Email)
	if m := reset(mine, nil); m["invite_token"] != mine {
		t.Error("приглашение на свою почту забыто")
	}
	foreign, _ := mk("someone-" + uniq() + "@test.local")
	for name, tok := range map[string]string{"чужая почта": foreign, "нет такого": "nope", "без приглашения": ""} {
		if m := reset(tok, nil); m["invite_token"] != nil {
			t.Errorf("%s: %v", name, m["invite_token"])
		}
	}
	m := reset(open, func() {
		e.expect("отозвать", e.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/invites/%d", o.Org, openID), token: o.Token, org: o.Org}), 204)
	})
	if m["invite_token"] != nil {
		t.Error("отозванное приглашение вернулось")
	}
}

// SEC-30: обновление токена навстречу выходу, смене и сбросу пароля входа не оставляет.
func TestRefreshDoesNotOutliveEnd(t *testing.T) {
	e := newEnv(t, 1000)
	a := e.owner("race")
	// loop обновляет токен без остановки, пока действует; возвращает последний полученный.
	loop := func(refresh string, stop <-chan struct{}) string {
		for {
			w := e.do(req{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh": refresh}})
			if w.Code != 200 {
				return refresh
			}
			refresh = e.json(w)["refresh"].(string)
			select {
			case <-stop:
				return refresh
			default:
			}
		}
	}
	run := func(end func(s acct)) {
		t.Helper()
		for i := range 15 {
			s := e.login(a)
			stop, last := make(chan struct{}), make(chan string, 1)
			go func() { last <- loop(s.Refresh, stop) }()
			time.Sleep(time.Duration(i) * time.Millisecond)
			end(s)
			close(stop)
			if w := e.do(req{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh": <-last}}); w.Code != 401 {
				t.Fatalf("прогон %d: вход пережил свой конец: %d", i, w.Code)
			}
		}
	}
	t.Run("выход", func(t *testing.T) {
		run(func(s acct) {
			e.expect("выход", e.do(req{method: "POST", path: "/auth/logout", body: map[string]string{"refresh": s.Refresh}}), 204)
		})
	})
	t.Run("сброс пароля", func(t *testing.T) {
		run(func(s acct) {
			raw := uniq()
			e.db.Create(&models.PasswordReset{UserID: a.UserID, TokenHash: auth.HashToken(raw), ExpiresAt: time.Now().Add(time.Hour)})
			e.expect("сброс", e.do(req{method: "POST", path: "/auth/password/reset", body: map[string]string{"token": raw, "password": a.Password}}), 200)
		})
	})
	t.Run("смена пароля", func(t *testing.T) {
		run(func(acct) {
			w := e.do(req{method: "POST", path: "/auth/password", token: e.login(a).Token, body: map[string]string{"current_password": a.Password, "new_password": a.Password}})
			e.expect("смена", w, 200)
		})
	})
}

// SEC-33: повтор уже ротированного refresh-токена. В пределах grace — просто 401, цепочка входа жива
// (потерянный ответ сети, вторая вкладка со старым токеном). Позже — это повтор украденного: вся цепочка обрывается.
func TestRefreshReuseRevokesChainAfterGrace(t *testing.T) {
	e := newEnv(t, 1000)
	a := e.owner("reuse")
	// Один вход, одна ротация: used — отданный (теперь отозванный) токен, next — выданный ему на смену (живой).
	rotate := func() (used, next string) {
		s := e.login(a)
		w := e.do(req{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh": s.Refresh}})
		e.expect("ротация", w, 200)
		return s.Refresh, e.json(w)["refresh"].(string)
	}

	t.Run("в пределах grace — цепочка жива", func(t *testing.T) {
		used, next := rotate()
		e.expect("повтор отклонён", e.do(req{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh": used}}), 401)
		e.expect("новый токен жив", e.do(req{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh": next}}), 200)
	})

	t.Run("за пределами grace — цепочка обрывается", func(t *testing.T) {
		used, next := rotate()
		// Как будто ротация была давно: сдвигаем revoked_at назад за grace — тогда повтор считается кражей.
		e.db.Exec("UPDATE refresh_tokens SET revoked_at = ? WHERE token_hash = ?", time.Now().Add(-time.Minute), auth.HashToken(used))
		e.expect("повтор украденного", e.do(req{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh": used}}), 401)
		e.expect("цепочка оборвана", e.do(req{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh": next}}), 401)
	})
}

// SEC-31: частая регистрация устройства не мешает сбросу пароля и удалению аккаунта (раньше — взаимная блокировка).
func TestDeviceLoopDoesNotBlockReset(t *testing.T) {
	e := newEnv(t, 1000)
	a := e.owner("block")
	for i := range 15 {
		e.db.Exec("UPDATE users SET email_verified_at = NULL WHERE id = ?", a.UserID)
		s := e.login(a)
		stop, done, shared := make(chan struct{}), make(chan struct{}), pushToken()
		var wg sync.WaitGroup
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
						e.phone(s, shared)
					}
				}
			}()
		}
		go func() { wg.Wait(); close(done) }()
		time.Sleep(time.Duration(i) * time.Millisecond)
		var w *httptest.ResponseRecorder
		if i < 14 {
			raw := uniq()
			e.db.Create(&models.PasswordReset{UserID: a.UserID, TokenHash: auth.HashToken(raw), ExpiresAt: time.Now().Add(time.Hour)})
			started := time.Now()
			w = e.do(req{method: "POST", path: "/auth/password/reset", body: map[string]string{"token": raw, "password": a.Password}})
			e.expect("сброс", w, 200)
			if d := time.Since(started); d > 5*time.Second {
				t.Errorf("сброс ждал %s: поток запросов не должен его задерживать", d)
			}
		} else {
			w = e.deleteMe(s, a.Org, map[string]any{"homes": []any{}})
			e.expect("удаление", w, 204)
		}
		close(stop)
		<-done
	}
}

// SEC-32: вход или смена пароля прежним паролем, начатые до сброса, его не переживают и новый пароль не перезаписывают.
func TestOldPasswordRacesReset(t *testing.T) {
	e := newEnv(t, 1000)
	a := e.owner("oldpw")
	for i := range 8 {
		oldPw, newPw := a.Password, "victim-pass-"+uniq()
		s := e.login(a)
		stop := make(chan struct{})
		var wg sync.WaitGroup
		var mu sync.Mutex
		var got []string
		keep := func(w *httptest.ResponseRecorder) {
			if w.Code == 200 {
				mu.Lock()
				got = append(got, e.json(w)["refresh"].(string))
				mu.Unlock()
			}
		}
		for k := range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					if k%2 == 0 {
						keep(e.do(req{method: "POST", path: "/auth/login", body: map[string]string{"email": a.Email, "password": oldPw}}))
					} else {
						keep(e.do(req{method: "POST", path: "/auth/password", token: s.Token, body: map[string]string{"current_password": oldPw, "new_password": oldPw}}))
					}
				}
			}()
		}
		time.Sleep(time.Duration(60+i*7) * time.Millisecond)
		raw := uniq()
		e.db.Create(&models.PasswordReset{UserID: a.UserID, TokenHash: auth.HashToken(raw), ExpiresAt: time.Now().Add(time.Hour)})
		e.expect("сброс", e.do(req{method: "POST", path: "/auth/password/reset", body: map[string]string{"token": raw, "password": newPw}}), 200)
		time.Sleep(150 * time.Millisecond) // начатое до сброса успевает закончиться
		close(stop)
		wg.Wait()
		for _, r := range got {
			if w := e.do(req{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh": r}}); w.Code != 401 {
				t.Fatalf("прогон %d: вход прежним паролем пережил сброс", i)
			}
		}
		a.Password = newPw
		e.expect("новый пароль действует", e.do(req{method: "POST", path: "/auth/login", body: map[string]string{"email": a.Email, "password": newPw}}), 200)
	}
}
