package recipelink

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/net/html/charset"
	"golang.org/x/net/idna"
)

const (
	maxPage      = 2 << 20 // байт страницы после распаковки
	fetchTimeout = 12 * time.Second
	maxRedirects = 4
	maxURL       = 2000
)

var (
	errSocial = errors.New("social network")
	errRead   = errors.New("page unreadable")
)

// toVideo — ссылка сайта привела на YouTube.
type toVideo struct{ u *url.URL }

func (*toVideo) Error() string { return "youtube" }

// parseURL — ссылка человека: http(s), имя с точкой, без пароля в адресе и чужих портов. «site.com/x» — тоже ссылка.
func parseURL(raw string) (*url.URL, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxURL || strings.ContainsAny(raw, " \t\r\n") {
		return nil, false
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || !allowedURL(u) {
		return nil, false
	}
	u.Fragment = ""
	return u, true
}

func allowedURL(u *url.URL) bool {
	if u.Scheme != "http" && u.Scheme != "https" || u.User != nil || u.Opaque != "" {
		return false
	}
	if p := u.Port(); p != "" && p != "80" && p != "443" {
		return false
	}
	h := host(u)
	return strings.Contains(h, ".") && !strings.HasSuffix(h, ".internal") && !strings.HasSuffix(h, ".local") && net.ParseIP(h) == nil
}

// host — имя сайта таким, каким его увидит сеть: «ｉnstagram.com» и «instagram。com» — это instagram.com. Сравнивать
// имена можно только так. "" — имя неправильное.
func host(u *url.URL) string {
	h := u.Hostname()
	if strings.IndexFunc(h, func(r rune) bool { return r > unicode.MaxASCII }) >= 0 {
		var err error
		if h, err = idna.Lookup.ToASCII(h); err != nil {
			return ""
		}
	}
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

func hostIs(u *url.URL, domains ...string) bool {
	h := host(u)
	for _, d := range domains {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// social — площадки, которые сервер не открывает никогда: их условия запрещают автоматический сбор.
func social(u *url.URL) bool {
	return hostIs(u, "instagram.com", "instagr.am", "ig.me", "cdninstagram.com", "tiktok.com", "tiktokcdn.com",
		"tiktokv.com", "tiktokv.us", "facebook.com", "fbcdn.net", "fb.com", "fb.watch", "fb.me", "threads.net", "threads.com")
}

// Сети, куда ходить нельзя, сверх того, что отсеивают методы netip.Addr (частные, локальные, multicast).
var blockedNets = func() (out []netip.Prefix) {
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4",
		"::/96", "fec0::/10", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20", "5f00::/16",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range blockedNets {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// checkAddr вызывается уже после DNS, на адресе самого соединения: подменить ответ DNS между проверкой и
// соединением (rebinding) нельзя. В тестах подменяется.
var checkAddr = func(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !publicIP(ap.Addr()) || ap.Port() != 80 && ap.Port() != 443 {
		return errRead
	}
	return nil
}

var pageClient = &http.Client{
	Timeout: fetchTimeout,
	Transport: &http.Transport{
		Proxy: nil, // прокси из окружения обошёл бы checkAddr
		DialContext: (&net.Dialer{Timeout: 5 * time.Second, Control: func(n, a string, c syscall.RawConn) error {
			return checkAddr(n, a, c)
		}}).DialContext,
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  8 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		DisableKeepAlives:      true,
		ForceAttemptHTTP2:      true,
	},
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		switch {
		case social(r.URL): // короткая ссылка на рилс: не открываем и просим скриншот
			return errSocial
		case isYouTube(r.URL): // короткая ссылка на ролик: описание берём через API, страницу не открываем
			return &toVideo{r.URL}
		case len(via) >= maxRedirects || !allowedURL(r.URL):
			return errRead
		}
		r.Header.Del("Referer")
		return nil
	},
}

// fetchPage — HTML страницы в UTF-8. errSocial — ссылка привела в соцсеть, errRead — страницу не отдали.
func fetchPage(ctx context.Context, u *url.URL) (string, error) {
	if social(u) {
		return "", errSocial
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", errRead
	}
	// Представляемся честно: чужим браузером или поисковиком не притворяемся.
	r.Header.Set("User-Agent", "HelpersDay/1.0 (+https://helperday.app)")
	r.Header.Set("Accept", "text/html,application/xhtml+xml")
	res, err := pageClient.Do(r)
	if err != nil {
		if errors.Is(err, errSocial) {
			return "", errSocial
		}
		if v := (*toVideo)(nil); errors.As(err, &v) {
			return "", v
		}
		return "", errRead // сам err не отдаём: в нём адрес
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: status %d", errRead, res.StatusCode)
	}
	ct := res.Header.Get("Content-Type")
	if mt, _, _ := mime.ParseMediaType(ct); mt != "text/html" && mt != "application/xhtml+xml" {
		return "", errRead
	}
	body, err := charset.NewReader(io.LimitReader(res.Body, maxPage), ct)
	if err != nil {
		return "", errRead
	}
	raw, err := io.ReadAll(io.LimitReader(body, 2*maxPage))
	if err != nil {
		return "", errRead
	}
	return strings.ToValidUTF8(string(raw), ""), nil
}
