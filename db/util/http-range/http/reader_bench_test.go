package http_range_http

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"testing"
)

type staticRangeClient struct {
	data []byte
}

func (c *staticRangeClient) Do(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode:    http.StatusPartialContent,
		ContentLength: int64(len(c.data)),
		Body:          io.NopCloser(bytes.NewReader(c.data)),
		Header:        http.Header{"Content-Length": []string{strconv.Itoa(len(c.data))}},
	}, nil
}

var (
	fmtRangeSink  string
	sliceDataSink []byte
)

func TestFmtRange(t *testing.T) {
	t.Parallel()
	if got := fmtRange(0, 1024); got != "bytes=0-1023" {
		t.Fatalf("fmtRange(0, 1024) = %q", got)
	}
	if got := fmtRange(4096, 0); got != "bytes=4096-4096" {
		t.Fatalf("fmtRange(4096, 0) = %q", got)
	}
	if got := fmtRange(1048576, 65536); got != "bytes=1048576-1114111" {
		t.Fatalf("fmtRange(1048576, 65536) = %q", got)
	}
}

func BenchmarkHTTPRange(b *testing.B) {
	b.Run("fmtRange", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			fmtRangeSink = fmtRange(1048576, 65536)
		}
	})
	b.Run("SliceReadAt_64KiB", func(b *testing.B) {
		payload := bytes.Repeat([]byte("a"), 65536)
		req, err := http.NewRequest(http.MethodGet, "http://example.invalid/blob", nil)
		if err != nil {
			b.Fatal(err)
		}
		r := NewHTTPRangeReader(nil, req, &staticRangeClient{data: payload}, false)
		r.SetSize(1024 * 1024)
		b.ReportAllocs()
		for b.Loop() {
			_, data, err := r.SliceReadAt(0, 65536)
			if err != nil {
				b.Fatal(err)
			}
			sliceDataSink = data
		}
	})
}
