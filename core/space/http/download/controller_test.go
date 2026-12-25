package space_http_download

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/core"
	space_http_header "github.com/s4wave/spacewave/core/space/http/header"
	"github.com/sirupsen/logrus"
)

// TestServeFileIsolatesContent requires every served file to carry the
// headers that keep it from running as a page of the app, and inline files to
// keep the type and byte ranges the viewers use.
func TestServeFileIsolatesContent(t *testing.T) {
	// Store files a browser would render as a page or a viewer would play.
	hfs := http.FS(fstest.MapFS{
		"docs/logo.svg":  {Data: []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>")},
		"docs/page.html": {Data: []byte("<p>hello</p>")},
		"docs/unnamed":   {Data: []byte("<!doctype html><p>hello</p>")},
		"docs/guide.pdf": {Data: []byte("%PDF-1.7")},
	})
	for path, contentType := range map[string]string{
		"docs/logo.svg":  "image/svg+xml",
		"docs/page.html": "text/html",
		"docs/unnamed":   "text/html",
		"docs/guide.pdf": "application/pdf",
		"docs/missing":   "text/plain",
	} {
		for _, query := range []string{"", "?inline=1"} {
			// Request part of the file, as a media viewer does.
			req := httptest.NewRequest(http.MethodGet, "/fs/u/1/so/space/-/"+path+query, nil)
			req.Header.Set("Range", "bytes=0-3")
			rec := httptest.NewRecorder()
			space_http_header.SetUntrustedContentHeaders(rec)
			serveFile(rec, req, hfs, path)

			// The isolation headers are always there. Only a download is an
			// attachment.
			header := rec.Header()
			checkIsolated(t, path+query, header)
			if got := header.Get("Content-Type"); !strings.HasPrefix(got, contentType) {
				t.Errorf("%s%s: type %q, want %s", path, query, got, contentType)
			}
			if attachment := header.Get("Content-Disposition") != ""; attachment != (query == "") {
				t.Errorf("%s%s: attachment = %v", path, query, attachment)
			}
			if path != "docs/missing" && (rec.Code != http.StatusPartialContent || rec.Body.Len() != 4) {
				t.Errorf("%s%s: status %d with %d bytes, want 206 with 4", path, query, rec.Code, rec.Body.Len())
			}
		}
	}
}

// TestServeHTTPIsolatesErrors requires a request that fails before it reaches a
// file to carry the isolation headers too.
func TestServeHTTPIsolatesErrors(t *testing.T) {
	// Build the controller on a bus without a session controller.
	le := logrus.NewEntry(logrus.New())
	b, _, err := core.NewCoreBus(t.Context(), le)
	if err != nil {
		t.Fatal(err)
	}
	ctrl, err := NewFactory(b).Construct(t.Context(), &Config{}, controller.ConstructOpts{Logger: le})
	if err != nil {
		t.Fatal(err)
	}

	// Cancel the requests, so none waits for the missing session controller.
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for path, status := range map[string]int{
		"/fs/<script>alert(1)</script>":     http.StatusBadRequest,
		"/fs/u/1/so/space/-/docs/page.html": http.StatusServiceUnavailable,
	} {
		// Serve a request that fails.
		req := httptest.NewRequestWithContext(canceled, http.MethodGet, "/", nil)
		req.URL.Path = path
		rec := httptest.NewRecorder()
		ctrl.(*Controller).ServeHTTP(rec, req)

		// The error keeps its status and carries the headers.
		if rec.Code != status {
			t.Errorf("%s: status %d, want %d", path, rec.Code, status)
		}
		checkIsolated(t, path, rec.Header())
	}
}

// checkIsolated reports a response that could run as a page of the app, load
// from another server or send its address to one.
func checkIsolated(t *testing.T, name string, header http.Header) {
	t.Helper()
	for key, want := range map[string]string{
		"Content-Security-Policy": "sandbox; default-src 'none'",
		"Referrer-Policy":         "no-referrer",
		"X-Content-Type-Options":  "nosniff",
	} {
		if got := header.Values(key); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %s = %q, want %q", name, key, got, want)
		}
	}
}
