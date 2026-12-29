//go:build !windows && !js

package unixfs_sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-billy/v6/osfs"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
)

// TestRootChtimesFSSetXattrsConfined verifies that SetXattrs refuses to write
// extended attributes outside the sync root through intermediate symlinks or
// leaf symlinks, skips unsafe/transient namespaces, and writes safe user.*
// attributes inside the root.
func TestRootChtimesFSSetXattrsConfined(t *testing.T) {
	// Set up a sync root and an external directory holding a target file.
	outDir := t.TempDir()
	outsideDir := t.TempDir()
	victim := filepath.Join(outsideDir, "victim.txt")
	if err := os.WriteFile(victim, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(outDir, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(outDir, "leaf-escape")); err != nil {
		t.Fatal(err)
	}
	safeFile := filepath.Join(outDir, "safe.txt")
	if err := os.WriteFile(safeFile, []byte("inside"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Open the root-confined filesystem wrapper.
	root, err := os.OpenRoot(outDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	rfs := &rootChtimesFS{Filesystem: osfs.New(outDir), root: root, outPath: outDir}

	// Reject writing through an intermediate symlink pointing outside outDir.
	err = rfs.SetXattrs("escape/victim.txt", []unixfs.FSXattr{{Name: "user.escape", Value: []byte("bad")}})
	if err == nil {
		t.Fatal("SetXattrs through intermediate symlink escape succeeded, want error")
	}
	xas, _, err := unixfs_block.ReadDiskXattrs(victim)
	if err != nil {
		t.Fatal(err)
	}
	if len(xas) != 0 {
		t.Fatalf("outside victim received xattrs %v via intermediate symlink", xas)
	}

	// Leaf symlink pointing outside must never modify the external target's xattrs.
	_ = rfs.SetXattrs("leaf-escape", []unixfs.FSXattr{{Name: "user.leaf", Value: []byte("bad")}})
	xas, _, err = unixfs_block.ReadDiskXattrs(victim)
	if err != nil {
		t.Fatal(err)
	}
	if len(xas) != 0 {
		t.Fatalf("outside victim received xattrs %v via leaf symlink", xas)
	}

	// Apply mixed safe, privileged, and transient xattrs on safe.txt and verify filtering.
	err = rfs.SetXattrs("safe.txt", []unixfs.FSXattr{
		{Name: "security.capability", Value: []byte("cap")},
		{Name: "system.posix_acl_access", Value: []byte("acl")},
		{Name: "trusted.test", Value: []byte("t")},
		{Name: "com.apple.quarantine", Value: []byte("q")},
		{Name: "user.safe.tag", Value: []byte("ok")},
	})
	if err != nil {
		t.Fatal(err)
	}
	xas, _, err = unixfs_block.ReadDiskXattrs(safeFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(xas) != 1 || xas[0].GetName() != "user.safe.tag" || string(xas[0].GetValue()) != "ok" {
		t.Fatalf("safe.txt xattrs = %v, want only user.safe.tag=ok", xas)
	}
}
