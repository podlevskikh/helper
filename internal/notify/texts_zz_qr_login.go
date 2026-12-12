package notify

// Тексты пуша «Новый вход на сайте» (вход по QR) — на всех языках. Названия браузера и системы не переводим.
func init() {
	for l, t := range map[string][3]string{
		"en":  {"New sign-in on the website", "{browser} on {os}", "Via QR code"},
		"ru":  {"Новый вход на сайте", "{browser} на {os}", "Через QR-код"},
		"uk":  {"Новий вхід на сайті", "{browser} на {os}", "Через QR-код"},
		"es":  {"Nuevo inicio de sesión en el sitio web", "{browser} en {os}", "Con código QR"},
		"el":  {"Νέα σύνδεση στον ιστότοπο", "{browser} σε {os}", "Με κωδικό QR"},
		"ar":  {"تسجيل دخول جديد على الموقع", "{browser} على {os}", "عبر رمز QR"},
		"id":  {"Login baru di situs web", "{browser} di {os}", "Lewat kode QR"},
		"fil": {"Bagong pag-sign in sa website", "{browser} sa {os}", "Gamit ang QR code"},
		"ne":  {"वेबसाइटमा नयाँ साइन इन", "{os} मा {browser}", "QR कोडबाट"},
		"si":  {"වෙබ් අඩවියට නව පිවිසුමක්", "{os} මත {browser}", "QR කේතයෙන්"},
	} {
		catalogs[l]["qr_login.title"], catalogs[l]["qr_login.body"], catalogs[l]["qr_login.unknown"] = t[0], t[1], t[2]
	}
}
