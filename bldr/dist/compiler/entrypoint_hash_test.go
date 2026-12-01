//go:build !js

package bldr_dist_compiler

import (
	"testing"
	"testing/fstest"
)

// TestEntrypointDirHashTracksPkgBytes checks that a shared module's served
// URL changes when its bytes change and the embedded volume does not. The
// directory name is that URL's middle segment.
func TestEntrypointDirHashTracksPkgBytes(t *testing.T) {
	volume := []byte("same-assets-kvfile")
	module := "pkgs/@aptre/bldr-sdk/hooks.mjs"
	oldTree := fstest.MapFS{
		module: {Data: []byte("export const hooks = 1\n")},
	}
	newTree := fstest.MapFS{
		module: {Data: []byte("export function resourceOf() {}\n")},
	}

	// Name the entrypoint from the same volume and two module bodies.
	oldHash, err := entrypointDirHash(volume, oldTree)
	if err != nil {
		t.Fatal(err)
	}
	newHash, err := entrypointDirHash(volume, newTree)
	if err != nil {
		t.Fatal(err)
	}
	oldURL := "/entrypoint/" + oldHash + "/" + module
	newURL := "/entrypoint/" + newHash + "/" + module
	if oldURL == newURL {
		t.Fatalf("served URL did not change when pkg bytes changed: %s", oldURL)
	}

	// Repeat the first tree so the name is a pure function of the bytes.
	again, err := entrypointDirHash(volume, oldTree)
	if err != nil {
		t.Fatal(err)
	}
	if again != oldHash {
		t.Fatalf("entrypoint hash unstable: %s then %s", oldHash, again)
	}

	// Keep the volume in the name, so an assets.kvfile change still moves the URL.
	volumeHash, err := entrypointDirHash([]byte("other-assets-kvfile"), oldTree)
	if err != nil {
		t.Fatal(err)
	}
	if volumeHash == oldHash {
		t.Fatal("volume change did not change the entrypoint URL")
	}
}
