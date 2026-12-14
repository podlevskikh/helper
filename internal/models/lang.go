package models

import "gorm.io/gorm"

// Язык автора текста (автоперевод, решение владелицы 14.12.2026): у текстов, которые пишут люди (задачи, «Ритм дома»,
// рецепты, покупки, «Дома», пакеты запаса, заметки о выходном, свои типы блюд и категории), колонка lang — язык
// интерфейса автора (users.locale) в момент записи. Приложение переводит с него, а не угадывает по тексту
// («Feta» латиницей — не обязательно английский). NULL — не знаем (записано до этой версии или сервером):
// приложение определяет язык само, пуши показывают текст как раньше. Ставится при создании и при правке текста
// (не при отметке «сделано», порциях, времени); запись через коннектор (MCP) — язык человека, который его подключил.

// uiLangs — языки интерфейса приложения (LOCALES в src/i18n/index.ts фронта; тот же список — handlers.supportedLocales).
var uiLangs = map[string]bool{
	"en": true, "ru": true, "es": true, "fil": true, "id": true, "el": true, "uk": true, "ne": true, "si": true, "ar": true,
}

// IsUILang — код — один из языков интерфейса.
func IsUILang(code string) bool { return uiLangs[code] }

// LangOf — язык из users.locale; не из списка или пусто — nil.
func LangOf(locale string) *string {
	if !uiLangs[locale] {
		return nil
	}
	l := locale
	return &l
}

// AuthorLang — язык интерфейса человека userID сейчас: им помечаем текст, который он пишет. Не нашли — nil.
func AuthorLang(db *gorm.DB, userID uint) *string {
	if userID == 0 {
		return nil
	}
	var u User
	if db.Session(&gorm.Session{NewDB: true}).Select("id", "locale").First(&u, userID).Error != nil {
		return nil
	}
	return LangOf(u.Locale)
}

// AuthorLangPtr — то же для необязательного автора (nil — сервер сам: языка нет).
func AuthorLangPtr(db *gorm.DB, userID *uint) *string {
	if userID == nil {
		return nil
	}
	return AuthorLang(db, *userID)
}

// LangStr — язык строкой для ответов и пушей: "" — неизвестен.
func LangStr(l *string) string {
	if l == nil {
		return ""
	}
	return *l
}
