package recipelink

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// scanBomb — прогрессивный JPEG из scans пустых проходов.
func scanBomb(w, h, scans int) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xFF, 0xD8})
	seg := func(m byte, d []byte) {
		b.Write([]byte{0xFF, m})
		binary.Write(&b, binary.BigEndian, uint16(len(d)+2))
		b.Write(d)
	}
	q := make([]byte, 65)
	for i := 1; i < 65; i++ {
		q[i] = 1
	}
	seg(0xDB, q)
	seg(0xC2, []byte{8, byte(h >> 8), byte(h), byte(w >> 8), byte(w), 1, 1, 0x11, 0})
	// DC: код 0 — размер 0; AC: код 0 — конец полосы на 32767 блоков
	dc := make([]byte, 18)
	dc[1] = 1
	seg(0xC4, dc)
	ac := make([]byte, 18)
	ac[0] = 0x10
	ac[1] = 1
	ac[17] = 0xE0
	seg(0xC4, ac)
	blocks := ((w + 7) / 8) * ((h + 7) / 8)
	// каждая серия: '0' + 14 one-bits => 32767 blocks
	var bits strings.Builder
	for n := 0; n < blocks; n += 32767 {
		bits.WriteString("0" + strings.Repeat("1", 14))
	}
	for bits.Len()%8 != 0 {
		bits.WriteString("1")
	}
	var data []byte
	s := bits.String()
	for i := 0; i < len(s); i += 8 {
		var v byte
		for _, c := range s[i : i+8] {
			v = v<<1 | byte(c-'0')
		}
		data = append(data, v)
		if v == 0xFF {
			data = append(data, 0)
		}
	}
	for i := 0; i < scans; i++ {
		seg(0xDA, []byte{1, 1, 0x00, 1, 63, 0x00})
		b.Write(data)
	}
	b.Write([]byte{0xFF, 0xD9})
	return b.Bytes()
}

// Проверка безопасности 25.12.2026: такой файл в 1,5 МБ разбирался больше четырёх минут и занимал единственное место.
func TestScanBombRefused(t *testing.T) {
	start := time.Now()
	if _, err := normalize(context.Background(), scanBomb(2828, 2828, 20_000)); !errors.Is(err, errImage) {
		t.Fatalf("err = %v, want errImage", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("refused in %s", d)
	}
	if _, err := normalize(context.Background(), scanBomb(400, 400, 10)); err != nil {
		t.Errorf("usual progressive JPEG: %v", err)
	}
}

func TestShotsJSON(t *testing.T) {
	for body, want := range map[string]int{
		`{}`: 0, `{"images":null}`: 0, `{"images":[]}`: 0, `{"images":["AQ==","Ag=="]}`: 2,
		`{"images":[` + strings.Repeat(`"",`, 100_000) + `""]}`: MaxImages + 1,
	} {
		var in Input
		if err := json.Unmarshal([]byte(body), &in); err != nil || len(in.Images) != want {
			t.Errorf("%.40s: %d images, err %v, want %d", body, len(in.Images), err, want)
		}
	}
	if json.Unmarshal([]byte(`{"images":"x"}`), new(Input)) == nil {
		t.Error("a string instead of a list accepted")
	}
}
