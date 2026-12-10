package scheduler

import (
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/plans"
)

// WP-28: моменты сборки и утверждения — по часам дома, в том числе в неделю перевода часов.
func TestWeekPlanMoments(t *testing.T) {
	ny, _ := time.LoadLocation("America/New_York")
	week := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC) // пн; в вс 1.11 Нью-Йорк перешёл на зимнее время
	r := plans.DefaultRules()
	b := BuildMoment(week, r, ny)
	if got := b.UTC().Format(time.RFC3339); got != "2026-10-29T22:00:00Z" { // чт 18:00 по летнему времени (UTC−4)
		t.Errorf("сборка: %s", got)
	}
	if got := ApproveMoment(b, r, ny).UTC().Format(time.RFC3339); got != "2026-10-30T22:00:00Z" {
		t.Errorf("утверждение: %s", got)
	}
	for _, c := range []struct {
		name                   string
		bDay                   int
		bAt                    string
		aDay                   int
		aAt                    string
		wantBuild, wantApprove string
	}{
		{"вс 10:00 / вс 12:00", 0, "10:00", 0, "12:00", "2026-11-01T10:00:00-05:00", "2026-11-01T12:00:00-05:00"},
		{"пн неделей раньше", 1, "09:00", 5, "18:00", "2026-10-26T09:00:00-04:00", "2026-10-30T18:00:00-04:00"},
		{"утверждение раньше сборки в тот же день — через неделю", 4, "18:00", 4, "08:00", "2026-10-29T18:00:00-04:00", "2026-11-05T08:00:00-05:00"},
		{"тот же день и час", 5, "18:00", 5, "18:00", "2026-10-30T18:00:00-04:00", "2026-10-30T18:00:00-04:00"},
		{"утверждение в пн самой недели", 6, "18:00", 1, "07:00", "2026-10-31T18:00:00-04:00", "2026-11-02T07:00:00-05:00"},
	} {
		r := plans.DefaultRules()
		r.BuildWeekday, r.BuildAt, r.ApproveWeekday, r.ApproveAt = c.bDay, c.bAt, c.aDay, c.aAt
		b := BuildMoment(week, r, ny)
		a := ApproveMoment(b, r, ny)
		if b.Format(time.RFC3339) != c.wantBuild || a.Format(time.RFC3339) != c.wantApprove {
			t.Errorf("%s: сборка %s, утверждение %s", c.name, b.Format(time.RFC3339), a.Format(time.RFC3339))
		}
	}
}
