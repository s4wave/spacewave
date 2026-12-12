//go:build !js && !tinygo

package stylecompile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCompileColorsView measures cold and warm Tailwind utility compilation on
// wazero-quickjs for plugin/colors/view.tsx and verifies scoped output for a
// custom utility class absent from the host stylesheet.
func TestCompileColorsView(t *testing.T) {
	// Read the real colors view and append a unique arbitrary utility class.
	ctx := t.Context()
	viewSrc, err := os.ReadFile(filepath.Join("../../../plugin/colors/view.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	augmented := append(viewSrc, []byte(` className="tracking-[0.27em] bg-[#123456]"`)...)
	candidates := ExtractCandidates(augmented)
	scopeAttr := ScopeAttrForManifest("colors")

	// Time cold compile (includes wazero module compilation) and warm compiles.
	t0 := time.Now()
	css1, err := Compile(ctx, scopeAttr, candidates)
	if err != nil {
		t.Fatal(err)
	}
	coldDur := time.Since(t0)

	t1 := time.Now()
	css2, err := Compile(ctx, scopeAttr, candidates)
	if err != nil {
		t.Fatal(err)
	}
	warmDur := time.Since(t1)
	t.Logf("wazero-quickjs style compile: cold=%v warm=%v bytes=%d candidates=%d version=%s",
		coldDur, warmDur, len(css1), len(candidates), CompilerVersion())

	// Verify deterministic scoped output containing both standard and custom utility classes.
	if css1 != css2 {
		t.Fatal("style compile output was not deterministic across runs")
	}
	if !strings.Contains(css1, "@scope (["+scopeAttr+"])") {
		t.Fatalf("compiled css missing @scope wrapper: %s", css1)
	}
	if !strings.Contains(css1, "size-5") || !strings.Contains(css1, "#123456") || !strings.Contains(css1, "0.27em") {
		t.Fatalf("compiled css missing expected utility rules: %s", css1)
	}
}
