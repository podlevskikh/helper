package notify

import (
	"fmt"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// KindAppConnected — основному админу: другой админ подключил к дому ИИ-приложение. Не выключается, канал «Команда».
const KindAppConnected Kind = "app_connected"

// AppConnected — к дому подключили ИИ-приложение.
func AppConnected(db *gorm.DB, orgID, userID, grantID uint, app string) {
	for _, m := range activeMembers(db, orgID, models.RoleOwner) {
		if m.UserID == userID {
			continue
		}
		Enqueue(db, Item{OrgID: orgID, UserID: m.UserID, Kind: KindAppConnected,
			DedupKey: fmt.Sprintf("app-connected:%d:%d", grantID, m.UserID),
			Params:   Params{Name: MemberName(db, orgID, userID), Title: app}, URL: "/members"})
	}
}
