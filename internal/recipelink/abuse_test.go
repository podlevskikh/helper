package recipelink

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Проверка 24.12.2026: чем пытались сломать сервер и чужие деньги. Каждая атака здесь — бывшая дыра.

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func swapTransport(t *testing.T, tr http.RoundTripper) {
	old := pageClient.Transport
	pageClient.Transport = tr
	t.Cleanup(func() { pageClient.Transport = old })
}

// Имя соцсети другими знаками: сеть превратит его в instagram.com, значит и мы должны.
var disguised = []string{"https://ｉnstagram.com/reel/abc", "https://www.instagram。com/reel/abc", "https://ⓣiktok.com/x",
	"https://faceboo%E2%84%AA.com/x", "https://insta\u00adgram.com/x", "https://www.tiktokv.com/share/video/1/", "https://instagram.com./x", "https://INSTAGRAM.com/x"}

func TestSocialDisguised(t *testing.T) {
	tr := pageClient.Transport.(*http.Transport).Clone()
	var dialed []string
	tr.DialContext = func(_ context.Context, _, a string) (net.Conn, error) {
		dialed = append(dialed, a)
		return nil, errors.New("test")
	}
	swapTransport(t, tr)
	for _, s := range disguised {
		if u, ok := parseURL(s); ok {
			if _, err := fetchPage(context.Background(), u); !errors.Is(err, errSocial) {
				t.Errorf("%s: %v", s, err)
			}
		}
	}
	if len(dialed) > 0 {
		t.Errorf("сервер соединялся с %v", dialed)
	}
	if u, ok := parseURL("https://рецепты.рф/плов"); !ok || host(u) != "xn--e1aebusxf.xn--p1ai" && !strings.HasPrefix(host(u), "xn--") {
		t.Error("обычное имя кириллицей не принято")
	}
}

func TestRedirectDisguised(t *testing.T) {
	for _, to := range disguised {
		n := 0
		swapTransport(t, roundTrip(func(r *http.Request) (*http.Response, error) {
			if n++; n > 1 {
				return nil, errors.New("открыли " + r.URL.Host)
			}
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": {to}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}))
		u, _ := parseURL("https://short.example/x")
		if _, _ = fetchPage(context.Background(), u); n > 1 {
			t.Errorf("перенаправление на %s прошло", to)
		}
	}
}

func cpu() time.Duration {
	var r syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &r)
	return time.Duration(r.Utime.Nano() + r.Stime.Nano())
}

// Враждебная страница предельного размера: секунды процессора и сотни мегабайт она занимать не должна.
func TestHostilePages(t *testing.T) {
	fill := func(s string) string { return strings.Repeat(s, maxPage/len(s)) }
	for name, page := range map[string]string{
		"скобки в типе":    `<script type="application/ld+json">{"@type":"` + fill("<") + `"}</script>`,
		"скобки в составе": `<script type="application/ld+json">{"@type":"Recipe","recipeIngredient":["` + fill("<a ") + `"]}</script>`,
		"вложенные теги":   fill("<p><b><i><u><s>"),
		"вложенный div":    fill("<div>"),
		"незакрытые nav":   fill("<nav>"),
		"массивы":          `<script type="application/ld+json">` + fill("[") + `</script>`,
		"числа":            `<script type="application/ld+json">{"@type":"Recipe","recipeIngredient":[1` + fill(",1") + `]}</script>`,
		"атрибуты":         "<p " + fill("a=b ") + ">",
		"сущности":         "<p>" + fill("&amp;"),
	} {
		runtime.GC()
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		from := cpu()
		pageText(page)
		spent := cpu() - from
		runtime.ReadMemStats(&b)
		if mb := (b.TotalAlloc - a.TotalAlloc) >> 20; spent > 2*time.Second || mb > 300 {
			t.Errorf("%s: процессор %v, память %d МБ", name, spent, mb)
		} else {
			t.Logf("%s: %v, %d МБ", name, spent, mb)
		}
	}
}

func TestAtOnce(t *testing.T) {
	var leave []func()
	for i := 0; i < atOnce; i++ {
		l, ok := Enter(77)
		if !ok {
			t.Fatal("место есть, а не пустили")
		}
		leave = append(leave, l)
	}
	if _, ok := Enter(77); ok {
		t.Error("четвёртый разбор разом")
	}
	if l, ok := Enter(78); !ok {
		t.Error("другой человек ни при чём")
	} else {
		l()
	}
	for _, l := range leave {
		l()
	}
	if len(busy) != 0 {
		t.Errorf("места не освободились: %v", busy)
	}
}
