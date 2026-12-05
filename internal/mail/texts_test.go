package mail

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

// UI-08 (сервер): письма — по словарю бренда docs/brand/voice.md фронта.
func TestTextsFollowBrandVocabulary(t *testing.T) {
	bad := regexp.MustCompile(`(?i)нанимател|работодател|сотрудни|персонал|поручени|прислуг|хозяйк|\bemployers?\b|\bstaff\b|\bmaids?\b|\berrands?\b|Helper Day`)
	var msgs []Message
	for _, loc := range []string{"ru", "en"} {
		msgs = append(msgs,
			Welcome("a@b.c", loc, "Мария", "Дом", "https://x", true),
			Welcome("a@b.c", loc, "Анна", "Дом", "https://x", false),
			PasswordReset("a@b.c", loc, "https://x"),
			PasswordChanged("a@b.c", loc, "https://x"),
			EmailChangeConfirm("a@b.c", loc, "https://x"),
			EmailChangeRequested("a@b.c", loc, "n***@b.c", "https://x"), EmailChanged("a@b.c", loc, "n***@b.c", "https://x"),
			EmailChangeTaken("a@b.c", loc, "https://x"),
			Code("a@b.c", loc, "123456", false), Code("a@b.c", loc, "123456", true),
			MethodAdded("a@b.c", loc, "Google", "https://x"), MethodRemoved("a@b.c", loc, "Apple", "https://x"),
		)
	}
	for _, m := range msgs {
		if w := bad.FindString(m.Subject + "\n" + m.Text); w != "" {
			t.Errorf("«%s» — не по словарю бренда: %s", w, m.Subject)
		}
	}
}

var langs = []string{"en", "ru", "es", "fil", "id", "el", "uk", "ne", "si", "ar"}

// MAIL-02: письма есть на всех языках интерфейса — те же ключи и параметры, что у английского.
func TestMailCatalogsComplete(t *testing.T) {
	param := regexp.MustCompile(`\{\w+\}`)
	params := func(s string) string {
		p := param.FindAllString(s, -1)
		sort.Strings(p)
		return strings.Join(p, ",")
	}
	if len(catalogs) != len(langs) {
		t.Errorf("языков %d, ждали %d", len(catalogs), len(langs))
	}
	for _, l := range langs {
		if len(catalogs[l]) != len(catalogs["en"]) {
			t.Errorf("%s: ключей %d, у английского %d", l, len(catalogs[l]), len(catalogs["en"]))
		}
		for k, en := range catalogs["en"] {
			s := catalogs[l][k]
			if strings.TrimSpace(s) == "" {
				t.Errorf("%s: нет %s", l, k)
			}
			if params(s) != params(en) {
				t.Errorf("%s %s: параметры %q, ждали %q", l, k, params(s), params(en))
			}
		}
	}
}

// MAIL-02: язык письма по users.locale; параметры подставлены; ссылка в тексте и в кнопке; арабский — справа налево.
func TestMailLanguages(t *testing.T) {
	for in, want := range map[string]string{"ru": "ru", "uk-UA": "uk", "tl": "fil", "in_ID": "id", "": "en", "xx": "en"} {
		if got := lang(in); got != want {
			t.Errorf("lang(%q) = %s, ждали %s", in, got, want)
		}
	}
	for _, l := range langs {
		for _, m := range []Message{
			Welcome("a@b.c", l, "Мария", "Дом", "https://x/app", true), Welcome("a@b.c", l, "Анна", "Дом", "https://x/app", false),
			PasswordReset("a@b.c", l, "https://x/r?token=1"), PasswordChanged("a@b.c", l, "https://x/app"),
			EmailChangeConfirm("a@b.c", l, "https://x/c"), EmailChangeTaken("a@b.c", l, "https://x/app"),
			EmailChangeRequested("a@b.c", l, "n***@b.c", "https://x/c"), EmailChanged("a@b.c", l, "n***@b.c", "https://x/v"),
			MethodAdded("a@b.c", l, "Google", "https://x/app"), MethodRemoved("a@b.c", l, "Apple", "https://x/app"),
		} {
			if strings.ContainsAny(m.Subject+m.Text, "{}") || !strings.Contains(m.Text, "https://x/") || !strings.Contains(m.HTML, `href="https://x/`) {
				t.Errorf("%s: %q — параметры или ссылка", l, m.Subject)
			}
			if rtl := strings.Contains(m.HTML, `dir="rtl"`); rtl != (l == "ar") {
				t.Errorf("%s: rtl=%v", l, rtl)
			}
		}
	}
}

