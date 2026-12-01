package mail

// Письмо «Подключено ИИ-приложение» — на всех языках. Отдельным файлом и в конце (init после остальных texts_*).
func init() {
	for l, t := range map[string][4]string{
		"en":  {"AI app connected", "{app} can now work with your home “{home}”.", "{app} is now allowed to do more in your home “{home}”.", "If it wasn't you, disconnect it in Settings → Connections and change your password."},
		"ru":  {"Подключено ИИ-приложение", "{app} теперь работает с домом «{home}».", "Приложению {app} разрешили больше в доме «{home}».", "Если это не вы, отключите его: «Настройки» → «Подключения» — и смените пароль."},
		"uk":  {"Підключено ШІ-застосунок", "{app} тепер працює з домом «{home}».", "Застосунку {app} дозволили більше в домі «{home}».", "Якщо це не ви, вимкніть його: «Налаштування» → «Підключення» — і змініть пароль."},
		"es":  {"App de IA conectada", "{app} ya puede trabajar con su casa «{home}».", "Ahora {app} puede hacer más en su casa «{home}».", "Si no fue usted, desconéctela en Ajustes → Conexiones y cambie la contraseña."},
		"el":  {"Συνδέθηκε εφαρμογή AI", "Το {app} μπορεί πλέον να δουλεύει με το σπίτι «{home}».", "Το {app} μπορεί πλέον να κάνει περισσότερα στο σπίτι «{home}».", "Αν δεν ήσασταν εσείς, αποσυνδέστε το στις Ρυθμίσεις → Συνδέσεις και αλλάξτε τον κωδικό σας."},
		"ar":  {"تم ربط تطبيق ذكاء اصطناعي", "يمكن لـ {app} الآن العمل مع منزلك «{home}».", "أصبح مسموحًا لـ {app} بالمزيد في منزلك «{home}».", "إذا لم يكن هذا منك، فيُرجى إلغاء الربط من الإعدادات ← الاتصالات وتغيير كلمة المرور."},
		"id":  {"Aplikasi AI terhubung", "{app} kini bisa bekerja dengan rumah Anda “{home}”.", "{app} kini diizinkan melakukan lebih banyak di rumah Anda “{home}”.", "Jika bukan Anda, putuskan di Pengaturan → Koneksi dan ganti kata sandi."},
		"fil": {"Nakakonekta ang AI app", "Puwede nang gumana ang {app} sa inyong bahay na “{home}”.", "Mas marami nang puwedeng gawin ang {app} sa inyong bahay na “{home}”.", "Kung hindi kayo ito, idiskonekta sa Settings → Mga koneksyon at palitan ang password."},
		"ne":  {"AI एप जोडियो", "{app} ले अब तपाईंको घर “{home}” सँग काम गर्न सक्छ।", "{app} लाई अब तपाईंको घर “{home}” मा थप अनुमति छ।", "तपाईं हुनुहुन्न भने सेटिङ → जडानहरूमा विच्छेद गर्नुहोस् र पासवर्ड बदल्नुहोस्।"},
		"si":  {"AI ඇප් එක සම්බන්ධ කළා", "{app} දැන් ඔබේ “{home}” ගෙදර එක්ක වැඩ කරනවා.", "{app} එකට දැන් ඔබේ “{home}” ගෙදර තව දේවල්වලට ඉඩ තියෙනවා.", "ඔබ නොවේ නම්, සැකසුම් → සම්බන්ධතා තුළ විසන්ධි කර මුරපදය වෙනස් කරන්න."},
	} {
		catalogs[l]["connected.title"], catalogs[l]["connected.p1"], catalogs[l]["connected.more"], catalogs[l]["connected.foot"] = t[0], t[1], t[2], t[3]
	}
}

// AppConnected — человек подключил к дому ИИ-приложение (more — разрешил подключённому больше).
func AppConnected(to, locale, app, home, appURL string, more bool) Message {
	l := lang(locale)
	key := "connected.p1"
	if more {
		key = "connected.more"
	}
	return message(to, l, tr(l, "connected.title"), []string{tr(l, key, "app", app, "home", home)}, tr(l, "btn.open"), appURL, tr(l, "connected.foot"))
}
