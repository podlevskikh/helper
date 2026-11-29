package social_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"podlevskikh/awesomeProject/internal/social"
	"podlevskikh/awesomeProject/internal/social/socialtest"
)

// SOC-01: ID-токен принимаем только со своей подписью, издателем, адресатом, сроком и nonce.
func TestVerifyIDToken(t *testing.T) {
	f := socialtest.New(t)
	s := f.Service()
	ctx := context.Background()
	const nonce = "n-1"
	for _, p := range []string{social.Google, social.Apple} {
		ok, err := s.Verify(ctx, p, f.Sign(socialtest.Claims(p, "sub1", "Anna@Gmail.com", nonce, nil)), nonce)
		if err != nil || ok.Subject != "sub1" || ok.Email != "anna@gmail.com" || !ok.EmailTrusted {
			t.Fatalf("%s: %+v %v", p, ok, err)
		}
		for name, over := range map[string]map[string]any{
			"издатель":         {"iss": "https://evil.example"},
			"адресат":          {"aud": "someone-else"},
			"два адресата":     {"aud": []string{socialtest.GoogleClient, "x"}},
			"нет адресата":     {"aud": nil},
			"истёк":            {"exp": time.Now().Add(-5 * time.Minute).Unix()},
			"нет срока":        {"exp": nil},
			"давно выдан":      {"iat": time.Now().Add(-time.Hour).Unix()},
			"выдан в будущем":  {"iat": time.Now().Add(time.Hour).Unix()},
			"нет iat":          {"iat": nil},
			"чужой nonce":      {"nonce": social.HashNonce("other")},
			"nonce без хэша":   {"nonce": nonce},
			"нет nonce":        {"nonce": nil},
			"нет пользователя": {"sub": nil},
		} {
			if _, err := s.Verify(ctx, p, f.Sign(socialtest.Claims(p, "sub1", "a@gmail.com", nonce, over)), nonce); !errors.Is(err, social.ErrInvalidToken) {
				t.Errorf("%s, %s: %v", p, name, err)
			}
		}
		// Чужой ключ с нашим kid, HS256 открытым ключом, none.
		evil, _ := rsa.GenerateKey(rand.Reader, 2048)
		cl := socialtest.Claims(p, "sub1", "a@gmail.com", nonce, nil)
		for name, sign := range map[string]func() string{
			"чужая подпись": func() string {
				tk := jwt.NewWithClaims(jwt.SigningMethodRS256, cl)
				tk.Header["kid"] = f.Kid
				x, _ := tk.SignedString(evil)
				return x
			},
			"HS256": func() string {
				tk := jwt.NewWithClaims(jwt.SigningMethodHS256, cl)
				tk.Header["kid"] = f.Kid
				x, _ := tk.SignedString(f.Key.N.Bytes())
				return x
			},
			"none": func() string {
				tk := jwt.NewWithClaims(jwt.SigningMethodNone, cl)
				tk.Header["kid"] = f.Kid
				x, _ := tk.SignedString(jwt.UnsafeAllowNoneSignatureType)
				return x
			},
			"мусор": func() string { return "a.b.c" },
			"пусто": func() string { return "" },
		} {
			if _, err := s.Verify(ctx, p, sign(), nonce); !errors.Is(err, social.ErrInvalidToken) {
				t.Errorf("%s, %s: %v", p, name, err)
			}
		}
	}
	// Токен одного провайдера не подходит другому.
	if _, err := s.Verify(ctx, social.Apple, f.Sign(socialtest.Claims(social.Google, "s", "a@gmail.com", nonce, nil)), nonce); err == nil {
		t.Error("токен Google принят как Apple")
	}
}

// SOC-02: почте верим, только если провайдер за неё отвечает.
func TestEmailTrust(t *testing.T) {
	f := socialtest.New(t)
	s := f.Service()
	for _, c := range []struct {
		provider, email string
		over            map[string]any
		want            bool
	}{
		{social.Google, "a@gmail.com", nil, true},
		{social.Google, "a@gmail.com", map[string]any{"email_verified": false}, false},
		{social.Google, "a@family.example", nil, false}, // ящик мог сменить хозяина
		{social.Google, "a@family.example", map[string]any{"hd": "family.example"}, true},
		{social.Google, "a@evilgmail.com", nil, false},
		{social.Apple, "x@privaterelay.appleid.com", map[string]any{"is_private_email": "true"}, true},
		{social.Apple, "a@family.example", map[string]any{"email_verified": true}, true},
		{social.Apple, "a@family.example", map[string]any{"email_verified": "false"}, false},
		{social.Apple, "", nil, false},
	} {
		id, err := s.Verify(context.Background(), c.provider, f.Sign(socialtest.Claims(c.provider, "s", c.email, "n", c.over)), "n")
		if err != nil || id.EmailTrusted != c.want {
			t.Errorf("%s %s %v: %+v %v", c.provider, c.email, c.over, id, err)
		}
	}
}