// MAIL-03: ответ на письмо попадает в поддержку; отправитель по умолчанию — Helper's Day.
func TestMailReplyTo(t *testing.T) {
	t.Setenv("SMTP_USER", "u")
	t.Setenv("SMTP_PASSWORD", "p")
	t.Setenv("MAIL_FROM", "no-reply@helperday.app")
	t.Setenv("MAIL_FROM_NAME", "")
	t.Setenv("MAIL_REPLY_TO", "")
	for name, want := range map[string]string{"": "Helper's Day", "Helper Day": "Helper's Day", "Дом": "Дом"} {
		t.Setenv("MAIL_FROM_NAME", name)
		if c, _ := loadConfig(); c.fromName != want {
			t.Errorf("имя %q → %q, ждали %q", name, c.fromName, want)
		}
	}
	t.Setenv("MAIL_FROM_NAME", "")
	c, ok := loadConfig()
	if !ok {
		t.Fatal("почта не настроена")
	}
	msg := string(build(c, PasswordReset("a@b.c", "en", "https://x")))
	for _, want := range []string{"Reply-To: support@helperday.app\r\n", "From: Helper's Day <no-reply@helperday.app>\r\n"} {
		if !strings.Contains(msg, want) {
			t.Errorf("нет %q в\n%s", want, msg[:200])
		}
	}
}

// CODE-07: письмо с кодом на всех языках — код в тексте и в HTML, в теме его нет (темы попадают в журнал).
func TestCodeMail(t *testing.T) {
	for _, l := range langs {
		for _, reauth := range []bool{false, true} {
			m := Code("a@b.c", l, "048213", reauth)
			if !strings.Contains(m.Text, "048213") || !strings.Contains(m.HTML, "048213") || strings.Contains(m.Subject, "048213") || strings.ContainsAny(m.Text+m.HTML, "{}") {
				t.Errorf("%s: код в письме: %q", l, m.Subject)
			}
			// Непрошеный код подтверждения — тревога: своя тема и своя приписка.
			if reauth && (m.Subject == Code("a@b.c", l, "048213", false).Subject || strings.Contains(m.Text, tr(l, "code.foot"))) {
				t.Errorf("%s: письмо подтверждения как письмо входа", l)
			}
		}
	}
}

// MAIL-05: письма о смене почты — адрес там, где нужен, ссылка одна и та же в тексте и в кнопке;
// на старый адрес новый уходит только замаскированным.
func TestEmailChangeMails(t *testing.T) {
	const link = "https://x/l?token=abc"
	for _, l := range langs {
		for name, c := range map[string]struct {
			m     Message
			email string
		}{
			"confirm":   {EmailChangeConfirm("nina@b.c", l, link), "nina@b.c"},
			"taken":     {EmailChangeTaken("nina@b.c", l, link), "nina@b.c"},
			"requested": {EmailChangeRequested("old@b.c", l, MaskEmail("nina@b.c"), link), "n***@b.c"},
			"replaced":  {EmailChanged("old@b.c", l, MaskEmail("nina@b.c"), link), "n***@b.c"},
		} {
			if !strings.Contains(c.m.Text, c.email) || !strings.Contains(c.m.HTML, c.email) {
				t.Errorf("%s %s: нет адреса %s", l, name, c.email)
			}
			if strings.HasPrefix(c.email, "n*") && strings.Contains(c.m.Text+c.m.HTML, "nina@") {
				t.Errorf("%s %s: полный новый адрес в письме на старый", l, name)
			}
			if strings.Count(c.m.Text, link) != 1 || strings.Count(c.m.HTML, `href="`+link+`"`) != 1 {
				t.Errorf("%s %s: ссылка потеряна или повторяется", l, name)
			}
		}
	}
}

// FEED-02: у письма свой Reply-To; недопустимый адрес (подделка заголовков) заменяет общий.
func TestMailOwnReplyTo(t *testing.T) {
	c := config{from: "no-reply@helperday.app", replyTo: "support@helperday.app"}
	for in, want := range map[string]string{
		"": "support@helperday.app", "maria@example.com": "maria@example.com",
		"a@b.c\r\nBcc: x@y.z": "support@helperday.app", "Имя <a@b.c>": "support@helperday.app", "нет": "support@helperday.app",
	} {
		msg := string(build(c, Message{To: "support@helperday.app", Subject: "s", Text: "t", ReplyTo: in}))
		if !strings.Contains(msg, "Reply-To: "+want+"\r\n") || strings.Contains(msg, "Bcc") {
			t.Errorf("%q: ждали %q\n%s", in, want, msg)
		}
	}
}

// MAIL-07: в письмах нет длинного тире ни на одном языке (голос бренда, docs/brand/voice.md фронта).
// Регрессия 05.12.2026: «Не я — отменить» и приписки в 8 языках.
func TestMailTextsNoLongDash(t *testing.T) {
	for l, cat := range catalogs {
		for k, v := range cat {
			if strings.Contains(v, "—") {
				t.Errorf("%s %s: длинное тире: %q", l, k, v)
			}
		}
	}
}
