package bldr_plugin_compiler_js

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	bldr_web_bundler "github.com/s4wave/spacewave/bldr/web/bundler"
)

// TestFilterLiveProviderWebPkgs verifies that source packages are excluded on
// the live path while node_modules packages remain provided and discover
// literal subpaths when zero entrypoints are declared.
func TestFilterLiveProviderWebPkgs(t *testing.T) {
	// Create a temporary project with one node_modules package declaring exports.
	root := t.TempDir()
	sonnerDir := filepath.Join(root, "node_modules", "sonner")
	if err := os.MkdirAll(sonnerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sonnerDir, "package.json"), []byte(`{
		"name": "sonner",
		"exports": {
			".": "./dist/index.js",
			"./raw": "./dist/raw.js",
			"./dist/styles.css": "./dist/styles.css",
			"./*": "./dist/*",
			"./package.json": "./package.json"
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Filter one source package (@s4wave/web) and one node_modules package (sonner).
	input := []*bldr_web_bundler.WebPkgRefConfig{
		{Id: "@s4wave/web", Entrypoints: []*bldr_web_bundler.WebPkgEntrypoint{{Path: "./ui"}}},
		{Id: "sonner"},
	}
	filtered, hasNode := filterLiveProviderWebPkgs(root, input)

	// Verify @s4wave/web is excluded and sonner discovered "." and "./raw".
	if !hasNode {
		t.Fatal("expected hasNodeProviders to be true for sonner")
	}
	if len(filtered) != 2 {
		t.Fatalf("expected 2 packages, got %d", len(filtered))
	}
	if !filtered[0].GetExclude() {
		t.Fatal("expected source package @s4wave/web to be excluded on live path")
	}
	if filtered[1].GetExclude() {
		t.Fatal("expected node_modules package sonner to remain provided")
	}
	var got []string
	for _, ep := range filtered[1].GetEntrypoints() {
		got = append(got, ep.GetPath())
	}
	want := []string{".", "./raw"}
	if !slices.Equal(got, want) {
		t.Fatalf("got sonner entrypoints %v, want %v", got, want)
	}
}

// TestLiveBoundWebPkgIDs verifies that a live renderer binds node_modules and
// Bldr dist packages but not source packages, which no plugin provides on the
// live path and whose lookup would never resolve.
func TestLiveBoundWebPkgIDs(t *testing.T) {
	// Create a temporary project with one installed node_modules package.
	root := t.TempDir()
	sonnerDir := filepath.Join(root, "node_modules", "sonner")
	if err := os.MkdirAll(sonnerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sonnerDir, "package.json"), []byte(`{"name": "sonner"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Bind one source package, one node_modules package and one dist package.
	distID := bldr_web_bundler.GetBldrDistWebPkgRefConfigs()[0].GetId()
	bound := liveBoundWebPkgIDs(root, map[string]struct{}{
		"@s4wave/web": {},
		"sonner":      {},
		distID:        {},
	})

	// Verify only the source package is dropped.
	if _, ok := bound["@s4wave/web"]; ok {
		t.Fatal("expected source package @s4wave/web to be unbound on live path")
	}
	if _, ok := bound["sonner"]; !ok {
		t.Fatal("expected node_modules package sonner to stay bound")
	}
	if _, ok := bound[distID]; !ok {
		t.Fatalf("expected dist package %s to stay bound", distID)
	}
}
