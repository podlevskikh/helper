package server

import (
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// ADS-01: метка рекламы пишется в новый аккаунт один раз, чистится; старому аккаунту и без входа — нет.
func TestAttribution(t *testing.T) {
	e := newEnv(t, 1000)
	read := func(id uint) models.User {
		var u models.User
		e.db.First(&u, id)
		return u
	}
	post := func(token string, body any) int {
		return e.do(req{method: "POST", path: "/auth/attribution", token: token, body: body}).Code
	}

	o := e.owner("ads")
	if c := post(o.Token, map[string]any{"utm_medium": "paid_social"}); c != 204 {
		t.Fatalf("без источника: %d", c)
	}
	if u := read(o.UserID); u.FirstTouchMedium != "" {
		t.Errorf("без utm_source записалось: %+v", u)
	}
	if c := post(o.Token, map[string]any{"utm_source": "Meta", "utm_medium": "paid_social", "utm_campaign": "2026-12_CY_ru_signup", "utm_content": "{{ad.id}}"}); c != 204 {
		t.Fatalf("метка: %d", c)
	}
	u := read(o.UserID)
	if u.FirstTouchSource != "meta" || u.FirstTouchMedium != "paid_social" || u.FirstTouchCampaign != "2026-12_cy_ru_signup" || u.FirstTouchContent != "ad.id" {
		t.Errorf("метка: %q %q %q %q", u.FirstTouchSource, u.FirstTouchMedium, u.FirstTouchCampaign, u.FirstTouchContent)
	}
	post(o.Token, map[string]any{"utm_source": "google", "utm_campaign": "other"})
	if u := read(o.UserID); u.FirstTouchSource != "meta" || u.FirstTouchCampaign != "2026-12_cy_ru_signup" {
		t.Errorf("первое касание переписано: %q %q", u.FirstTouchSource, u.FirstTouchCampaign)
	}

	old := e.owner("ads-old")
	e.db.Model(&models.User{}).Where("id = ?", old.UserID).Update("created_at", time.Now().Add(-48*time.Hour))
	post(old.Token, map[string]any{"utm_source": "meta"})
	if u := read(old.UserID); u.FirstTouchSource != "" {
		t.Errorf("старому аккаунту записалось: %q", u.FirstTouchSource)
	}

	if c := post("", map[string]any{"utm_source": "meta"}); c != 401 {
		t.Errorf("без входа: %d", c)
	}
	if c := post(o.Token, "x"); c != 400 {
		t.Errorf("не JSON: %d", c)
	}
}

// ADS-06: «Откуда узнали» — новые ответы instagram_facebook, tiktok, invited и skipped (крестик) принимаются.
func TestHeardFromAnswers(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("heard")
	before := map[string]int64{}
	count := func(answer string) int64 {
		var n int64
		e.db.Model(&models.AppEvent{}).Where("name = 'heard_from' AND props::jsonb ->> 'answer' = ?", answer).Count(&n)
		return n
	}
	for _, a := range []string{"instagram_facebook", "skipped", "other", "tiktok", "invited"} {
		before[a] = count(a)
	}
	e.expect("события", e.do(req{method: "POST", path: "/events", token: o.Token, body: map[string]any{"platform": "web", "events": []map[string]any{
		{"name": "heard_from", "answer": "instagram_facebook"},
		{"name": "heard_from", "answer": "skipped"},
		{"name": "heard_from", "answer": "other"},
		{"name": "heard_from", "answer": "tiktok"},
		{"name": "heard_from", "answer": "invited"},
	}}}), 204)
	for a, n := range before {
		if count(a) != n+1 {
			t.Errorf("%s не записан", a)
		}
	}
}
