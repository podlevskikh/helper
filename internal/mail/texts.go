package mail

import (
	"fmt"
	"html"
	"strings"
)

// Тексты писем — в texts_<код>.go, на всех языках интерфейса (как пуши в internal/notify). Незнакомый
// язык — английский. Параметры в {фигурных} скобках. Словарь бренда — docs/brand/voice.md фронта.

var catalogs = map[string]map[string]string{}

// Коды языка устройства, которые означают язык приложения (как notify.langAliases).
var langAliases = map[string]string{"tl": "fil", "in": "id", "be": "ru"}

// lang — код языка письма по users.locale («ru», «uk-UA», «fil»).
func lang(locale string) string {
	base := strings.ToLower(locale)
	if i := strings.IndexAny(base, "-_"); i >= 0 {
		base = base[:i]
	}
	if a, ok := langAliases[base]; ok {
		base = a
	}
	if _, ok := catalogs[base]; ok {
		return base
	}
	return "en"
}

// tr — текст по ключу; kv — пары «параметр, значение».
func tr(l, key string, kv ...string) string {
	s, ok := catalogs[l][key]
	if !ok {
		s = catalogs["en"][key]
	}
	r := make([]string, 0, len(kv))
	for i := 0; i+1 < len(kv); i += 2 {
		r = append(r, "{"+kv[i]+"}", kv[i+1])
	}
	return strings.NewReplacer(r...).Replace(s)
}

