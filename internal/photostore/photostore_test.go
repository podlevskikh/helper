package photostore

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

var _ Store = (*S3)(nil)
var _ Store = (*Fake)(nil)

func s3ForTest(pathStyle bool) *S3 {
	return NewS3(Config{Bucket: "photos-abc", Endpoint: "https://t3.storageapi.dev", Region: "auto",
		AccessKeyID: "AKIDTEST", SecretAccessKey: "secret-test", PathStyle: pathStyle})
}

// PHOTO-03: ссылка на запись подписывает тип и точный размер, живёт 5 минут, без контрольной суммы SDK.
func TestPresignPutSignsTypeAndLength(t *testing.T) {
	raw, err := s3ForTest(false).PresignPut(context.Background(), "org/1/recipes/2/x.jpg", JPEG, 250000, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "photos-abc.t3.storageapi.dev" || u.Path != "/org/1/recipes/2/x.jpg" {
		t.Errorf("адрес (виртуальный хост): %s", raw)
	}
	q := u.Query()
	signed := q.Get("X-Amz-SignedHeaders")
	for _, h := range []string{"content-length", "content-type", "host"} {
		if !strings.Contains(signed, h) {
			t.Errorf("не подписан %s: %s", h, signed)
		}
	}
	if q.Get("X-Amz-Expires") != "300" {
		t.Errorf("срок: %s", q.Get("X-Amz-Expires"))
	}
	for k := range q {
		if strings.Contains(strings.ToLower(k), "checksum") {
			t.Errorf("в ссылке контрольная сумма SDK: %s", k)
		}
	}
	if strings.Contains(raw, "secret-test") {
		t.Error("в ссылке секретный ключ")
	}
}

func TestPresignGetPathStyle(t *testing.T) {
	raw, err := s3ForTest(true).PresignGet(context.Background(), "org/1/recipes/2/x_thumb.jpg", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	if u.Host != "t3.storageapi.dev" || u.Path != "/photos-abc/org/1/recipes/2/x_thumb.jpg" || u.Query().Get("X-Amz-Expires") != "3600" {
		t.Errorf("ссылка на чтение: %s", raw)
	}
}

func TestKeysAreRandom(t *testing.T) {
	re := regexp.MustCompile(`^org/7/recipes/9/([a-z2-7]{32})\.jpg$`)
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		full, thumb := NewKeys(7, 9)
		m := re.FindStringSubmatch(full)
		if m == nil || thumb != strings.TrimSuffix(full, ".jpg")+"_thumb.jpg" || seen[m[1]] {
			t.Fatalf("ключи: %s %s", full, thumb)
		}
		seen[m[1]] = true
		if tok := NewToken(); len(tok) != 32 || !regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(tok) {
			t.Fatalf("номер загрузки: %q", tok)
		}
	}
}

func TestConfigFromEnv(t *testing.T) {
	for _, k := range []string{"PHOTOS_BUCKET", "PHOTOS_ENDPOINT", "PHOTOS_REGION", "PHOTOS_ACCESS_KEY_ID", "PHOTOS_SECRET_ACCESS_KEY", "PHOTOS_PATH_STYLE"} {
		t.Setenv(k, "")
	}
	if FromEnv() != nil {
		t.Fatal("без переменных фото должны быть выключены")
	}
	t.Setenv("PHOTOS_BUCKET", "b")
	t.Setenv("PHOTOS_ENDPOINT", "https://t3.storageapi.dev")
	t.Setenv("PHOTOS_ACCESS_KEY_ID", "id")
	if _, ok := ConfigFromEnv(); ok {
		t.Fatal("без секретного ключа — выключены")
	}
	t.Setenv("PHOTOS_SECRET_ACCESS_KEY", "s")
	c, ok := ConfigFromEnv()
	if !ok || c.Region != "auto" || c.PathStyle {
		t.Fatalf("конфиг: %+v %v", c, ok)
	}
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "production")
	if FromEnv() == nil {
		t.Fatal("со всеми переменными на проде фото включены")
	}
}

// PHOTO-26: сервер берёт бакет из окружения только на проде, у локальной заглушки или с PHOTOS_ALLOW_NONPROD=1.
func TestFromEnvOnlyProdOrLocal(t *testing.T) {
	set := func(endpoint, envName, allow string) {
		t.Setenv("PHOTOS_BUCKET", "b")
		t.Setenv("PHOTOS_ENDPOINT", endpoint)
		t.Setenv("PHOTOS_ACCESS_KEY_ID", "k")
		t.Setenv("PHOTOS_SECRET_ACCESS_KEY", "s")
		t.Setenv("RAILWAY_ENVIRONMENT_NAME", envName)
		t.Setenv("PHOTOS_ALLOW_NONPROD", allow)
	}
	for _, c := range []struct {
		endpoint, env, allow string
		want                 bool
	}{
		{"https://t3.storageapi.dev", "", "", false},
		{"https://t3.storageapi.dev", "staging", "", false},
		{"https://t3.storageapi.dev", "production", "", true},
		{"https://t3.storageapi.dev", "", "1", true},
		{"http://127.0.0.1:9000", "", "", true},
		{"http://localhost:9000", "", "", true},
	} {
		set(c.endpoint, c.env, c.allow)
		if got := FromEnv() != nil; got != c.want {
			t.Errorf("%+v: бакет подключён = %v", c, got)
		}
		if FromEnvForTool() == nil {
			t.Errorf("%+v: команде бакет нужен всегда", c)
		}
	}
	// PHOTO-30: выключатель.
	set("https://t3.storageapi.dev", "production", "")
	t.Setenv("PHOTOS_OFF", "1")
	if FromEnv() != nil {
		t.Error("PHOTOS_OFF=1 — фото должны быть выключены")
	}
}
