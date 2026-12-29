//go:build !js

package devwasm

import (
	"testing"

	"github.com/s4wave/spacewave/e2e/wasm"
)

func TestBootOptionsAcceptsSupportedCompilersAndRejectsUnknown(t *testing.T) {
	// Accept standard Go and GoScript compilers with their required boot options.
	goOpts, err := bootOptions(wasm.E2EWasmCompilerGo)
	if err != nil {
		t.Fatalf("bootOptions(go) error = %v", err)
	}
	goscriptOpts, err := bootOptions(wasm.E2EWasmCompilerGoScript)
	if err != nil {
		t.Fatalf("bootOptions(goscript) error = %v", err)
	}
	if len(goscriptOpts) <= len(goOpts) {
		t.Fatalf("expected goscript boot options (%d) to append startup option over go (%d)", len(goscriptOpts), len(goOpts))
	}

	// Reject removed TinyGo and arbitrary unknown compiler values.
	for _, invalid := range []wasm.E2EWasmCompiler{"", "tinygo", "unknown"} {
		if _, err := bootOptions(invalid); err == nil {
			t.Fatalf("bootOptions(%q) succeeded, want error", invalid)
		}
	}
}

func TestTransientNavigationErrorClassification(t *testing.T) {
	if !isTransientNavigationError("playwright: Execution context was destroyed, most likely because of a navigation") {
		t.Fatal("expected navigation context error to be transient")
	}
	if isTransientNavigationError("playwright: locator timeout") {
		t.Fatal("expected locator timeout not to be transient")
	}
}

func TestNeedsDocumentLoadOnlyForBlankPages(t *testing.T) {
	for _, pageURL := range []string{"", "about:blank"} {
		if !needsDocumentLoad(pageURL) {
			t.Fatalf("needsDocumentLoad(%q) = false", pageURL)
		}
	}
	if needsDocumentLoad("http://127.0.0.1:8080/#/") {
		t.Fatal("loaded page should use client-side navigation")
	}
}

func TestWarmRouteHashUsesAppRoute(t *testing.T) {
	tests := []struct {
		route    string
		expected string
	}{
		{route: "/quickstart/drive", expected: "#/quickstart/drive"},
		{route: "/settings", expected: "#/settings"},
	}
	for _, test := range tests {
		t.Run(test.route, func(t *testing.T) {
			if got := warmRouteHash(test.route); got != test.expected {
				t.Fatalf("warmRouteHash(%q) = %q, want %q", test.route, got, test.expected)
			}
		})
	}
}
