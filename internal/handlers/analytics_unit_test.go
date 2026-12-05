package handlers

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/middleware"
)

// ANL-05: источник отметки — ИИ-приложение (внутренний вызов), приложение (X-App-Platform) или сайт.
func TestMarkSource(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := func(platform string, mcp bool) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		r := httptest.NewRequest("POST", "/helper/api/tasks/1/complete", nil)
		if platform != "" {
			r.Header.Set("X-App-Platform", platform)
		}
		if mcp {
			r = r.WithContext(middleware.WithInternalActor(r.Context(), 5))
		}
		c.Request = r
		return c
	}
	for _, tc := range []struct {
		platform string
		mcp      bool
		want     string
	}{{"ios", false, "app"}, {"android", false, "app"}, {"web", false, "web"}, {"", false, "web"}, {"ios", true, "mcp"}} {
		if got := markSource(ctx(tc.platform, tc.mcp)); got != tc.want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
}

// ANL-03, ANL-04, ANL-06: значения полей событий сервера — только из списка.
func TestServerEventValues(t *testing.T) {
	for in, want := range map[string]string{"apple": "apple", "google": "google", providerEmail: "code", "": "password"} {
		if got := signupMethod(in); got != want {
			t.Errorf("signupMethod(%q) = %q", in, got)
		}
	}
	for in, want := range map[string]string{"link": "link", "paste": "paste", "manual": "manual", "": "unknown", "evil": "unknown"} {
		if got := joinMethod(in); got != want {
			t.Errorf("joinMethod(%q) = %q", in, got)
		}
	}
	for in, want := range map[string]string{"Claude": "claude", "ChatGPT connector": "chatgpt", "OpenAI": "chatgpt", "Мой бот": "other"} {
		if got := mcpApp(in); got != want {
			t.Errorf("mcpApp(%q) = %q", in, got)
		}
	}
	for name := range eventFields {
		if serverEvents[name] {
			t.Errorf("%s и в eventFields, и в serverEvents: клиент сможет прислать событие сервера", name)
		}
	}
}

// ANL-14: браузер, его версия и версия ОС — из User-Agent; заголовок устройства — только по шаблонам.
func TestEventDevice(t *testing.T) {
	cases := []struct{ ua, browser, ver, os string }{
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1", "safari", "18.1", "18.1"},
		{"Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.6778.81 Mobile Safari/537.36", "chrome", "131.0", "14"},
		{"Mozilla/5.0 (Linux; Android 13; SM-A515F) AppleWebKit/537.36 (KHTML, like Gecko) SamsungBrowser/26.0 Chrome/122.0.0.0 Mobile Safari/537.36", "samsung", "26.0", "13"},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/21F90 [FBAN/FBIOS;FBAV/489.0.0.40.98;]", "facebook", "489.0", "17.5"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.2903.70", "edge", "131.0", "10.0"},
		{"curl/8.0", "other", "", ""},
	}
	for _, c := range cases {
		com := analytics.Common{Client: "web"}
		eventDevice(&com, "", c.ua)
		if com.Browser != c.browser || com.BrowserVersion != c.ver || com.OSVersion != c.os {
			t.Errorf("%s: %s %s %s", c.ua, com.Browser, com.BrowserVersion, com.OSVersion)
		}
	}
	com := analytics.Common{Client: "app"}
	eventDevice(&com, "build=7&osv=17&model=<script>&tz=../../etc&screen=1x1&dlang=en-US", "Expo")
	if com.Build != "7" || com.OSVersion != "17" || com.DeviceModel != "" || com.TZ != "" || com.Screen != "" || com.DeviceLang != "en-US" || com.Browser != "" {
		t.Errorf("заголовок: %+v", com)
	}
}