// layout — простое письмо: заголовок, абзацы, кнопка и мелкая приписка. Арабский — справа налево.
func layout(l, title string, paragraphs []string, button, link, footnote string) string {
	dir, align := "ltr", "left"
	if l == "ar" {
		dir, align = "rtl", "right"
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<!doctype html><html lang="%s" dir="%s"><body style="margin:0;padding:24px;background:#F5EFE6;font-family:-apple-system,Segoe UI,Roboto,Arial,sans-serif;color:#2B2321">`, l, dir)
	fmt.Fprintf(&b, `<div dir="%s" style="max-width:480px;margin:0 auto;background:#FFFFFF;border-radius:18px;padding:28px;text-align:%s">`, dir, align)
	fmt.Fprintf(&b, `<h1 style="margin:0 0 16px;font-size:22px;color:#65132A">%s</h1>`, html.EscapeString(title))
	for _, p := range paragraphs {
		fmt.Fprintf(&b, `<p style="margin:0 0 12px;font-size:16px;line-height:1.5">%s</p>`, html.EscapeString(p))
	}
	if button != "" && link != "" {
		fmt.Fprintf(&b, `<p style="margin:20px 0"><a href="%s" style="display:inline-block;background:#65132A;color:#FAECD2;text-decoration:none;font-weight:700;padding:14px 22px;border-radius:14px">%s</a></p>`,
			html.EscapeString(link), html.EscapeString(button))
		fmt.Fprintf(&b, `<p dir="ltr" style="margin:0 0 12px;font-size:13px;color:#7A6E68;word-break:break-all">%s</p>`, html.EscapeString(link))
	}
	if footnote != "" {
		fmt.Fprintf(&b, `<p style="margin:16px 0 0;font-size:13px;color:#7A6E68">%s</p>`, html.EscapeString(footnote))
	}
	b.WriteString(`</div></body></html>`)
	return b.String()
}

func plain(title string, paragraphs []string, link, footnote string) string {
	parts := append([]string{title, ""}, paragraphs...)
	if link != "" {
		parts = append(parts, "", link)
	}
	if footnote != "" {
		parts = append(parts, "", footnote)
	}
	return strings.Join(parts, "\n")
}

func message(to, l, title string, ps []string, button, link, foot string) Message {
	return Message{To: to, Subject: title, Text: plain(title, ps, link, foot), HTML: layout(l, title, ps, button, link, foot)}
}

// Welcome — после регистрации дома или входа помощника по приглашению.
func Welcome(to, locale, name, orgName, appURL string, helper bool) Message {
	l := lang(locale)
	ps := []string{tr(l, "welcome.owner1", "email", to, "home", orgName), tr(l, "welcome.owner2")}
	if helper {
		ps = []string{tr(l, "welcome.helper1", "name", name, "home", orgName), tr(l, "welcome.helper2")}
	}
	return message(to, l, tr(l, "welcome.title"), ps, tr(l, "btn.open"), appURL, tr(l, "welcome.foot"))
}

// PasswordReset — ссылка на новый пароль.
func PasswordReset(to, locale, link string) Message {
	l := lang(locale)
	return message(to, l, tr(l, "reset.title"), []string{tr(l, "reset.p1"), tr(l, "reset.p2")}, tr(l, "reset.btn"), link, tr(l, "reset.foot"))
}

// PasswordChanged — уведомление после смены пароля.
func PasswordChanged(to, locale, appURL string) Message {
	l := lang(locale)
	return message(to, l, tr(l, "changed.title"), []string{tr(l, "changed.p1")}, tr(l, "btn.open"), appURL, tr(l, "changed.foot"))
}

// Code — 6-значный код входа или подтверждения. Кода нет в теме: темы попадают в журнал и на экран блокировки.
func Code(to, locale, code string, reauth bool) Message {
	l := lang(locale)
	lead := tr(l, "code.p1")
	if reauth {
		lead = tr(l, "code.reauth")
	}
	title, p2, foot := tr(l, "code.title"), tr(l, "code.p2"), tr(l, "code.foot")
	if reauth { // его просит тот, кто уже вошёл: непрошеный код значит, что в аккаунте кто-то есть
		title, foot = tr(l, "code.reauth_title"), tr(l, "code.reauth_foot")
	}
	body := layout(l, title, []string{lead, codeMark, p2}, "", "", foot)
	big := `<span dir="ltr" style="display:inline-block;font-size:32px;font-weight:800;letter-spacing:6px;color:#65132A">` + html.EscapeString(code) + `</span>`
	return Message{To: to, Subject: title, Text: plain(title, []string{lead, "", code, "", p2}, "", foot), HTML: strings.Replace(body, codeMark, big, 1)}
}

const codeMark = "{{code}}"

// MethodAdded, MethodRemoved — в аккаунт добавили или отключили вход через Apple или Google.
func MethodAdded(to, locale, provider, appURL string) Message {
	l := lang(locale)
	return message(to, l, tr(l, "added.title"), []string{tr(l, "added.p1", "provider", provider)}, tr(l, "btn.open"), appURL, tr(l, "method.foot"))
}

func MethodRemoved(to, locale, provider, appURL string) Message {
	l := lang(locale)
	return message(to, l, tr(l, "removed.title"), []string{tr(l, "removed.p1", "provider", provider)}, tr(l, "btn.open"), appURL, tr(l, "method.foot"))
}

// EmailChangeConfirm — на НОВЫЙ адрес: подтвердить, что почта ваша.
func EmailChangeConfirm(to, locale, link string) Message {
	l := lang(locale)
	return message(to, l, tr(l, "confirm.title"), []string{tr(l, "confirm.p1", "email", to), tr(l, "confirm.p2")}, tr(l, "confirm.btn"), link, tr(l, "confirm.foot"))
}

// EmailChangeTaken — на новый адрес, если он уже занят другим аккаунтом. Ответ API при этом такой же,
// как обычно, — по нему нельзя узнать, зарегистрирован ли адрес.
func EmailChangeTaken(to, locale, appURL string) Message {
	l := lang(locale)
	return message(to, l, tr(l, "taken.title"), []string{tr(l, "taken.p1", "email", to), tr(l, "taken.p2")}, tr(l, "btn.open"), appURL, tr(l, "taken.foot"))
}

// EmailChangeRequested — на СТАРЫЙ адрес: запрошена смена, ссылка «это не я».
func EmailChangeRequested(to, locale, maskedNew, cancelLink string) Message {
	l := lang(locale)
	ps := []string{tr(l, "requested.p1", "email", maskedNew), tr(l, "requested.p2"), tr(l, "requested.not_you")}
	return message(to, l, tr(l, "requested.title"), ps, tr(l, "requested.btn"), cancelLink, tr(l, "was_you.foot"))
}

// EmailChanged — на СТАРЫЙ адрес после подтверждения; revertLink — «это не я — вернуть почту» (14 дней).
func EmailChanged(to, locale, maskedNew, revertLink string) Message {
	l := lang(locale)
	return message(to, l, tr(l, "replaced.title"), []string{tr(l, "replaced.p1", "email", maskedNew), tr(l, "replaced.p2")}, tr(l, "replaced.btn"), revertLink, tr(l, "was_you.foot"))
}

// MaskEmail: nikita@example.com → n***@example.com (в письмах на другой адрес полный адрес не показываем).
func MaskEmail(email string) string {
	at := strings.LastIndex(email, "@")
	if at < 1 {
		return "***"
	}
	r := []rune(email[:at])
	return string(r[0]) + "***" + email[at:]
}
