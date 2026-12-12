package notify

import (
	"fmt"

	"gorm.io/gorm"
)

// KindQRLogin — человеку на его другие устройства: «Новый вход на сайте» (вход по QR из приложения). Предупреждение
// о безопасности: не выключается и не ждёт конца тихих часов. Не дому, а человеку (OrgID 0).
const KindQRLogin Kind = "qr_login"

// QRSignIn — на сайт вошли по QR, подтвердив на телефоне skipSession (на него не шлём). browser, os — из User-Agent
// сайта (Chrome, macOS); пусто — не узнали.
func QRSignIn(db *gorm.DB, userID uint, skipSession, browser, os string) {
	Enqueue(db, Item{UserID: userID, Kind: KindQRLogin, SkipSession: skipSession,
		DedupKey: fmt.Sprintf("qr-login:%d:%d", userID, Now().UnixNano()),
		Params:   Params{Browser: browser, OS: os}})
}

// qrLoginBody — «Chrome на macOS»; известно одно — только оно; ничего — «Через QR-код».
func qrLoginBody(l string, p Params) string {
	switch {
	case p.Browser != "" && p.OS != "":
		return tr(l, "qr_login.body", "browser", p.Browser, "os", p.OS)
	case p.Browser != "":
		return p.Browser
	case p.OS != "":
		return p.OS
	}
	return tr(l, "qr_login.unknown")
}
