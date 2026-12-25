package os_devimage

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestFetcherRedirects checks that a download follows a redirect over https and
// refuses one to plain http and an endless chain.
func TestFetcherRedirects(t *testing.T) {
	// Serve a file over plain http, which no fetch may reach.
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the fetcher sent a plain http request")
	}))
	defer plain.Close()

	// Serve it over https behind the redirects.
	mux := http.NewServeMux()
	mux.HandleFunc("/file", func(rw http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(rw, "file") })
	mux.Handle("/moved", http.RedirectHandler("/file", http.StatusFound))
	mux.Handle("/plain", http.RedirectHandler(plain.URL, http.StatusFound))
	mux.Handle("/loop", http.RedirectHandler("/loop", http.StatusFound))
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	fetch := newFetcher(server.Client().Transport.(*http.Transport))

	// Follow the first.
	body, err := fetch(t.Context(), server.URL+"/moved")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil || string(data) != "file" {
		t.Errorf("file = %q, %v", data, err)
	}

	// Refuse the others.
	for path, want := range map[string]string{"/plain": "not an https URL", "/loop": "redirects"} {
		body, err := fetch(t.Context(), server.URL+path)
		if err == nil {
			_ = body.Close()
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error = %v, want %q", path, err, want)
		}
	}
}

// TestFetcherHeaderTimeout checks that a server that never answers ends the
// download.
func TestFetcherHeaderTimeout(t *testing.T) {
	// Hold each request until the client gives up.
	server := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		<-req.Context().Done()
	}))
	defer server.Close()
	transport := server.Client().Transport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	transport.ResponseHeaderTimeout = 50 * time.Millisecond

	// Expect the transport's own timeout.
	body, err := newFetcher(transport)(t.Context(), server.URL)
	if err == nil {
		_ = body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "timeout awaiting response headers") {
		t.Errorf("error = %v, want a header timeout", err)
	}
}
