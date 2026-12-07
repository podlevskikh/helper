package photostore

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Fake — бакет в памяти для тестов. «Загрузить» объект — Put (как будто телефон отправил файл по ссылке).
type Fake struct {
	mu      sync.Mutex
	objects map[string]Object
	heads   map[string][]byte
	bodies  map[string][]byte
	// Presigned — ключ → что подписали в последней ссылке на запись (тип и размер).
	Presigned map[string]Object
	// Deleted — ключи, которые удаляли (по порядку).
	Deleted []string
	// HeadErr — Head отвечает этой ошибкой (бакет недоступен).
	HeadErr error
}

func NewFake() *Fake {
	return &Fake{objects: map[string]Object{}, heads: map[string][]byte{}, bodies: map[string][]byte{}, Presigned: map[string]Object{}}
}

// Put кладёт объект размера size с типом contentType (время — сейчас).
func (f *Fake) Put(key string, size int64, contentType string) {
	f.PutAt(key, size, contentType, time.Now())
}

// PutAt — то же с заданным временем (старые объекты для уборки). Начало файла — настоящий JPEG, как из приложения:
// 1600×1200, у миниатюры (…_thumb.jpg) — 400×300; другое — SetHead.
func (f *Fake) PutAt(key string, size int64, contentType string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[key] = Object{Key: key, Size: size, ContentType: contentType, Modified: at}
	if strings.HasSuffix(key, "_thumb.jpg") {
		f.heads[key] = fakeThumb
	} else {
		f.heads[key] = fakePhoto
	}
}

// FakeJPEG — настоящий JPEG w×h (однотонный, несколько КБ).
func FakeJPEG(w, h int) []byte {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, w, h)), nil); err != nil {
		panic(err)
	}
	return b.Bytes()
}

var fakePhoto, fakeThumb = FakeJPEG(1600, 1200), FakeJPEG(400, 300)

func (f *Fake) Copy(_ context.Context, src, dst string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.objects[src]
	if !ok {
		return fmt.Errorf("no such key")
	}
	o.Key, o.Modified = dst, time.Now()
	f.objects[dst] = o
	f.heads[dst] = f.heads[src]
	if b, ok := f.bodies[src]; ok {
		f.bodies[dst] = b
	}
	return nil
}

// SetHead — первые байты файла (например, PNG под видом JPEG).
func (f *Fake) SetHead(key string, head []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heads[key] = head
}

// Content — тело объекта, положенного через Upload (nil — нет или положен через Put).
func (f *Fake) Content(key string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[key]
}

func (f *Fake) Upload(_ context.Context, key, contentType string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[key] = Object{Key: key, Size: int64(len(data)), ContentType: contentType, Modified: time.Now()}
	f.heads[key] = append([]byte(nil), data[:min(len(data), 16)]...)
	f.bodies[key] = append([]byte(nil), data...)
	return nil
}

func (f *Fake) ReadPrefix(_ context.Context, key string, n int) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.objects[key]; !ok {
		return nil, fmt.Errorf("no such key")
	}
	h := f.heads[key]
	if len(h) > n {
		h = h[:n]
	}
	return append([]byte(nil), h...), nil
}

// Has — есть ли объект.
func (f *Fake) Has(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.objects[key]
	return ok
}

// Keys — все ключи по порядку.
func (f *Fake) Keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.objects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (f *Fake) PresignPut(_ context.Context, key, contentType string, size int64, ttl time.Duration) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Presigned[key] = Object{Key: key, Size: size, ContentType: contentType}
	return fmt.Sprintf("https://bucket.fake.test/%s?op=put&ct=%s&len=%d&ttl=%d", key, url.QueryEscape(contentType), size, int(ttl.Seconds())), nil
}

func (f *Fake) PresignGet(_ context.Context, key string, ttl time.Duration) (string, error) {
	return fmt.Sprintf("https://bucket.fake.test/%s?op=get&ttl=%d", key, int(ttl.Seconds())), nil
}

func (f *Fake) Head(_ context.Context, key string) (Object, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.HeadErr != nil {
		return Object{}, false, f.HeadErr
	}
	o, ok := f.objects[key]
	return o, ok, nil
}

func (f *Fake) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, key)
	delete(f.heads, key)
	delete(f.bodies, key)
	f.Deleted = append(f.Deleted, key)
	return nil
}

func (f *Fake) List(_ context.Context, prefix string) ([]Object, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Object
	for k, o := range f.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
