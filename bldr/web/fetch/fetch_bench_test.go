package web_fetch

import (
	"net/http"
	"testing"
)

func BenchmarkSetHeaders(b *testing.B) {
	headerMap := map[string]string{
		"Accept":          "text/html, application/xhtml+xml, application/xml",
		"Accept-Encoding": "gzip, deflate, br",
		"Cache-Control":   "no-cache, no-store",
		"Content-Type":    "application/json",
	}
	dst := make(http.Header, len(headerMap))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		clear(dst)
		SetHeaders(headerMap, dst)
	}
}
