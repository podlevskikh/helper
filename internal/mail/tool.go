package mail

import (
	"fmt"
	"html"
	"strings"
)

// Письма и страницы подписки с анкеты helperday.app/tool (handlers/tool.go). Тексты — texts_zz_tool.go, на всех языках.

// ToolConfirm — подтвердить подписку (двойное согласие): без нажатия писем не будет.
func ToolConfirm(to, l, link string) Message {
	l = lang(l)
	return message(to, l, tr(l, "tool.confirm.title"), []string{tr(l, "tool.confirm.p1")}, tr(l, "tool.confirm.btn"), link, tr(l, "tool.confirm.foot"))
}

// ToolWeek — через неделю после подтверждения: как прошла первая неделя. Ссылка отписаться — в приписке.
func ToolWeek(to, l, toolLink, unsubscribe string) Message {
	l = lang(l)
	return message(to, l, tr(l, "tool.week.title"), []string{tr(l, "tool.week.p1"), tr(l, "tool.week.p2")}, tr(l, "tool.week.btn"), toolLink,
		tr(l, "tool.week.foot", "link", unsubscribe))
}

// ToolPage — страница после ссылки из письма: подписка подтверждена, отписка. form — кнопка отправляет POST
// с токеном (link) на /tool/unsubscribe, иначе кнопка — ссылка. title, text, button — ключи текстов.
func ToolPage(l, title, text, button, link string, form bool) string {
	l = lang(l)
	dir := "ltr"
	if l == "ar" {
		dir = "rtl"
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<!doctype html><html lang="%s" dir="%s"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">`, l, dir)
	fmt.Fprintf(&b, `<title>%s · Helper's Day</title><meta name="robots" content="noindex"></head>`, html.EscapeString(tr(l, title)))
	b.WriteString(`<body style="margin:0;padding:24px;background:#F7F1E5;font-family:-apple-system,Segoe UI,Roboto,Arial,sans-serif;color:#1A1316">`)
	b.WriteString(`<div style="max-width:480px;margin:40px auto;background:#FFF8EE;border-radius:20px;padding:28px">`)
	fmt.Fprintf(&b, `<h1 style="margin:0 0 12px;font-size:24px;color:#65132A">%s</h1>`, html.EscapeString(tr(l, title)))
	if text != "" {
		fmt.Fprintf(&b, `<p style="margin:0 0 20px;font-size:16px;line-height:1.5">%s</p>`, html.EscapeString(tr(l, text)))
	}
	btn := `display:inline-block;background:#65132A;color:#FAECD2;border:0;text-decoration:none;font:inherit;font-weight:700;font-size:16px;padding:14px 22px;border-radius:14px;cursor:pointer`
	if form {
		fmt.Fprintf(&b, `<form method="post" action="/tool/unsubscribe"><input type="hidden" name="t" value="%s"><button type="submit" style="%s">%s</button></form>`,
			html.EscapeString(link), btn, html.EscapeString(tr(l, button)))
	} else {
		fmt.Fprintf(&b, `<a href="%s" style="%s">%s</a>`, html.EscapeString(link), btn, html.EscapeString(tr(l, button)))
	}
	b.WriteString(`</div></body></html>`)
	return b.String()
}
