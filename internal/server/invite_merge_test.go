package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/social"
)

func (s *socialEnv) inviteFor(o acct, role, email string) (string, uint) {
	w := s.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/invites", o.Org), token: o.Token, org: o.Org, body: M{"role": role, "email": email}})
	s.expect("приглашение", w, 201)
	js := s.json(w)
	return js["token"].(string), uint(js["id"].(float64))
}

func (s *socialEnv) inviteStatus(id uint) models.InviteStatus {
	var inv models.Invite
	s.db.First(&inv, id)
	return inv.Status
}

// SOC-41: вошёл через Google, Apple или пароль по ссылке тот, кто уже в доме, — ссылка ждёт того, кого звали.
func TestSocialMemberKeepsInvite(t *testing.T) {
	s := newSocialEnv(t, 1000)
	o, sub := s.newSocialOwner(social.Google)
	tok, id := s.inviteFor(o, "helper", "")
	if _, st := s.social(social.Google, sub, o.Email, nil, M{"invite_token": tok}); st != "ok" {
		t.Fatal("вход не прошёл")
	}
	if s.inviteStatus(id) != models.InvitePending {
		t.Error("ссылка сгорела")
	}
	p := s.owner("keep")
	tok, id = s.inviteFor(p, "helper", "")
	s.expect("пароль", s.post("/invites/"+tok+"/accept", M{"name": "Я", "email": p.Email, "password": p.Password}, ""), 200)
	if s.inviteStatus(id) != models.InvitePending {
		t.Error("ссылка сгорела при входе паролем")
	}
	if m := s.membership(p.UserID, p.Org); m.Role != models.RoleOwner {
		t.Errorf("роль %s", m.Role)
	}
}

// SOC-42: приглашение на почту через Google с другой почтой не принять; скрытая почта Apple — только не админ.
func TestSocialInviteEmail(t *testing.T) {
	s := newSocialEnv(t, 1000)
	o := s.owner("bound")
	want := gmail("bound")
	tok, id := s.inviteFor(o, "helper", want)
	w := s.post("/auth/social/google", s.token(social.Google, "s-"+uniq(), gmail("stranger"), nil, M{"invite_token": tok, "name": "Чужой"}), "")
	s.expect("чужая почта", w, 403)
	if s.json(w)["code"] != "invite_other_email" || s.inviteStatus(id) != models.InvitePending {
		t.Errorf("%s, приглашение %s", w.Body.String(), s.inviteStatus(id))
	}
	if _, st := s.social(social.Google, "s-"+uniq(), want, nil, M{"invite_token": tok, "name": "Свой"}); st != "ok" {
		t.Error("своя почта не принята")
	}
	tok, _ = s.inviteFor(o, "admin", gmail("boss"))
	s.expect("админ со скрытой почтой", s.post("/auth/social/apple",
		s.token(social.Apple, "s-"+uniq(), uniq()+"@privaterelay.appleid.com", nil, M{"invite_token": tok}), ""), 403)
}

// SEC-41: «это не я» отзывает и чужие ссылки, в которых этот аккаунт поменял роль.
func TestShutOutRevokesRoleSetBy(t *testing.T) {
	s := newSocialEnv(t, 1000)
	o := s.owner("setby")
	_, id := s.inviteFor(o, "helper", "")
	a := s.member(o, "admin", "setby")
	s.db.Model(&models.User{}).Where("id = ?", a.UserID).Update("email_verified_at", nil)
	email := gmail("setby")
	s.db.Model(&models.User{}).Where("id = ?", a.UserID).Update("email", email)
	s.expect("поднять роль", s.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/invites/%d", o.Org, id), token: a.Token, org: o.Org, body: M{"role": "admin"}}), 200)
	m, st := s.social(social.Google, "s-"+uniq(), email, nil, nil)
	if st != "confirm" {
		t.Fatalf("%v", m)
	}
	s.expect("не помню пароль", s.post("/auth/ticket/link", M{"ticket": m["ticket"], "reset": true}, ""), 200)
	if s.inviteStatus(id) != models.InviteRevoked {
		t.Error("ссылка с чужой ролью жива")
	}
}
