package forge_lib_skiffos_showinfo

import (
	"slices"
	"testing"
)

// TestParseShowInfoAndClosure verifies topological ordering, reverse-dependency
// closure on a library change, and reuse-key propagation to dependents.
func TestParseShowInfoAndClosure(t *testing.T) {
	// Parse a 4-package Buildroot show-info graph: zlib -> openssl -> curl,
	// plus an independent busybox package.
	rawV1 := []byte(`{
		"zlib": {"type": "target", "version": "1.3.1", "dependencies": [], "reverse_dependencies": ["openssl"]},
		"openssl": {"type": "target", "version": "3.3.0", "dependencies": ["zlib"], "reverse_dependencies": ["curl"]},
		"curl": {"type": "target", "version": "8.9.0", "dependencies": ["openssl"], "reverse_dependencies": []},
		"busybox": {"type": "target", "version": "1.36.1", "dependencies": [], "reverse_dependencies": []}
	}`)
	g1, err := ParseShowInfo(rawV1, "cfg-hash-1")
	if err != nil {
		t.Fatal(err)
	}

	// Changing zlib affects zlib, openssl, and curl in order, never busybox.
	closure := g1.AffectedClosure([]string{"zlib"})
	if !slices.Equal(closure, []string{"zlib", "openssl", "curl"}) {
		t.Fatalf("unexpected closure: %v", closure)
	}

	// Bumping zlib version changes reuse keys of zlib/openssl/curl, not busybox.
	rawV2 := []byte(`{
		"zlib": {"type": "target", "version": "1.3.2", "dependencies": [], "reverse_dependencies": ["openssl"]},
		"openssl": {"type": "target", "version": "3.3.0", "dependencies": ["zlib"], "reverse_dependencies": ["curl"]},
		"curl": {"type": "target", "version": "8.9.0", "dependencies": ["openssl"], "reverse_dependencies": []},
		"busybox": {"type": "target", "version": "1.36.1", "dependencies": [], "reverse_dependencies": []}
	}`)
	g2, err := ParseShowInfo(rawV2, "cfg-hash-1")
	if err != nil {
		t.Fatal(err)
	}
	if g1.Nodes["curl"].ReuseKey == g2.Nodes["curl"].ReuseKey {
		t.Fatal("expected curl ReuseKey to change when transitive dependency zlib changed")
	}
	if g1.Nodes["busybox"].ReuseKey != g2.Nodes["busybox"].ReuseKey {
		t.Fatal("expected independent busybox ReuseKey to stay unchanged")
	}
}
