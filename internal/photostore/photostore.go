// Package photostore — хранилище фото рецептов: закрытый бакет S3 (Railway Buckets), docs/ops/photos.md.
//
// Байты фото через наш сервер не идут: телефон кладёт файл в бакет по временной ссылке на запись (PresignPut),
// а показывает по временной ссылке на чтение (PresignGet). Публичных ссылок нет. Подписи считаются локально (HMAC),
// без запроса к бакету; в сеть ходят только Head, Delete, List.
package photostore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"fmt"
	"image/jpeg"
	"log"
	"net/url"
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
	// Copy — копия объекта src под ключом dst (тип и содержимое те же). Подтверждённое фото живёт под новым ключом,
	// на который нет ссылки на запись: подменить проверенный файл нельзя.
	Copy(ctx context.Context, src, dst string) error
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

// FromEnv — бакет сервера из окружения; nil — фото выключены (рецепты отдаются с "photos": []).
//
// Сервер с бакетом удаляет файлы (уборка, удалённые дома), сверяясь со своей базой. Локальный сервер, тесты или копия
// базы с ключами настоящего бакета стёрли бы фото прода, поэтому бакет подключается только на проде
// (RAILWAY_ENVIRONMENT_NAME=production), к локальной заглушке (адрес localhost) или явно — PHOTOS_ALLOW_NONPROD=1.
// Выключатель: PHOTOS_OFF=1 — фото выключены, ключи бакета остаются в переменных.
func FromEnv() Store {
	c, ok := ConfigFromEnv()
	if !ok {
		return nil
	}
	if os.Getenv("PHOTOS_OFF") == "1" {
		log.Println("photos: выключены переменной PHOTOS_OFF=1 (ключи бакета на месте)")
		return nil
	}
	if !serverMayUse(c) {
		log.Println("photos: PHOTOS_* заданы, но это не прод и не локальная заглушка — фото выключены (docs/ops/photos.md)")
		return nil
	}
	return NewS3(c)
}

// FromEnvForTool — бакет для разовой команды, которую человек запускает сам (cmd/photos-import): без проверки окружения.
func FromEnvForTool() Store {
	c, ok := ConfigFromEnv()
	if !ok {
		return nil
	}
	return NewS3(c)
}

func serverMayUse(c Config) bool {
	if os.Getenv("RAILWAY_ENVIRONMENT_NAME") == "production" || os.Getenv("PHOTOS_ALLOW_NONPROD") == "1" {
		return true
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil {
		return false
	}
	h := u.Hostname()
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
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

// JPEGSize — ширина и высота из заголовка JPEG (начала файла). ok=false — не JPEG или заголовок не прочитать.
func JPEGSize(head []byte) (w, h int, ok bool) {
	if !IsJPEG(head) {
		return 0, 0, false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(head))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

// BaseType — тип без параметров и в нижнем регистре: "Image/JPEG; q=1" → "image/jpeg".
func BaseType(ct string) string {
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	return strings.ToLower(strings.TrimSpace(ct))
}