// SOC-03: провайдер лежит — работаем на кэше, без кэша — «недоступен».
func TestJWKSOutage(t *testing.T) {
	f := socialtest.New(t)
	s := f.Service()
	ctx := context.Background()
	tok := func() string { return f.Sign(socialtest.Claims(social.Google, "s", "a@gmail.com", "n", nil)) }
	if _, err := s.Verify(ctx, social.Google, tok(), "n"); err != nil {
		t.Fatal(err)
	}
	f.Lock(func() { f.Down = true })
	if _, err := s.Verify(ctx, social.Google, tok(), "n"); err != nil {
		t.Errorf("с кэшем: %v", err)
	}
	// Незнакомый kid не заставляет ходить к провайдеру на каждый запрос.
	f.Lock(func() { f.Down = false })
	calls := f.JWKSCalls
	for range 5 {
		tk := jwt.NewWithClaims(jwt.SigningMethodRS256, socialtest.Claims(social.Google, "s", "a@gmail.com", "n", nil))
		tk.Header["kid"] = "unknown"
		x, _ := tk.SignedString(f.Key)
		if _, err := s.Verify(ctx, social.Google, x, "n"); !errors.Is(err, social.ErrInvalidToken) {
			t.Errorf("незнакомый kid: %v", err)
		}
	}
	if f.JWKSCalls != calls {
		t.Errorf("лишние загрузки ключей: %d", f.JWKSCalls-calls)
	}
	// Оборванный запрос клиента не роняет загрузку ключей остальным.
	f3 := socialtest.New(t)
	s3 := f3.Service()
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s3.Verify(gone, social.Google, f3.Sign(socialtest.Claims(social.Google, "s", "a@gmail.com", "n", nil)), "n"); err != nil {
		t.Errorf("оборванный запрос: %v", err)
	}
	f2 := socialtest.New(t)
	f2.Down = true
	if _, err := f2.Service().Verify(ctx, social.Google, f2.Sign(socialtest.Claims(social.Google, "s", "a@gmail.com", "n", nil)), "n"); !errors.Is(err, social.ErrUnavailable) {
		t.Errorf("без ключей: %v", err)
	}
}

// SOC-04: нет переменных — способы выключены; Apple без ключа отзыва не включается.
func TestDisabledWithoutConfig(t *testing.T) {
	for _, k := range []string{"GOOGLE_CLIENT_ID_IOS", "GOOGLE_CLIENT_ID_WEB", "APPLE_BUNDLE_ID", "APPLE_SERVICES_ID", "APPLE_SIGNIN_KEY_ID", "APPLE_SIGNIN_PRIVATE_KEY"} {
		t.Setenv(k, "")
	}
	s := social.FromEnv()
	if s.Enabled(social.Apple) || s.Enabled(social.Google) || s.Enabled("facebook") || (*social.Service)(nil).Enabled(social.Apple) {
		t.Error("включено без настроек")
	}
	f := socialtest.New(t)
	for name, o := range map[string]social.Options{
		"нет ключа":   {AppleBundleID: "app.helperday"},
		"битый ключ":  {AppleBundleID: "app.helperday", AppleKeyID: "K", ApplePrivateKeyPEM: "not a key"},
		"нет Key ID":  {AppleBundleID: "app.helperday", ApplePrivateKeyPEM: f.P8},
		"нет клиента": {AppleKeyID: "K", ApplePrivateKeyPEM: f.P8},
	} {
		if social.New(o).Enabled(social.Apple) {
			t.Errorf("%s: Apple включён", name)
		}
	}
}

// SOC-05: код Apple → зашифрованный refresh-токен → отзыв; чужой код и чужой клиент не принимаются.
func TestAppleExchangeAndRevoke(t *testing.T) {
	f := socialtest.New(t)
	s := f.Service()
	ctx := context.Background()
	f.Codes["c1"], f.Codes["c2"] = "sub1", "someone-else"
	enc, err := s.ExchangeAppleCode(ctx, socialtest.Bundle, "c1", "", "sub1")
	if err != nil || enc == "" || enc == "refresh-sub1" {
		t.Fatalf("%q %v", enc, err)
	}
	if _, err := s.ExchangeAppleCode(ctx, socialtest.Bundle, "c1", "", "sub1"); !errors.Is(err, social.ErrCodeRejected) {
		t.Errorf("код дважды: %v", err)
	}
	if _, err := s.ExchangeAppleCode(ctx, socialtest.Bundle, "c2", "", "sub1"); !errors.Is(err, social.ErrCodeRejected) {
		t.Errorf("чужой код: %v", err)
	}
	if _, err := s.ExchangeAppleCode(ctx, "other.app", "c1", "", "sub1"); !errors.Is(err, social.ErrCodeRejected) {
		t.Errorf("чужой клиент: %v", err)
	}
	if err := s.RevokeApple(ctx, socialtest.Bundle, enc); err != nil {
		t.Fatal(err)
	}
	if got := f.RevokedList(); len(got) != 1 || got[0] != socialtest.Bundle+":refresh-sub1" {
		t.Errorf("отозвано %v", got)
	}
	// Представляемся Apple правильно: ES256, наша команда, наш клиент.
	tok, _, err := jwt.NewParser().ParseUnverified(f.Secrets[0], jwt.MapClaims{})
	if err != nil {
		t.Fatal(err)
	}
	cl := tok.Claims.(jwt.MapClaims)
	if tok.Method.Alg() != "ES256" || tok.Header["kid"] != "KEYID12345" || cl["iss"] != social.DefaultTeamID || cl["sub"] != socialtest.Bundle || cl["aud"] != "https://appleid.apple.com" {
		t.Errorf("client_secret: %v %v", tok.Header, cl)
	}
	// Ключ Apple сменили — старый токен не расшифровать, но и не падаем.
	if err := socialtest.New(t).Service().RevokeApple(ctx, socialtest.Bundle, enc); !errors.Is(err, social.ErrCodeRejected) {
		t.Errorf("другой ключ: %v", err)
	}
}
