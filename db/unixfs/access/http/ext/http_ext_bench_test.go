package unixfs_access_http_ext

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func BenchmarkFileServerExtAcceptsBr(b *testing.B) {
	memFS := fstest.MapFS{
		"app.wasm.br": &fstest.MapFile{Data: []byte("compressed-bytes")},
	}
	h := NewFileServerExt(http.FS(memFS))
	req := httptest.NewRequest(http.MethodGet, "/app.wasm.br", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br, zstd")

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d", rec.Code)
		}
	}
}

func TestAcceptsEncoding(t *testing.T) {
	cases := []struct {
		header string
		enc    string
		want   bool
	}{
		{"gzip, deflate, br, zstd", "br", true},
		{"BR", "br", true},
		{" gzip ,  Br ", "br", true},
		{"gzip, deflate", "br", false},
		{"", "br", false},
		{"brotli, gzip", "br", false},
	}
	for _, tc := range cases {
		if got := acceptsEncoding(tc.header, tc.enc); got != tc.want {
			t.Errorf("acceptsEncoding(%q, %q) = %v, want %v", tc.header, tc.enc, got, tc.want)
		}
	}
}
