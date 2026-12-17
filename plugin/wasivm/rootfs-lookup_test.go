//go:build !js

package wasivm_plugin

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/util"
	"github.com/s4wave/spacewave/core/release/publisher"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// openLookupRootfs opens the root filesystem a VM boots, a published unixfs
// tree under an in-memory overlay as openRootfs builds it, read from a local
// World. /usr/bin holds 232 entries, about as many as the BusyBox applets,
// /opt/pkg holds one file, and /usr/sbin is absent.
func openLookupRootfs(tb testing.TB) billy.Filesystem {
	// Publish the tree to a local World.
	ctx := tb.Context()
	le := logrus.NewEntry(logrus.New())
	files := fstest.MapFS{
		"init":         {Data: []byte("x"), Mode: 0o755},
		"bin/busybox":  {Data: []byte("x"), Mode: 0o755},
		"opt/pkg/file": {Data: []byte("lower"), Mode: 0o644},
	}
	for i := range 232 {
		files[fmt.Sprintf("usr/bin/cmd%03d", i)] = &fstest.MapFile{Data: []byte("x"), Mode: 0o755}
	}
	lw, err := publisher.OpenLocalWorld(ctx, le, filepath.Join(tb.TempDir(), "rootfs.s4wave"), "lookup", "lookup")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(lw.Release)
	writePublishedImage(tb, lw, files)

	// Open it as a VM would.
	ws := world.NewEngineWorldState(lw.Engine, false)
	fsys, rel, err := openRootfs(ctx, le, &rootfsSource{ws: ws, key: fillCdnRootfsKey, release: func() {}})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(rel)
	return fsys
}

// BenchmarkRootfsLookup measures path lookups through a VM's root filesystem.
func BenchmarkRootfsLookup(b *testing.B) {
	fsys := openLookupRootfs(b)
	b.Run("lstat-hit", func(b *testing.B) {
		for b.Loop() {
			if _, err := fsys.Lstat("/usr/bin/cmd100"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("lstat-miss-large-dir", func(b *testing.B) {
		for b.Loop() {
			_, _ = fsys.Lstat("/usr/bin/nosuch")
		}
	})
	b.Run("lstat-miss-absent-dir", func(b *testing.B) {
		for b.Loop() {
			_, _ = fsys.Lstat("/usr/sbin/nosuch")
		}
	})
	b.Run("readdir-info", func(b *testing.B) {
		for b.Loop() {
			ents, err := fsys.ReadDir("/usr/bin")
			if err != nil {
				b.Fatal(err)
			}
			for _, ent := range ents {
				if _, err := ent.Info(); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
}

// TestRootfsLookupSeesChanges checks that lookups through directories earlier
// lookups traversed observe entries the overlay creates, renames and removes
// afterward, in both the published lower tree and the upper layer.
func TestRootfsLookupSeesChanges(t *testing.T) {
	// Traverse /usr/bin with a hit and a miss.
	fsys := openLookupRootfs(t)
	if _, err := fsys.Lstat("usr/bin/cmd001"); err != nil {
		t.Fatal(err)
	}
	if _, err := fsys.Lstat("usr/bin/new"); err == nil {
		t.Fatal("usr/bin/new exists before it was created")
	}

	// A file created in the upper layer appears.
	f, err := fsys.Create("usr/bin/new")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := fsys.Lstat("usr/bin/new"); err != nil {
		t.Fatalf("created /usr/bin/new not found: %v", err)
	}

	// A published file renamed and a published file removed disappear.
	if err := fsys.Rename("usr/bin/cmd001", "usr/bin/moved"); err != nil {
		t.Fatal(err)
	}
	if err := fsys.Remove("usr/bin/cmd002"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"usr/bin/cmd001", "usr/bin/cmd002"} {
		if _, err := fsys.Lstat(p); err == nil {
			t.Fatalf("%s still found", p)
		}
	}
	if _, err := fsys.Lstat("usr/bin/moved"); err != nil {
		t.Fatalf("renamed /usr/bin/moved not found: %v", err)
	}

	// A directory created beneath, then removed, comes and goes.
	if err := fsys.MkdirAll("usr/bin/sub/deeper", 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := fsys.Lstat("usr/bin/sub/deeper"); err != nil {
		t.Fatalf("created /usr/bin/sub/deeper not found: %v", err)
	}
	if err := fsys.Remove("usr/bin/sub/deeper"); err != nil {
		t.Fatal(err)
	}
	if err := fsys.Remove("usr/bin/sub"); err != nil {
		t.Fatal(err)
	}
	if _, err := fsys.Lstat("usr/bin/sub/deeper"); err == nil {
		t.Fatal("usr/bin/sub/deeper still found after removal")
	}
	if _, err := fsys.Lstat("usr/bin/sub"); err == nil {
		t.Fatal("usr/bin/sub still found after removal")
	}

	// A published directory whited out disappears with its entries, and comes
	// back empty when created again.
	if _, err := fsys.Lstat("opt/pkg/file"); err != nil {
		t.Fatal(err)
	}
	if err := fsys.Remove("opt/pkg/file"); err != nil {
		t.Fatal(err)
	}
	if err := fsys.Remove("opt/pkg"); err != nil {
		t.Fatal(err)
	}
	if _, err := fsys.Lstat("opt/pkg"); err == nil {
		t.Fatal("opt/pkg still found after removal")
	}
	if err := fsys.MkdirAll("opt/pkg", 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := fsys.Lstat("opt/pkg/file"); err == nil {
		t.Fatal("opt/pkg/file found in the recreated opt/pkg")
	}

	// A published file written through copy-up reads back the new content.
	wf, err := fsys.OpenFile("usr/bin/cmd003", os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wf.Write([]byte("upper")); err != nil {
		t.Fatal(err)
	}
	if err := wf.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := util.ReadFile(fsys, "usr/bin/cmd003"); err != nil || string(got) != "upper" {
		t.Fatalf("usr/bin/cmd003 read %q, %v after the write", got, err)
	}
}
