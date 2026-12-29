package virtual

import (
	"image"
	"image/color"
	"testing"
	"time"
)

func makeBenchRawImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 3) & 0xff),
				G: uint8((y * 5) & 0xff),
				B: uint8(((x + y) * 7) & 0xff),
				A: 0xff,
			})
		}
	}
	return img
}

func BenchmarkVirtualDisplayPushRawImage(b *testing.B) {
	src := NewVirtualDisplaySource(EncoderSelection{}, nil)
	defer src.Close()
	img := makeBenchRawImage(320, 180)
	now := time.Now()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := src.PushRawImage(img, now); err != nil {
			b.Fatal(err)
		}
	}
}
