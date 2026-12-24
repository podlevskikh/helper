package notify

import (
	"fmt"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// KindSupportReply — человеку: пришёл ответ в чате «Написать нам» (internal/support). Не выключается: это ответ на его
// вопрос. В тихие часы ждёт их конца, но приходит своим уведомлением, а не строкой сводки. Дом нужен только для
// часового пояса и тихих часов: в тексте и данных пуша его нет.
const KindSupportReply Kind = "support_reply"

// SupportChatURL — экран чата в приложении.
const SupportChatURL = "/write-us"

// SupportReply — ответ messageID доставлен человеку.
func SupportReply(db *gorm.DB, userID, orgID, messageID uint, agent, text string) {
	Enqueue(db, Item{OrgID: orgID, UserID: userID, Kind: KindSupportReply,
		DedupKey: fmt.Sprintf("support:%d", messageID),
		Params:   Params{Actor: agent, Title: clip(text, 160)}, URL: SupportChatURL})
}

func supportReplyText(l string, p Params) (title, body string) {
	title = p.Actor
	if title == "Таня" { // имя основательницы пишем буквами языка получателя
		title = tr(l, "support.tanya")
	}
	return title, p.Title
}

// unreadReplies — сколько доставленных ответов человек ещё не видел (как в GET /me/support). База не ответила — 0:
// пуш уйдёт без числа.
func unreadReplies(db *gorm.DB, userID uint) int {
	var n int64
	db.Model(&models.SupportMessage{}).Where("author = ? AND state = ? AND seen_at IS NULL AND thread_id IN (?)", models.SupportByAgent,
		models.SupportDelivered, db.Model(&models.SupportThread{}).Select("id").Where("user_id = ?", userID)).Count(&n)
	return int(n)
}
