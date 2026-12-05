package handlers

import (
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// TEAM-SETUP-01: шаги «настроить день» считает сервер — выходные и хотя бы одна повторяющаяся задача.
func TestDaySetupFor(t *testing.T) {
	now := time.Now()
	helper := func(mod func(*models.Membership)) models.Membership {
		m := models.Membership{Role: models.RoleHelper, Status: models.MembershipActive, DaySetupFrom: &now}
		if mod != nil {
			mod(&m)
		}
		return m
	}
	cases := []struct {
		name     string
		m        models.Membership
		routines int
		want     *DaySetup
	}{
		{"новый помощник, ничего", helper(nil), 0, &DaySetup{Total: 2}},
		{"выходные из приглашения", helper(func(m *models.Membership) { m.DaysOffSetAt = &now }), 0, &DaySetup{DaysOff: true, Done: 1, Total: 2}},
		{"только задачи", helper(nil), 3, &DaySetup{Routines: true, Done: 1, Total: 2}},
		{"всё настроено — напоминания нет", helper(func(m *models.Membership) { m.DaysOffSetAt = &now }), 1, nil},
		{"карточку закрыли — шаги остаются", helper(func(m *models.Membership) { m.DaySetupHiddenAt = &now }), 0, &DaySetup{Total: 2, Hidden: true}},
		{"пришёл до функции", helper(func(m *models.Membership) { m.DaySetupFrom = nil }), 0, nil},
		{"админу не нужно", helper(func(m *models.Membership) { m.Role = models.RoleAdmin }), 0, nil},
		{"участнику не нужно", helper(func(m *models.Membership) { m.Role = models.RoleManager }), 0, nil},
		{"ушёл из команды", helper(func(m *models.Membership) { m.Status = models.MembershipDisabled }), 0, nil},
	}
	for _, c := range cases {
		got := daySetupFor(c.m, c.routines)
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Errorf("%s: %+v, ждали %+v", c.name, got, c.want)
		}
	}
}
