package space_http_download

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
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
			serveFile(rec, req, hfs, path)

			// The isolation headers are always there. Only a download is an
			// attachment.
			header := rec.Header()
			if csp, sniff := header.Get("Content-Security-Policy"), header.Get("X-Content-Type-Options"); csp != "sandbox" || sniff != "nosniff" {
				t.Errorf("%s%s: policy %q, type options %q", path, query, csp, sniff)
			}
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
