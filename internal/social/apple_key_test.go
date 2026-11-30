package social

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
)

// SOC-43: ключ Apple понимаем в любом виде, в каком его сохраняет панель переменных.
func TestParseAppleKeyForms(t *testing.T) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	full := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	body := strings.TrimSpace(strings.NewReplacer("-----BEGIN PRIVATE KEY-----", "", "-----END PRIVATE KEY-----", "").Replace(full))
	for name, s := range map[string]string{
		"файл": full, "переносы как \\n": strings.ReplaceAll(full, "\n", `\n`), "пробелы": strings.ReplaceAll(full, "\n", " "),
		"без BEGIN/END": body, "без BEGIN/END, пробелы": strings.ReplaceAll(body, "\n", " "), "в кавычках": `"` + strings.ReplaceAll(full, "\n", `\n`) + `"`, "CRLF": strings.ReplaceAll(full, "\n", "\r\n"),
	} {
		got, raw, err := parseAppleKey(s)
		if err != nil || !got.Equal(k) || string(raw) != string(der) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, s := range []string{"", "   ", "не ключ", body[:40]} {
		if _, _, err := parseAppleKey(s); err == nil {
			t.Errorf("%q принят за ключ", s)
		}
	}
}
