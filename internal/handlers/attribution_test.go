package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// ADS-02: метка чистится — строчные, только [a-z0-9_.-], до 64 символов.
func TestCleanUTM(t *testing.T) {
	long := ""
	for i := 0; i < 80; i++ {
		long += "a"
	}
	for in, want := range map[string]string{
		"Meta":                      "meta",
		" paid_social ":             "paid_social",
		"2026-12_CY_ru_signup":      "2026-12_cy_ru_signup",
		"{{ad.id}}":                 "ad.id",
		"Анна Петрова":              "",
		"ig story/reel":             "ig_story_reel",
		"<script>alert(1)</script>": "script_alert_1_script",
		long:                        long[:64],
	} {
		if got := cleanUTM(in); got != want {
			t.Errorf("cleanUTM(%q) = %q, ждали %q", in, got, want)
		}
	}
}

// ADS-03: что считается заходом на лендинг и какие поля у события.
func TestLandingViewProps(t *testing.T) {
	gin.SetMode(gin.TestMode)
	view := func(method, ua, accept, query string) (map[string]any, bool) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(method, "/ru/?"+query, nil)
		c.Request.Header.Set("User-Agent", ua)
		c.Request.Header.Set("Accept", accept)
		return landingViewProps(c, "ru", "home")
	}
	const iphone = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Instagram 350.0"
	props, ok := view(http.MethodGet, iphone, "text/html", "utm_source=Meta&utm_medium=paid_social&utm_campaign=2026-12_cy_ru_signup&utm_content=123_ig&fbclid=xyz&email=a@b.c")
	if !ok || props["source"] != "meta" || props["medium"] != "paid_social" || props["campaign"] != "2026-12_cy_ru_signup" ||
		props["content"] != "123_ig" || props["lang"] != "ru" || props["page"] != "home" || len(props) != 6 {
		t.Errorf("заход из Instagram: %v %v", ok, props)
	}
	if props, ok := view(http.MethodGet, iphone, "text/html", ""); !ok || len(props) != 2 {
		t.Errorf("заход без меток: %v %v", ok, props)
	}
	// ADS-07: код ссылки важнее меток, которые дописала соцсеть; не код — как без него.
	if props, ok := view(http.MethodGet, iphone, "text/html", "c=2bcd3fg&utm_source=ig&utm_medium=social"); !ok ||
		props["source"] != "link" || props["content"] != "2bcd3fg" || len(props) != 4 {
		t.Errorf("заход по коду: %v %v", ok, props)
	}
	for _, q := range []string{"c=k7", "c=2bcd3fgh", "c=2BCD3FG", "c=%3Cscript"} {
		if props, _ := view(http.MethodGet, iphone, "text/html", q); len(props) != 2 {
			t.Errorf("%s принят за код: %v", q, props)
		}
	}
	if props, _ := view(http.MethodGet, iphone, "text/html", "c=zzz&utm_source=meta"); props["source"] != "meta" {
		t.Errorf("не код рядом с utm_*: %v", props)
	}
	for name, c := range map[string][3]string{
		"превью Meta": {http.MethodGet, "facebookexternalhit/1.1 (+http://www.facebook.com/externalhit_uatext.php)", "text/html"},
		"Googlebot":   {http.MethodGet, "Mozilla/5.0 (compatible; Googlebot/2.1)", "text/html"},
		"смоук":       {http.MethodGet, "python-requests/2.32", "text/html"},
		"без UA":      {http.MethodGet, "", "text/html"},
		"HEAD":        {http.MethodHead, iphone, "text/html"},
		"не страница": {http.MethodGet, iphone, "application/json"},
	} {
		if _, ok := view(c[0], c[1], c[2], "utm_source=meta"); ok {
			t.Errorf("%s посчитан как заход", name)
		}
	}
}

// ADS-03: какие страницы сайта считаются (главные на языках и гайды), остальные — нет.
func TestLandingPageKind(t *testing.T) {
	for path, want := range map[string][2]string{
		"/ru":                               {"ru", "home"},
		"/el":                               {"el", "home"},
		"/guides":                           {"en", "guide"},
		"/guides/nanny-daily-routine":       {"en", "guide"},
		"/ru/guides/rasporyadok-dnya-nyani": {"ru", "guide"},
		"/app":                              {"", ""},
		"/privacy":                          {"", ""},
	} {
		lang, page, ok := landingPageKind(path)
		if ok != (want[1] != "") || lang != want[0] || page != want[1] {
			t.Errorf("%s: %q %q %v", path, lang, page, ok)
		}
	}
}

// ADS-03: дневной лимит записей на процесс; новые сутки — счёт сначала.
func TestLandingViewDailyCap(t *testing.T) {
	day := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	landingViews.Lock()
	landingViews.day, landingViews.count = "", 0
	landingViews.Unlock()
	for i := 0; i < landingViewsPerDay; i++ {
		if !landingViewAllowed(day) {
			t.Fatalf("лимит сработал на %d", i)
		}
	}
	if landingViewAllowed(day) {
		t.Error("сверх лимита записалось")
	}
	if !landingViewAllowed(day.Add(24 * time.Hour)) {
		t.Error("на следующие сутки лимит не сбросился")
	}
}
