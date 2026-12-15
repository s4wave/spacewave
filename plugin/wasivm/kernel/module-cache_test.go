//go:build !js

package kernel

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/go-git/go-billy/v6/osfs"
)

// distinctEmptyModule returns a valid empty module whose bytes, and so whose
// cache key, differ for each n: a custom section carries n.
func distinctEmptyModule(n int) []byte {
	name := []byte{'n', byte(n)}
	mod := []byte("\x00asm\x01\x00\x00\x00")
	// Custom section: id 0, size, name length, name, one payload byte. wazero
	// reads the payload with bytes.Reader.Read, which returns io.EOF for an
	// empty payload at the end of the module.
	return append(mod, 0, byte(2+len(name)), byte(len(name)), name[0], name[1], 0)
}

// TestModuleCacheEvictionKeepsReferencedModules fills the cache past its
// cap while holding a reference to the first module, then checks the held
// module still instantiates and that hits return the cached entry.
func TestModuleCacheEvictionKeepsReferencedModules(t *testing.T) {
	ctx := context.Background()
	c := newModuleCache(testRuntime(t, ctx))

	held, err := c.acquire(ctx, "", distinctEmptyModule(0))
	if err != nil {
		t.Fatalf("acquire held: %v", err)
	}
	for i := 1; i <= moduleCacheCap; i++ {
		ref, err := c.acquire(ctx, "", distinctEmptyModule(i))
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		ref.release(ctx)
	}
	if held.e.cached {
		t.Fatal("held entry still cached after filling the cache past its cap")
	}
	if c.lru.Len() != moduleCacheCap {
		t.Fatalf("lru holds %d entries, want %d", c.lru.Len(), moduleCacheCap)
	}

	inst, err := held.module().Instantiate(ctx, "held")
	if err != nil {
		t.Fatalf("instantiate evicted but referenced module: %v", err)
	}
	_ = inst.Close(ctx)
	held.release(ctx)

	a, err := c.acquire(ctx, "", distinctEmptyModule(moduleCacheCap))
	if err != nil {
		t.Fatalf("acquire hit: %v", err)
	}
	b := a.dup()
	if a.e != b.e || a.e.refs != 2 {
		t.Fatalf("dup: entries %p %p refs %d, want one entry with 2 refs", a.e, b.e, a.e.refs)
	}
	a.release(ctx)
	b.release(ctx)
}

// TestModuleCacheFileIndex checks that a binary acquired from a file is found
// through the file index, that a same size rewrite of the file no longer
// compares equal, and that eviction drops the index entries of evicted
// binaries.
func TestModuleCacheFileIndex(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	v := newVFS()
	v.host = osfs.New(root)
	c := newModuleCache(testRuntime(t, ctx))

	// Acquire a binary from a file and find it through the index.
	first, second := distinctEmptyModule(1), distinctEmptyModule(2)
	if err := os.WriteFile(filepath.Join(root, "bin"), first, 0o755); err != nil {
		t.Fatal(err)
	}
	ref, err := c.acquire(ctx, "bin", bytes.Clone(first))
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	ref.release(ctx)
	e := c.fileEntry("bin")
	if e == nil || !bytes.Equal(e.image, first) {
		t.Fatal("file index does not hold the acquired binary")
	}
	if same, err := v.hostFileEquals("bin", e.image); err != nil || !same {
		t.Fatalf("hostFileEquals unchanged file = %v, %v; want true", same, err)
	}
	hit := c.acquireEntry(e)
	if hit == nil || hit.e != e {
		t.Fatal("acquireEntry did not return the cached entry")
	}
	hit.release(ctx)

	// Rewrite the file with different bytes of the same size, then a longer
	// and a shorter file that share its prefix.
	for _, data := range [][]byte{second, append(bytes.Clone(first), 0), first[:len(first)-1]} {
		if err := os.WriteFile(filepath.Join(root, "bin"), data, 0o755); err != nil {
			t.Fatal(err)
		}
		if same, err := v.hostFileEquals("bin", e.image); err != nil || same {
			t.Fatalf("hostFileEquals after rewrite to %d bytes = %v, %v; want false", len(data), same, err)
		}
	}

	// Fill the cache past its cap from other files; the evicted entry
	// leaves the index and acquireEntry refuses it.
	for i := 3; i <= moduleCacheCap+3; i++ {
		ref, err := c.acquire(ctx, "other"+strconv.Itoa(i), distinctEmptyModule(i))
		if err != nil {
			t.Fatalf("acquire %d: %v", i, err)
		}
		ref.release(ctx)
	}
	if e.cached || c.fileEntry("bin") != nil {
		t.Fatal("evicted entry still cached or indexed")
	}
	if c.acquireEntry(e) != nil {
		t.Fatal("acquireEntry returned an evicted entry")
	}
	for path, fe := range c.files {
		if !fe.cached {
			t.Fatalf("index entry %s points at an evicted entry", path)
		}
	}
}
