//go:build !js

package camera

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/s4wave/spacewave/media/frametrack"
)

func TestHTTPMJPEGSource(t *testing.T) {
	// Encode a small 16x12 JPEG frame for the test MJPEG stream.
	var jpegBuf bytes.Buffer
	if err := jpeg.Encode(&jpegBuf, image.NewRGBA(image.Rect(0, 0, 16, 12)), nil); err != nil {
		t.Fatal(err)
	}
	padded := append(bytes.Clone(jpegBuf.Bytes()), 0x00, 0x00, 0x00, 0x00)

	// Serve two padded JPEG frames over multipart/x-mixed-replace.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
		for range 2 {
			_, _ = fmt.Fprintf(w, "--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(padded))
			_, _ = w.Write(padded)
			_, _ = w.Write([]byte("\r\n"))
		}
	}))
	defer srv.Close()

	// Read a frame and verify codec, dimensions, and stripped EOI padding.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	src := newHTTPMJPEGSource(srv.URL)
	defer func() { _ = src.Close() }()

	format, frame, err := src.ReadFrame(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if format.GetCodec() != frametrack.Codec_CODEC_JPEG || format.GetWidth() != 16 || format.GetHeight() != 12 {
		t.Fatalf("format = %+v, want JPEG 16x12", format)
	}
	if !frame.GetKeyframe() || len(frame.GetData()) != jpegBuf.Len() {
		t.Fatalf("frame keyframe=%v len=%d, want true len=%d", frame.GetKeyframe(), len(frame.GetData()), jpegBuf.Len())
	}
}
