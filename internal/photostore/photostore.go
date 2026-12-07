// Package photostore — хранилище фото рецептов: закрытый бакет S3 (Railway Buckets), docs/ops/photos.md.
//
// Байты фото через наш сервер не идут: телефон кладёт файл в бакет по временной ссылке на запись (PresignPut),
// а показывает по временной ссылке на чтение (PresignGet). Публичных ссылок нет. Подписи считаются локально (HMAC),
// без запроса к бакету; в сеть ходят только Head, Delete, List.
package photostore

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"time"
)

// JPEG — единственный тип фото: приложение перед отправкой само уменьшает фото и пережимает в JPEG.
const JPEG = "image/jpeg"

// Object — что известно об объекте в бакете.
type Object struct {
	Key         string
	Size        int64
	ContentType string
	Modified    time.Time
}

// Store — то, что нужно приложению от бакета. Прод — S3, тесты — Fake.
type Store interface {
	// PresignPut — ссылка на запись одного объекта: подписаны тип и точный размер, чужой размер бакет отклонит.
	PresignPut(ctx context.Context, key, contentType string, size int64, ttl time.Duration) (string, error)
	// PresignGet — ссылка на чтение объекта на ttl.
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
	// Head — размер и тип объекта; ok=false — объекта нет.
	Head(ctx context.Context, key string) (obj Object, ok bool, err error)
	// ReadPrefix — первые n байт объекта (GET с Range): проверить, что внутри действительно JPEG.
	ReadPrefix(ctx context.Context, key string, n int) ([]byte, error)
	// Upload — положить объект с сервера (разовая загрузка фото из курса, cmd/photos-import). Приложение так не делает:
	// байты фото людей через сервер не идут.
	Upload(ctx context.Context, key, contentType string, data []byte) error
	// Delete — удалить объект (нет объекта — не ошибка).
	Delete(ctx context.Context, key string) error
	// List — все объекты с ключом, начинающимся с prefix.
	List(ctx context.Context, prefix string) ([]Object, error)
}

// Config — подключение к бакету (переменные PHOTOS_*).
type Config struct {
	Bucket, Endpoint, Region, AccessKeyID, SecretAccessKey string
	PathStyle                                              bool
}

// ConfigFromEnv — PHOTOS_BUCKET, PHOTOS_ENDPOINT, PHOTOS_REGION (auto), PHOTOS_ACCESS_KEY_ID, PHOTOS_SECRET_ACCESS_KEY,
// PHOTOS_PATH_STYLE=1. ok=false — чего-то из обязательного нет: фото выключены.
func ConfigFromEnv() (Config, bool) {
	c := Config{
		Bucket:          strings.TrimSpace(os.Getenv("PHOTOS_BUCKET")),
		Endpoint:        strings.TrimSpace(os.Getenv("PHOTOS_ENDPOINT")),
		Region:          strings.TrimSpace(os.Getenv("PHOTOS_REGION")),
		AccessKeyID:     strings.TrimSpace(os.Getenv("PHOTOS_ACCESS_KEY_ID")),
		SecretAccessKey: strings.TrimSpace(os.Getenv("PHOTOS_SECRET_ACCESS_KEY")),
		PathStyle:       strings.TrimSpace(os.Getenv("PHOTOS_PATH_STYLE")) == "1",
	}
	if c.Region == "" {
		c.Region = "auto"
	}
	return c, c.Bucket != "" && c.Endpoint != "" && c.AccessKeyID != "" && c.SecretAccessKey != ""
}

// FromEnv — бакет из окружения; nil — фото выключены (рецепты отдаются с "photos": []).
func FromEnv() Store {
	c, ok := ConfigFromEnv()
	if !ok {
		return nil
	}
	return NewS3(c)
}

// randomName — 160 случайных бит, буквы и цифры (без регистра: ключи бывают в путях без учёта регистра).
func randomName() string {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand не отказывает; без случайности ключи угадываемы — дальше нельзя
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

// RecipePrefix — папка фото рецепта.
func RecipePrefix(orgID, recipeID uint) string {
	return fmt.Sprintf("org/%d/recipes/%d/", orgID, recipeID)
}

// NewKeys — случайные ключи фото и его миниатюры: org/<дом>/recipes/<рецепт>/<случайное>.jpg и …_thumb.jpg.
func NewKeys(orgID, recipeID uint) (full, thumb string) {
	base := RecipePrefix(orgID, recipeID) + randomName()
	return base + ".jpg", base + "_thumb.jpg"
}

// NewToken — номер загрузки: 192 случайных бита, base64url (32 знака).
func NewToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// IsJPEG — файл начинается с сигнатуры JPEG (FF D8 FF).
func IsJPEG(head []byte) bool {
	return len(head) >= 3 && head[0] == 0xFF && head[1] == 0xD8 && head[2] == 0xFF
}

// BaseType — тип без параметров и в нижнем регистре: "Image/JPEG; q=1" → "image/jpeg".
func BaseType(ct string) string {
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	return strings.ToLower(strings.TrimSpace(ct))
}
