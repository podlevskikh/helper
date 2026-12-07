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

// PHOTO-03: ссылка на запись подписывает тип и точный размер, живёт 10 минут, без контрольной суммы SDK.
func TestPresignPutSignsTypeAndLength(t *testing.T) {
	raw, err := s3ForTest(false).PresignPut(context.Background(), "org/1/recipes/2/x.jpg", JPEG, 250000, 10*time.Minute)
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
	if q.Get("X-Amz-Expires") != "600" {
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
	if FromEnv() == nil {
		t.Fatal("со всеми переменными фото включены")
	}
}
