package recipelink

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png" // снимки экрана бывают PNG

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	maxPixels = 8_000_000 // распакованный снимок держим в памяти целиком
	longSide  = 1600      // крупнее модель всё равно ужимает, а платим за каждый пиксель
	maxScans  = 64        // проходов в прогрессивном JPEG; у обычных около десяти
)

var errImage = errors.New("bad image")

// decodeSlots — один распакованный снимок в памяти на весь сервер: 16-битный PNG занимает больше ста мегабайт.
var decodeSlots = make(chan struct{}, 1)

// normalize — любой JPEG, PNG или WebP → JPEG до 1600 px без метаданных. Так модели уходят только пиксели, а размер и
// цена снимка ограничены, что бы ни прислали.
func normalize(ctx context.Context, data []byte) ([]byte, error) {
	if len(data) == 0 || len(data) > maxImageBytes {
		return nil, errImage
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 20000 || cfg.Height > 20000 || cfg.Width*cfg.Height > maxPixels {
		return nil, errImage
	}
	// Каждый проход заново обходит весь снимок: файл в 1,5 МБ из десятков тысяч пустых проходов занимал бы процессор
	// минутами, а image.Decode не прервать. В данных JPEG байт FF экранирован, поэтому FF DA — это начало прохода.
	if format == "jpeg" && bytes.Count(data, []byte{0xFF, 0xDA}) > maxScans {
		return nil, errImage
	}
	select {
	case decodeSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-decodeSlots }()
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errImage
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	if long := max(w, h); long > longSide {
		w, h = max(1, w*longSide/long), max(1, h*longSide/long)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 82}); err != nil {
		return nil, errImage
	}
	return out.Bytes(), nil
}
