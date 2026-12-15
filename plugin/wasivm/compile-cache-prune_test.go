//go:build !js

package wasivm_plugin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine/native"
)

// TestCompileCacheLiveDir checks that the live directory name openCompileCache
// returns is the one wazero writes its entries in, so pruning never takes the
// live entries for another version's.
func TestCompileCacheLiveDir(t *testing.T) {
	ctx := context.Background()
	wasm, err := os.ReadFile(filepath.Join("testdata", "wasivm-echo.wasm"))
	if err != nil {
		t.Fatal(err)
	}
	cache, dir, live, err := openCompileCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close(ctx)
	rt := native.New(ctx, cache)
	defer rt.Close(ctx)
	mod, err := rt.Compile(ctx, wasm)
	if err != nil {
		t.Fatal(err)
	}
	mod.Close(ctx)

	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || ents[0].Name() != live {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("cache directory holds %v, want only %s", names, live)
	}
	written, err := os.ReadDir(filepath.Join(dir, live))
	if err != nil {
		t.Fatal(err)
	}
	if len(written) != 1 || !isCompileCacheEntry(written[0].Name()) {
		t.Fatalf("live directory holds %d files, want one entry", len(written))
	}
}

// TestPruneCompileCache checks what one pruning pass removes and keeps.
func TestPruneCompileCache(t *testing.T) {
	le := logrus.NewEntry(logrus.New())
	now := time.Now()
	old := now.Add(-2 * compileCacheStaleAge)
	const live = "wazero-v2-amd64-linux"
	key := func(i byte) string { return fmt.Sprintf("%064x", i) }

	// write creates the file at path with size bytes, modified at mod.
	write := func(t *testing.T, path string, size int, mod time.Time) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	// exists reports whether path exists, without following a link.
	exists := func(path string) bool {
		_, err := os.Lstat(path)
		return err == nil
	}

	t.Run("live directory missing", func(t *testing.T) {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "wazero-v1-amd64-linux", key(1)), 10, old)
		if err := os.Chtimes(filepath.Join(dir, "wazero-v1-amd64-linux"), old, old); err != nil {
			t.Fatal(err)
		}
		pruneCompileCache(le, dir, live, 1, now)
		if !exists(filepath.Join(dir, "wazero-v1-amd64-linux", key(1))) {
			t.Fatal("pruned without finding the live directory")
		}
	})

	t.Run("other versions", func(t *testing.T) {
		dir := t.TempDir()
		write(t, filepath.Join(dir, live, key(1)), 10, now)
		write(t, filepath.Join(dir, "wazero-v1-amd64-linux", key(1)), 10, old)
		write(t, filepath.Join(dir, "wazero-v0-amd64-linux", key(1)), 10, now)
		write(t, filepath.Join(dir, "other", key(1)), 10, old)
		for _, d := range []string{"wazero-v1-amd64-linux", "other"} {
			if err := os.Chtimes(filepath.Join(dir, d), old, old); err != nil {
				t.Fatal(err)
			}
		}

		pruneCompileCache(le, dir, live, compileCacheMaxBytes, now)
		if exists(filepath.Join(dir, "wazero-v1-amd64-linux")) {
			t.Error("kept a stale directory of another version")
		}
		for _, keep := range []string{
			filepath.Join(dir, live, key(1)),
			filepath.Join(dir, "wazero-v0-amd64-linux", key(1)),
			filepath.Join(dir, "other", key(1)),
		} {
			if !exists(keep) {
				t.Errorf("removed %s", keep)
			}
		}
	})

	t.Run("symbolic link", func(t *testing.T) {
		dir := t.TempDir()
		write(t, filepath.Join(dir, live, key(1)), 10, now)
		target := t.TempDir()
		write(t, filepath.Join(target, key(1)), 10, old)
		if err := os.Symlink(target, filepath.Join(dir, "wazero-link")); err != nil {
			t.Skip(err)
		}
		// Prune as if long after, so the age check passes the link.
		pruneCompileCache(le, dir, live, compileCacheMaxBytes, now.Add(2*compileCacheStaleAge))
		if !exists(filepath.Join(dir, "wazero-link")) || !exists(filepath.Join(target, key(1))) {
			t.Fatal("pruning removed a symbolic link or followed it")
		}
	})

	t.Run("over the cap", func(t *testing.T) {
		dir := t.TempDir()
		liveDir := filepath.Join(dir, live)
		// Ten entries of 100 bytes, entry i written i minutes after the first.
		for i := range 10 {
			write(t, filepath.Join(liveDir, key(byte(i))), 100, old.Add(time.Duration(i)*time.Minute))
		}
		write(t, filepath.Join(liveDir, key(20)+".123.tmp"), 100, old)
		write(t, filepath.Join(liveDir, key(21)+".456.tmp"), 100, now)
		write(t, filepath.Join(liveDir, "notes"), 100, old)

		pruneCompileCache(le, dir, live, 800, now)
		for i := range 10 {
			// Half the cap leaves the four entries written last.
			if got, want := exists(filepath.Join(liveDir, key(byte(i)))), i >= 6; got != want {
				t.Errorf("entry %d exists = %v, want %v", i, got, want)
			}
		}
		if exists(filepath.Join(liveDir, key(20)+".123.tmp")) {
			t.Error("kept an old unfinished write")
		}
		if !exists(filepath.Join(liveDir, key(21)+".456.tmp")) {
			t.Error("removed a recent unfinished write")
		}
		if !exists(filepath.Join(liveDir, "notes")) {
			t.Error("removed a file that is not an entry")
		}
	})

	t.Run("under the cap", func(t *testing.T) {
		dir := t.TempDir()
		liveDir := filepath.Join(dir, live)
		for i := range 4 {
			write(t, filepath.Join(liveDir, key(byte(i))), 100, old)
		}
		pruneCompileCache(le, dir, live, 400, now)
		for i := range 4 {
			if !exists(filepath.Join(liveDir, key(byte(i)))) {
				t.Errorf("removed entry %d under the cap", i)
			}
		}
	})
}

