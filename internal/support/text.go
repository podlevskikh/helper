package support

import (
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// PlainText — текст без управляющих символов, кроме переводов строк.
func PlainText(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	if !strings.ContainsFunc(s, visible) { // одни невидимые знаки: Telegram такое не принимает
		return ""
	}
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r != '\n' && (unicode.IsControl(r) || r == utf8.RuneError) {
			return -1
		}
		return r
	}, s))
}

func visible(r rune) bool {
	switch r {
	case 0x115F, 0x1160, 0x2800, 0x3164, 0xFFA0: // пустые «буквы» корейского письма и Брайля
		return false
	}
	return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsPunct(r) || unicode.IsSymbol(r))
}

// oneLine — короткая строка без невидимых символов и переводов строк.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, s)), " ")
	if r := []rune(s); len(r) > n {
		s = strings.TrimSpace(string(r[:n]))
	}
	return s
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

// chunks — куски не длиннее n единиц UTF-16 (так считает Telegram).
func chunks(s string, n int) []string {
	var out []string
	var b strings.Builder
	size := 0
	for _, r := range s {
		w := max(utf16.RuneLen(r), 1)
		if size+w > n {
			out = append(out, b.String())
			b.Reset()
			size = 0
		}
		b.WriteRune(r)
		size += w
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

var screens = []struct{ prefix, name string }{
	{"/home", "Мой день"}, {"/today", "Сегодня"}, {"/inbox", "Покупки"}, {"/lists", "Покупки"}, {"/shopping", "Покупки"},
	{"/settings", "Настройки"}, {"/account", "Аккаунт"}, {"/recipes", "Рецепты"}, {"/recipe", "Рецепт"}, {"/week", "Неделя"},
	{"/menu", "Меню"}, {"/task", "Задача"}, {"/routines", "Регулярные задачи"}, {"/team", "Команда"}, {"/kitchen", "Кухня"},
	{"/stock", "Запас"}, {"/pantry", "Есть дома"}, {"/notifications", "Уведомления"}, {"/onboarding", "Онбординг"},
}

// screenName — последний экран из строки «/home > /task/:id» по-русски; незнакомый — как есть.
func screenName(list string) string {
	parts := strings.Split(list, " > ")
	last := parts[len(parts)-1]
	for _, s := range screens {
		if last == s.prefix || strings.HasPrefix(last, s.prefix+"/") {
			return s.name
		}
	}
	return last
}
