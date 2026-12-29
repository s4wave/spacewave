//go:build !js

package web_runtime_wasm_build

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
)

// TestBuildWebWasmPluginScriptPreservesDefaultExport drives the real Go WASM
// plugin wrapper bundle over the real plugin-wasm.ts sources and asserts the
// emitted ES module keeps a callable default export. The plugin worker imports
// the built module and rejects it with "does not have a default export
// function" when the default export is missing.
//
// The test needs go, bun, and a preinstalled bldr/dist/deps dependency
// root. The test skips instead of downloading anything when the tools or
// dependency root are absent so the default suite stays hermetic.
func TestBuildWebWasmPluginScriptPreservesDefaultExport(t *testing.T) {
	// Require the local tools needed to bundle the real Go WASM wrapper.
	if testing.Short() {
		t.Skip("bundling test requires local tooling")
	}
	for _, tool := range []string{"go", "bun"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available for real wrapper bundle test", tool)
		}
	}

	// Require preinstalled Rolldown dependencies for the wrapper bundle.
	repoRoot := findRepoRoot(t)
	depsRoot := filepath.Join(repoRoot, "bldr", "dist", "deps")
	if _, err := os.Stat(
		filepath.Join(depsRoot, "node_modules", "rolldown", "dist", "index.mjs"),
	); err != nil {
		t.Skip("bldr/dist/deps dependencies not preinstalled; run bun install there")
	}

	// Build the Go WASM wrapper directly against the repository root so
	// Rolldown resolves bldr/ sources, @go/ module imports, and Go module
	// cache dependencies with the same paths as production builds.
	le := logrus.NewEntry(logrus.New())
	outDir := t.TempDir()
	outPath := filepath.Join(outDir, "spacewave-core.mjs")
	if _, err := BuildWebWasmPluginScript(
		t.Context(),
		le,
		repoRoot,
		outPath,
		"spacewave-core.wasm",
		true, // minify matches dev serving
		false,
	); err != nil {
		t.Fatalf("build wasm plugin script: %v", err)
	}

	// Verify the emitted plugin module has a callable default export.
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	assertCallableDefaultExport(t, outPath, data)
}

// assertCallableDefaultExport fails unless the built module has a default
// export shape and importing it yields a function.
func assertCallableDefaultExport(t *testing.T, path string, data []byte) {
	// Attribute default export failures to the calling test.
	t.Helper()

	// Recognize the bundled module default export syntax.
	defaultShape := regexp.MustCompile(`\bexport\s*\{[^}]*\bas\s+default\b[^}]*\}\s*;?\s*$`)
	defaultStatement := regexp.MustCompile(`(?m)^\s*export\s+default\b|[,;{([]\s*export\s+default\b|^export\{[^}]*\bdefault\b`)
	if !defaultShape.Match(data) && !defaultStatement.Match(data) && !bytes.Contains(data, []byte("export default")) {
		// Capture the module head for a missing default export diagnostic.
		const snippet = 600
		head := data
		if len(head) > snippet {
			head = head[:snippet]
		}

		// Capture the module tail where Rolldown emits export declarations.
		tail := data
		if len(tail) > snippet {
			tail = tail[len(tail)-snippet:]
		}

		// Report the missing module export with both source excerpts.
		t.Fatalf(
			"built module %s has no default export shape\nhead:\n%s\ntail:\n%s",
			path, head, tail,
		)
	}

	// Find Bun for a runtime check of the module default export.
	bunPath, err := exec.LookPath("bun")
	if err != nil {
		t.Logf("bun not found; byte-shape check only")
		return
	}

	// Write a module import that reports the default export type.
	checkScript := filepath.Join(t.TempDir(), "check-default.ts")
	if err := os.WriteFile(checkScript, []byte(`const mod = await import(process.argv[2]);
console.log("default:" + typeof mod.default);
`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Import the bundled plugin module through Bun.
	cmd := exec.Command(bunPath, "run", checkScript, path)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dynamic import of %s failed: %v\noutput:\n%s", path, err, output)
	}

	// Require the imported plugin default export to be a function.
	if got := strings.TrimSpace(string(output)); !strings.HasSuffix(got, "default:function") {
		t.Fatalf("dynamic import of %s: default export type = %q, want function", path, got)
	}
}

// findRepoRoot walks up from the package directory to the go.mod root.
func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above package directory")
		}
		dir = parent
	}
}
