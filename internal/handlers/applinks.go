package handlers

import (
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
)

// Универсальные ссылки iOS: ссылки из писем и приглашений открывают приложение, если оно установлено.
// iOS скачивает этот файл при установке приложения и сверяет с associatedDomains (app.json фронта).

const iosBundleID = "app.helperday"

// appleTeamID — Team ID учётки Apple, от которой выпускается приложение (не секрет: он виден в самом
// файле). Переменная APPLE_TEAM_ID важнее; с неверным значением файл не отдаём — ссылки открываются в браузере.
const appleTeamID = "HWS3L964NU"

var teamIDRe = regexp.MustCompile(`^[A-Z0-9]{10}$`)

// Экраны, которые ссылка открывает в приложении. Остальное (политика, вход Claude, лендинг) — в браузере.
// qr — вход на сайт по QR: код после #, в путь он не входит.
var appLinkScreens = []string{"reset-password", "confirm-email", "cancel-email", "revert-email", "invite", "qr"}

// AppleAppSiteAssociation — GET /.well-known/apple-app-site-association.
func AppleAppSiteAssociation(c *gin.Context) {
	team := strings.TrimSpace(os.Getenv("APPLE_TEAM_ID"))
	if team == "" {
		team = appleTeamID
	}
	if !teamIDRe.MatchString(team) {
		c.Status(http.StatusNotFound)
		return
	}
	appID := team + "." + iosBundleID
	components := make([]gin.H, 0, len(appLinkScreens))
	for _, s := range appLinkScreens {
		components = append(components, gin.H{"/": WebAppPrefix + "/" + s})
	}
	c.Header("Cache-Control", "public, max-age=3600")
	c.JSON(http.StatusOK, gin.H{
		"applinks":       gin.H{"details": []gin.H{{"appIDs": []string{appID}, "components": components}}},
		"webcredentials": gin.H{"apps": []string{appID}}, // сохранённый пароль сайта подставляется в приложении
	})
}
