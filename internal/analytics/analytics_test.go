package analytics

import (
	"context"
	"strings"
	"testing"
	"time"
)

type fakeSink struct {
	sent   []Event
	once   map[uint]map[string]any
	forgot []uint
	closed bool
}

func (f *fakeSink) Send(e Event)                      { f.sent = append(f.sent, e) }
func (f *fakeSink) SetOnce(id uint, p map[string]any) { f.once[id] = p }
func (f *fakeSink) Forget(id uint)                    { f.forgot = append(f.forgot, id) }
func (f *fakeSink) Close(context.Context) error       { f.closed = true; return nil }

// ANL-08: без POSTHOG_API_KEY витрин нет; свои аккаунты не уходят; Close дошлёт и выключит.
func TestSinks(t *testing.T) {
	t.Setenv("POSTHOG_API_KEY", "")
	Init()
	if Enabled() {
		t.Fatal("без ключа PostHog включён")
	}
	f := &fakeSink{once: map[uint]map[string]any{}}
	SetSinks(f)
	Forward(Event{Name: "signup_completed", UserID: 7})
	Forward(Event{Name: "signup_completed", UserID: 8, Common: Common{Internal: true}})
	SetOnce(7, map[string]any{"first_touch_source": "meta"})
	Forget(7)
	Close(context.Background())
	if len(f.sent) != 1 || f.sent[0].UserID != 7 || f.once[7]["first_touch_source"] != "meta" || len(f.forgot) != 1 || !f.closed || Enabled() {
		t.Errorf("витрина: %+v", f)
	}
}

// ANL-08: псевдонимы — не номер и не почта, у человека и дома с тем же номером разные; соль меняет псевдоним.
func TestPseudonyms(t *testing.T) {
	t.Setenv("POSTHOG_ID_SALT", "")
	u, h := DistinctID(42), HomeKey(42)
	if !strings.HasPrefix(u, "u_") || !strings.HasPrefix(h, "h_") || u[2:] == h[2:] || strings.Contains(u, "42") && len(u) < 10 {
		t.Errorf("псевдонимы: %s %s", u, h)
	}
	if DistinctID(0) != "" || DistinctID(42) != u {
		t.Error("псевдоним не постоянный")
	}
	t.Setenv("POSTHOG_ID_SALT", "x")
	if DistinctID(42) == u {
		t.Error("соль не меняет псевдоним")
	}
	p := posthogProps(Event{Name: "x", Props: map[string]any{"answer": "web"}, Common: Common{OS: "ios", Client: "app"}, HomeID: 3, Role: "owner"})
	if p["answer"] != "web" || p["os"] != "ios" || p["home_id"] != HomeKey(3) || p["role"] != "owner" || p["$process_person_profile"] != false || p["v"] != SchemaVersion {
		t.Errorf("свойства PostHog: %v", p)
	}
}

// ANL-09: Conversions API — только с переменными; почта только хэшем, адрес без строки запроса.
func TestMetaPayload(t *testing.T) {
	t.Setenv("META_PIXEL_ID", "")
	t.Setenv("META_CAPI_TOKEN", "")
	if MetaEnabled() {
		t.Fatal("Meta включён без переменных")
	}
	SendMetaRegistration(MetaRegistration{Email: "a@b.c"}) // выключено — ничего не уходит и не виснет
	WaitMeta(context.Background())
	body := metaPayload(MetaRegistration{Email: " A@B.c ", FBC: "fb.1.1.abc", SourceURL: "https://www.helperday.app/app/", Time: time.Unix(100, 0)})
	ev := body["data"].([]any)[0].(map[string]any)
	ud := ev["user_data"].(map[string]any)
	if ev["event_name"] != "CompleteRegistration" || ev["event_time"] != int64(100) || ud["em"].([]string)[0] != sha("a@b.c") || ud["fbc"] != "fb.1.1.abc" {
		t.Errorf("Meta: %v", body)
	}
	if strings.Contains(strings.ToLower(ud["em"].([]string)[0]), "a@b") {
		t.Error("почта ушла открытым текстом")
	}
}
