package handlers

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/mail"
)

// MAIL-06: сроки в письмах на русском и английском — те же, что у сервера.
func TestMailTerms(t *testing.T) {
	for _, l := range []string{"ru", "en"} {
		unit := func(ru, en string) string {
			if l == "ru" {
				return ru
			}
			return en
		}
		for want, text := range map[string]string{
			fmt.Sprintf(unit("%d час", "%d hour"), int(passwordResetTTL.Hours())):   mail.PasswordReset("a@b.c", l, "https://x").Text,
			fmt.Sprintf(unit("%d часов", "%d hours"), int(emailChangeTTL.Hours())):  mail.EmailChangeConfirm("a@b.c", l, "https://x").Text,
			fmt.Sprintf(unit("%d дней", "%d days"), int(emailRevertTTL.Hours())/24): mail.EmailChanged("a@b.c", l, "n***@b.c", "https://x").Text,
			fmt.Sprintf(unit("%d минут", "%d minutes"), int(codeTTL.Minutes())):     mail.Code("a@b.c", l, "123456", false).Text,
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: нет срока %q в письме:\n%s", l, want, text)
			}
		}
	}
	if emailChangeTTL.Hours() != 24 {
		t.Error("в письме «кто-то меняет вашу почту» по-русски «в течение суток»")
	}
}
