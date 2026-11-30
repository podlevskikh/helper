// Package socialtest — поддельный провайдер для тестов: свой JWKS, подпись ID-токенов, /auth/token и /auth/revoke Apple.
package socialtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"podlevskikh/awesomeProject/internal/social"
)

const (
	GoogleClient = "google-ios.apps.googleusercontent.com"
	GoogleWeb    = "google-web.apps.googleusercontent.com"
	Bundle       = "app.helperday"
	ServicesID   = "app.helperday.web"
)

// Fake — провайдер.
type Fake struct {
	Server *httptest.Server
	Key    *rsa.PrivateKey
	Kid    string
	P8     string

	mu        sync.Mutex
	Down      bool              // JWKS и Apple отвечают 500
	Codes     map[string]string // код авторизации → subject
	Revoked   []string
	JWKSCalls int
	Secrets   []string // client_secret, с которыми к нам приходили
}

// New поднимает провайдера.
func New(t testing.TB) *Fake {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(ec)
	f := &Fake{Key: key, Kid: "k1", Codes: map[string]string{}, P8: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Server.Close)
	return f
}

// Lock — менять поля во время работы сервера.
func (f *Fake) Lock(fn func()) { f.mu.Lock(); defer f.mu.Unlock(); fn() }

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		w.WriteHeader(500)
		return
	}
	switch r.URL.Path {
	case "/certs", "/auth/keys":
		f.JWKSCalls++
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": f.Kid, "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(f.Key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(f.Key.E)).Bytes()),
		}}})
	case "/auth/token":
		f.Secrets = append(f.Secrets, r.PostFormValue("client_secret"))
		sub, ok := f.Codes[r.PostFormValue("code")]
		if !ok {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		delete(f.Codes, r.PostFormValue("code"))
		idt, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sub": sub}).SignedString([]byte("x"))
		_ = json.NewEncoder(w).Encode(map[string]string{"refresh_token": "refresh-" + sub, "id_token": idt})
	case "/auth/revoke":
		f.Revoked = append(f.Revoked, r.PostFormValue("client_id")+":"+r.PostFormValue("token"))
	default:
		w.WriteHeader(404)
	}
}

// RevokedList — что отозвано.
func (f *Fake) RevokedList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.Revoked...)
}

// Service — сервис, который ходит к этому провайдеру.
func (f *Fake) Service() *social.Service {
	return social.New(social.Options{
		GoogleIOSClientID: GoogleClient, GoogleWebClientID: GoogleWeb, AppleBundleID: Bundle, AppleServicesID: ServicesID,
		AppleKeyID: "KEYID12345", ApplePrivateKeyPEM: f.P8,
		GoogleJWKSURL: f.Server.URL + "/certs", AppleBaseURL: f.Server.URL, HTTP: f.Server.Client(),
	})
}

// Claims — обычные поля ID-токена; лишнее меняют через over.
func Claims(provider, sub, email, nonce string, over map[string]any) jwt.MapClaims {
	c := jwt.MapClaims{"sub": sub, "email": email, "email_verified": true, "nonce": social.HashNonce(nonce),
		"iat": time.Now().Unix(), "exp": time.Now().Add(10 * time.Minute).Unix()}
	if provider == social.Google {
		c["iss"], c["aud"] = "https://accounts.google.com", GoogleClient
	} else {
		c["iss"], c["aud"], c["email_verified"] = "https://appleid.apple.com", Bundle, "true"
	}
	for k, v := range over {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	return c
}

// Sign подписывает токен ключом провайдера.
func (f *Fake) Sign(c jwt.MapClaims) string {
	t := jwt.NewWithClaims(jwt.SigningMethodRS256, c)
	t.Header["kid"] = f.Kid
	s, _ := t.SignedString(f.Key)
	return s
}
