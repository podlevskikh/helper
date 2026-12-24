package mail

import (
	"os"
	"strings"
)

// SupportAddress — почта поддержки: SUPPORT_EMAIL или support@helperday.app.
func SupportAddress() string {
	if a := strings.TrimSpace(os.Getenv("SUPPORT_EMAIL")); a != "" {
		return a
	}
	return "support@helperday.app"
}
