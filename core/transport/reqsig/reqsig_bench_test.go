package reqsig

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func BenchmarkSignedHeaders(b *testing.B) {
	req := &http.Request{
		Header: http.Header{
			"X-Signed-Headers": []string{"Content-Type,X-Pack-ID,X-Space-ID,X-Sw-Hash"},
			"Content-Type":     []string{"application/octet-stream"},
			"X-Pack-Id":        []string{"pack-0123456789abcdef"},
			"X-Space-Id":       []string{"space-9876543210fedcba"},
			"X-Sw-Hash":        []string{"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
		},
	}
	b.ReportAllocs()
	for b.Loop() {
		got, err := signedHeaders(req)
		if err != nil || got == "" {
			b.Fatal(err)
		}
	}
}

func BenchmarkPrepareVerifyPayload(b *testing.B) {
	now := time.Unix(1700000000, 0)
	body := []byte("sample-push-request-payload-0123456789abcdef")
	req := &http.Request{
		Method: http.MethodPost,
		URL:    &url.URL{Path: "/api/bstore/space/sync/push"},
		Header: http.Header{
			"X-Timestamp":      []string{strconv.FormatInt(now.UnixMilli(), 10)},
			"X-Signed-Headers": []string{"Content-Type,X-Pack-ID"},
			"Content-Type":     []string{"application/octet-stream"},
			"X-Pack-Id":        []string{"pack-0123456789abcdef"},
			"X-Signature":      []string{base64.StdEncoding.EncodeToString(make([]byte, 64))},
		},
	}
	b.ReportAllocs()
	for b.Loop() {
		payload, sig, err := prepareVerifyPayload(req, body, "spacewave", now)
		if err != nil || len(payload) == 0 || len(sig) != 64 {
			b.Fatal(err)
		}
	}
}

func TestSignedHeadersOrder(t *testing.T) {
	// Accept sorted distinct headers and reject unsorted or duplicate lists.
	req := &http.Request{
		Header: http.Header{
			"X-Signed-Headers": []string{"Content-Type,X-Pack-ID"},
			"Content-Type":     []string{"application/octet-stream"},
			"X-Pack-Id":        []string{"abc"},
		},
	}
	got, err := signedHeaders(req)
	if err != nil || got != "Content-Type=application/octet-stream,X-Pack-ID=abc" {
		t.Fatalf("signedHeaders = %q, %v", got, err)
	}
	for _, bad := range []string{"X-Pack-ID,Content-Type", "Content-Type,Content-Type", "A,B,B"} {
		req.Header.Set("X-Signed-Headers", bad)
		if _, err := signedHeaders(req); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}
