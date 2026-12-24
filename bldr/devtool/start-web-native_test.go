//go:build !js

package devtool

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	plugin_assets_webpkg "github.com/s4wave/spacewave/bldr/plugin/assets/webpkg"
	"github.com/sirupsen/logrus"
)

// TestResolveWebStartModeNative verifies mode selection and conflict checks for
// --native and --daemon-url alongside --wasm and --goscript.
func TestResolveWebStartModeNative(t *testing.T) {
	// Verify --native selects native mode.
	args := &DevtoolArgs{WebUseNative: true}
	mode, err := args.resolveWebStartMode()
	if err != nil || mode != webStartModeNative {
		t.Fatalf("resolveWebStartMode(--native) = (%q, %v), want (%q, nil)", mode, err, webStartModeNative)
	}

	// Verify --daemon-url implies native mode.
	args = &DevtoolArgs{WebDaemonURL: "http://127.0.0.1:1234/#otp=abc"}
	mode, err = args.resolveWebStartMode()
	if err != nil || mode != webStartModeNative {
		t.Fatalf("resolveWebStartMode(--daemon-url) = (%q, %v), want (%q, nil)", mode, err, webStartModeNative)
	}

	// Verify combining --native with --wasm or --goscript is rejected.
	for _, bad := range []*DevtoolArgs{
		{WebUseNative: true, WebUseWasm: true},
		{WebUseNative: true, WebUseGoScript: true},
		{WebDaemonURL: "http://127.0.0.1:1234", WebUseWasm: true},
	} {
		if _, err := bad.resolveWebStartMode(); err == nil {
			t.Fatalf("expected error for conflicting flags %+v", bad)
		}
	}
}

// TestNativeWebDaemonProxyBootstrapAndForward proves that the proxy exchanges
// the #otp= secret for a capability cookie and forwards requests with Cookie
// and rewritten Origin headers.
func TestNativeWebDaemonProxyBootstrapAndForward(t *testing.T) {
	// Start a fake daemon web listener enforcing bootstrap, cookie, and Origin.
	const wantOTP = "test-otp-secret"
	const wantCap = "test-cap-token"
	var daemonURL string
	daemon := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/_spacewave/bootstrap" {
			if req.Method != http.MethodPost || req.Header.Get("X-Spacewave-Bootstrap") != wantOTP {
				http.Error(rw, "bad bootstrap", http.StatusUnauthorized)
				return
			}
			http.SetCookie(rw, &http.Cookie{Name: nativeWebCapabilityCookie, Value: wantCap, Path: "/"})
			_, _ = rw.Write([]byte(wantCap + "\n"))
			return
		}
		cookie, err := req.Cookie(nativeWebCapabilityCookie)
		if err != nil || cookie.Value != wantCap {
			http.Error(rw, "missing cap", http.StatusUnauthorized)
			return
		}
		if req.Header.Get("Origin") != daemonURL {
			http.Error(rw, "bad origin: "+req.Header.Get("Origin"), http.StatusForbidden)
			return
		}
		_, _ = rw.Write([]byte("proxied:" + req.URL.Path))
	}))
	defer daemon.Close()
	daemonURL = daemon.URL

	// Construct the proxy with #otp= and forward a browser-originated request.
	le := logrus.NewEntry(logrus.New())
	proxy, err := newNativeWebDaemonProxy(t.Context(), le, daemonURL+"/#otp="+wantOTP)
	if err != nil {
		t.Fatalf("newNativeWebDaemonProxy: %v", err)
	}
	front := httptest.NewServer(proxy)
	defer front.Close()

	// Send a request carrying the dev frontend Origin and verify daemon acceptance.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, front.URL+"/b/pa/glados-web/app.mjs", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Origin", front.URL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "proxied:/b/pa/glados-web/app.mjs" {
		t.Fatalf("got status=%d body=%q, want 200 proxied:/b/pa/glados-web/app.mjs", resp.StatusCode, string(body))
	}
}

// TestRenderNativeWebIndex verifies the generated HTML mounts renderBoundApp
// with the local checkout's import map and unregisters stale service workers.
func TestRenderNativeWebIndex(t *testing.T) {
	html := string(renderNativeWebIndex(
		"/b/pa/spacewave-app/manifest/root1/v/b/fe/",
		&plugin_assets_webpkg.Routes{
			DefaultBase: "/b/pa/spacewave-web/manifest/root2/v/b/pkg/",
			Bases:       map[string]string{"@pierre/diffs": "/b/pa/spacewave-code/manifest/root3/v/b/pkg/"},
		},
		nativeWebResourcePath,
	))
	for _, want := range []string{
		`<script type="importmap">`,
		`/b/pa/spacewave-app/manifest/root1/v/b/fe/`,
		`/b/pa/spacewave-code/manifest/root3/v/b/pkg/@pierre/diffs/`,
		`navigator.serviceWorker.getRegistrations()`,
		`app.renderBoundApp(document.getElementById('bldr-root'), "/_spacewave/resource")`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered index missing %q:\n%s", want, html)
		}
	}
}
