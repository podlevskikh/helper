package handlers

import (
	"net/url"
	"regexp"
	"strings"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/models"
)

// Устройство в событиях (решение владелицы 05.12.2026, план аналитики фронта §4): приложение шлёт заголовок
// X-App-Device «build=…&osv=…&model=…&tz=…&screen=…&dlang=…» (src/core/lib/device-info.ts фронта), браузер и его
// версию сервер берёт из User-Agent. Каждое значение — по своему шаблону: не подошло — не пишем.
// Без IP, рекламных ID (IDFA/GAID) и отпечатков устройства.
var deviceFields = map[string]*regexp.Regexp{
	"build":  regexp.MustCompile(`^[0-9A-Za-z.\-]{1,16}$`),
	"osv":    regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,4}){0,3}$`),
	"model":  regexp.MustCompile(`^[A-Za-z0-9 ,.()+_\-]{1,40}$`),
	"tz":     regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+\-]{0,30}(/[A-Za-z0-9_+\-]{1,30}){0,2}$`),
	"screen": regexp.MustCompile(`^[0-9]{2,5}x[0-9]{2,5}$`),
	"dlang":  regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8}){0,2}$`),
}

func eventDevice(com *analytics.Common, header, ua string) {
	if len(header) <= 400 {
		if q, err := url.ParseQuery(header); err == nil {
			get := func(k string) string {
				v := strings.TrimSpace(q.Get(k))
				if deviceFields[k].MatchString(v) {
					return v
				}
				return ""
			}
			com.Build, com.OSVersion, com.DeviceModel = get("build"), get("osv"), get("model")
			com.TZ, com.Screen, com.DeviceLang = get("tz"), get("screen"), get("dlang")
		}
	}
	if com.Client != "web" || ua == "" {
		return
	}
	com.Browser, com.BrowserVersion = uaBrowser(ua)
	if com.OSVersion == "" {
		com.OSVersion = uaOSVersion(ua)
	}
}

// Порядок важен: встроенные браузеры и Edge/Samsung/Opera пишут в User-Agent и «Chrome», и «Safari».
var uaBrowsers = []struct {
	name string
	re   *regexp.Regexp
}{
	{"instagram", regexp.MustCompile(`Instagram ([0-9]+(\.[0-9]+)?)`)},
	{"facebook", regexp.MustCompile(`FBAV/([0-9]+(\.[0-9]+)?)`)},
	{"edge", regexp.MustCompile(`EdgA?/([0-9]+(\.[0-9]+)?)`)},
	{"samsung", regexp.MustCompile(`SamsungBrowser/([0-9]+(\.[0-9]+)?)`)},
	{"opera", regexp.MustCompile(`OPR/([0-9]+(\.[0-9]+)?)`)},
	{"firefox", regexp.MustCompile(`(?:Firefox|FxiOS)/([0-9]+(\.[0-9]+)?)`)},
	{"chrome", regexp.MustCompile(`(?:CriOS|Chrome)/([0-9]+(\.[0-9]+)?)`)},
	{"safari", regexp.MustCompile(`Version/([0-9]+(\.[0-9]+)?).*Safari/`)},
}

func uaBrowser(ua string) (string, string) {
	for _, b := range uaBrowsers {
		if m := b.re.FindStringSubmatch(ua); m != nil {
			return b.name, m[1]
		}
	}
	return "other", ""
}

var uaOS = []*regexp.Regexp{
	regexp.MustCompile(`(?:iPhone|CPU) OS ([0-9]+(?:_[0-9]+){0,2})`),
	regexp.MustCompile(`Android ([0-9]+(?:\.[0-9]+){0,2})`),
	regexp.MustCompile(`Mac OS X ([0-9]+(?:_[0-9]+){0,2})`),
	regexp.MustCompile(`Windows NT ([0-9]+\.[0-9]+)`),
}

func uaOSVersion(ua string) string {
	for _, re := range uaOS {
		if m := re.FindStringSubmatch(ua); m != nil {
			return strings.ReplaceAll(m[1], "_", ".")
		}
	}
	return ""
}

// homeRole — роль человека в доме сейчас (для событий сервера, где роль не известна из запроса).
func homeRole(db *gorm.DB, home, user uint) string {
	var m models.Membership
	if db.Select("role").Where("organization_id = ? AND user_id = ?", home, user).Take(&m).Error != nil {
		return ""
	}
	return string(m.Role)
}
