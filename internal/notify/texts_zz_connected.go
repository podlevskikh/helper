package notify

// Тексты пуша «К дому подключено ИИ-приложение» — на всех языках. Отдельным файлом и в конце (init после остальных texts_*).
func init() {
	for l, t := range map[string][2]string{
		"en":  {"An AI app is connected to the home", "{name} · {app}"},
		"ru":  {"К дому подключено ИИ-приложение", "{name} · {app}"},
		"uk":  {"До дому підключено ШІ-застосунок", "{name} · {app}"},
		"es":  {"Se conectó una app de IA a la casa", "{name} · {app}"},
		"el":  {"Συνδέθηκε εφαρμογή AI στο σπίτι", "{name} · {app}"},
		"ar":  {"تم ربط تطبيق ذكاء اصطناعي بالمنزل", "{name} · {app}"},
		"id":  {"Aplikasi AI terhubung ke rumah", "{name} · {app}"},
		"fil": {"May AI app na nakakonekta sa bahay", "{name} · {app}"},
		"ne":  {"घरसँग AI एप जोडियो", "{name} · {app}"},
		"si":  {"ගෙදරට AI ඇප් එකක් සම්බන්ධ කළා", "{name} · {app}"},
	} {
		catalogs[l]["connected.title"], catalogs[l]["connected.body"] = t[0], t[1]
	}
}
