package social

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"
)

// jwks — открытые ключи провайдера. Обновляются по Cache-Control (5 минут … сутки); неизвестный kid —
// внеочередная загрузка, но не чаще раза в минуту. Провайдер не отвечает — работаем на том, что есть.
type jwks struct {
	url  string
	http *http.Client

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	expires time.Time
	tried   time.Time
}

const (
	jwksMinTTL   = 5 * time.Minute
	jwksMaxTTL   = 24 * time.Hour
	jwksMinRetry = time.Minute
	jwksFailWait = 10 * time.Second
	jwksTimeout  = 8 * time.Second
)

func newJWKS(url string, c *http.Client) *jwks { return &jwks{url: url, http: c} }

func (j *jwks) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	k, ok := j.keys[kid]
	stale := time.Now().After(j.expires)
	if (!ok || stale) && time.Since(j.tried) >= jwksMinRetry {
		j.tried = time.Now()
		// Загрузка не зависит от того, дождётся ли ответа клиент: оборванный запрос не должен ронять вход остальным.
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jwksTimeout)
		err := j.load(loadCtx)
		cancel()
		if err != nil {
			j.tried = time.Now().Add(jwksFailWait - jwksMinRetry)
			if ok {
				return k, nil
			}
			return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		k, ok = j.keys[kid]
	}
	if !ok {
		if j.keys == nil {
			return nil, ErrUnavailable
		}
		return nil, ErrInvalidToken
	}
	return k, nil
}

var maxAge = regexp.MustCompile(`max-age=(\d+)`)

func (j *jwks) load(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, j.url, nil)
	if err != nil {
		return err
	}
	res, err := j.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("jwks: HTTP %d", res.StatusCode)
	}
	var doc struct {
		Keys []struct {
			Kid, Kty, N, E, Use string
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&doc); err != nil {
		return err
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range doc.Keys {
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if k.Kty != "RSA" || k.Kid == "" || (k.Use != "" && k.Use != "sig") || err1 != nil || err2 != nil || len(n) < 256 || len(e) == 0 || len(e) > 4 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if len(keys) == 0 {
		return fmt.Errorf("jwks: нет ключей")
	}
	ttl := time.Hour
	if m := maxAge.FindStringSubmatch(res.Header.Get("Cache-Control")); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			ttl = time.Duration(n) * time.Second
		}
	}
	j.keys, j.expires = keys, time.Now().Add(min(max(ttl, jwksMinTTL), jwksMaxTTL))
	return nil
}
