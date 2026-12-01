//go:build !js

package entrypoint_browser_bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/aperturerobotics/fastjson"
	web_entrypoint_index "github.com/s4wave/spacewave/bldr/web/entrypoint/index"
)

// TestBindEntrypointWebPkgsRewritesURL checks that substituting the directory
// name rewrites the served module URL and the Development React file list.
func TestBindEntrypointWebPkgsRewritesURL(t *testing.T) {
	dir := t.TempDir()
	module := "pkgs/@aptre/bldr-sdk/hooks.mjs"
	staged := "/entrypoint/" + EntrypointHashPlaceholder + "/" + module
	body := []byte("export const url = " + strconv.Quote(staged) + "\n")
	if err := os.MkdirAll(filepath.Join(dir, "pkgs/@aptre/bldr-sdk"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(module)), body, 0o644); err != nil {
		t.Fatal(err)
	}
	reactRel := "react-dev/pkgs/react/index.mjs"
	if err := os.MkdirAll(filepath.Join(dir, "react-dev/pkgs/react"), 0o755); err != nil {
		t.Fatal(err)
	}
	reactBody := []byte("export const react = " + strconv.Quote(staged) + "\n")
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(reactRel)), reactBody, 0o644); err != nil {
		t.Fatal(err)
	}

	// Bind a content-derived directory name over the staging placeholder.
	hash := "abcd2345"
	bound, err := BindEntrypointWebPkgs(dir, hash, web_entrypoint_index.ImportMap{
		Imports: map[string]string{"@aptre/bldr-sdk/hooks": staged},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantURL := "/entrypoint/" + hash + "/" + module
	if got := bound.Imports["@aptre/bldr-sdk/hooks"]; got != wantURL {
		t.Fatalf("import map URL = %q, want %q", got, wantURL)
	}

	// The served file must name the bound URL, not the placeholder.
	got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(module)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), EntrypointHashPlaceholder) || !strings.Contains(string(got), wantURL) {
		t.Fatalf("served module URL was not rewritten: %s", got)
	}

	// The Development React list must hash the substituted bytes.
	list, err := os.ReadFile(filepath.Join(dir, "react-dev", ReactDevFilesName))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := fastjson.ParseBytes(list)
	if err != nil {
		t.Fatal(err)
	}
	reactGot, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(reactRel)))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(reactGot)
	if got := string(parsed.GetStringBytes("files", "react/index.mjs")); got != hex.EncodeToString(sum[:]) {
		t.Fatalf("react-dev file hash = %q, want %q", got, hex.EncodeToString(sum[:]))
	}
}
