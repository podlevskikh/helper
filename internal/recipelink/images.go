package recipelink

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png" // снимки экрана бывают PNG

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	maxPixels = 16_000_000 // распакованный снимок держим в памяти целиком
	longSide  = 1600       // крупнее модель всё равно ужимает, а платим за каждый пиксель
)

var errImage = errors.New("bad image")

// decodeSlots — не больше двух снимков в памяти сразу на весь сервер.
var decodeSlots = make(chan struct{}, 2)

// normalize — любой JPEG, PNG или WebP → JPEG до 1600 px без метаданных. Так модели уходят только пиксели, а размер и
// цена снимка ограничены, что бы ни прислали.
func normalize(data []byte) ([]byte, error) {
	if len(data) == 0 || len(data) > maxImageBytes {
		return nil, errImage
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 20000 || cfg.Height > 20000 || cfg.Width*cfg.Height > maxPixels {
		return nil, errImage
	}
	decodeSlots <- struct{}{}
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