func TestCompileCacheNames(t *testing.T) {
	entry := strings.Repeat("ab", 32)
	for name, want := range map[string]bool{
		entry:                   true,
		strings.ToUpper(entry):  false,
		entry[:62]:              false,
		entry + "00":            false,
		entry + ".1234.tmp":     false,
		"wazero-v1-amd64-linux": false,
	} {
		if got := isCompileCacheEntry(name); got != want {
			t.Errorf("isCompileCacheEntry(%q) = %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]bool{
		entry + ".1234.tmp": true,
		entry + ".tmp":      false,
		entry:               false,
		"x.1234.tmp":        false,
	} {
		if got := isCompileCacheTmp(name); got != want {
			t.Errorf("isCompileCacheTmp(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestCompileCachePrunerMarks checks that starting a pass marks the live
// directory in use, recreating it when a peer removed it, so a peer's pass
// does not take it for stale.
func TestCompileCachePrunerMarks(t *testing.T) {
	// A private cache directory, as openCompileCache creates.
	dir := filepath.Join(t.TempDir(), compileCacheDirName)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := &compileCachePruner{
		le:       logrus.NewEntry(logrus.New()),
		dir:      dir,
		live:     "wazero-v2-amd64-linux",
		maxBytes: compileCacheMaxBytes,
	}
	// Hold the pass as running so start only marks.
	p.running.Store(true)

	// A cache directory that became a symbolic link is left alone.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err == nil {
		linked := &compileCachePruner{le: p.le, dir: link, live: p.live, maxBytes: p.maxBytes}
		linked.running.Store(true)
		linked.start()
		if _, err := os.Lstat(filepath.Join(dir, p.live)); err == nil {
			t.Fatal("start marked a live directory through a symbolic link")
		}
	}

	before := time.Now().Add(-time.Second)
	p.start()
	fi, err := os.Stat(filepath.Join(dir, p.live))
	if err != nil {
		t.Fatalf("start did not recreate the live directory: %v", err)
	}
	if fi.ModTime().Before(before) {
		t.Fatalf("live directory modified %v, before start at %v", fi.ModTime(), before)
	}
}
