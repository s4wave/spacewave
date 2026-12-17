package kernel

import (
	"container/list"
	"context"
	"crypto/sha256"
	"maps"
	"sync"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel/engine"
)

// moduleCacheCap bounds how many distinct binaries stay compiled. A shell
// session execs a handful of binaries (BusyBox, an editor) over and over, so
// a small bound keeps every hot binary resident while a guest that writes and
// execs many distinct binaries cannot grow host memory without limit.
const moduleCacheCap = 16

// moduleCacheFilesCap bounds the root filesystem file index. Many paths may
// name one cached binary, so the index is cleared when it reaches this size;
// it is only a shortcut and rebuilds as files are exec'd again.
const moduleCacheFilesCap = 4 * moduleCacheCap

// moduleCache owns the compiled modules the kernel instantiates processes
// from, keyed by the SHA-256 of the binary's bytes as read from the VFS.
//
// Every exec of a cached binary skips prepareGuest and the engine's decode,
// validation and compilation, which grow with the size of the binary. A
// lookup costs one hash of the binary and one map read under mtx. Keying by
// content, not path, keeps a rewritten file from running stale code.
//
// A second index maps a root filesystem file to the entry last compiled from
// it. Each entry keeps the bytes it was compiled from, so an exec of an
// indexed file streams the file and compares it with those bytes (see
// VFS.hostFileEquals) instead of reading it into a new buffer and hashing it.
// The comparison is exact, so a rewrite is caught even when the file's size
// and modification time are unchanged. The price is one copy of each cached
// binary, at most moduleCacheCap of them.
//
// Each process holds a moduleRef from exec until its instance closes. The
// engine cannot instantiate a closed module, so an entry evicted from the LRU
// stays open until its last reference is released; the cap bounds idle
// entries, and referenced ones are bounded by the live processes. Closing the
// runtime closes every module, so Kernel.Close needs nothing from the cache.
type moduleCache struct {
	rt engine.Runtime

	// mtx guards lru, entries, files and every entry's refs and cached
	// fields. Compilation and Close run outside mtx.
	mtx sync.Mutex
	// lru orders cached entries from most to least recently used.
	lru *list.List
	// entries maps a binary's hash to its element in lru.
	entries map[[sha256.Size]byte]*list.Element
	// files maps a root filesystem path to the cached entry last compiled
	// from it. Every value is in entries; evictLocked removes the rest.
	files map[string]*moduleCacheEntry
}

// moduleCacheEntry is one compiled binary in a moduleCache. Every field but
// refs and cached is set before the entry is shared and never changes.
type moduleCacheEntry struct {
	key [sha256.Size]byte
	mod engine.Module
	// globals are the export names of the module's mutable globals, which
	// a fork copies.
	globals []string
	// sigIgn holds the handler values the binary passes for SIG_IGN. It is
	// never modified.
	sigIgn []uint32
	// image is the binary mod was compiled from, before prepareGuest.
	image []byte
	// refs counts the moduleRefs held on this entry.
	refs int
	// cached is true while the entry is in lru and entries.
	cached bool
}

// moduleRef is a process's hold on a compiled module. Release it exactly once.
type moduleRef struct {
	c *moduleCache
	e *moduleCacheEntry
}

// newModuleCache returns an empty cache that compiles with rt.
func newModuleCache(rt engine.Runtime) *moduleCache {
	return &moduleCache{
		rt:      rt,
		lru:     list.New(),
		entries: make(map[[sha256.Size]byte]*list.Element),
		files:   make(map[string]*moduleCacheEntry),
	}
}

// acquire returns a reference to the compiled module for wasm read from the
// root filesystem file at hostPath, compiling it on a miss, and indexes
// hostPath to its entry. An empty hostPath indexes nothing. The entry may
// keep wasm, so the caller must not modify it afterwards. Two concurrent
// misses on the same binary both compile; the first to finish is kept and
// the other is closed.
func (c *moduleCache) acquire(ctx context.Context, hostPath string, wasm []byte) (*moduleRef, error) {
	// Key the binary by its content.
	key := sha256.Sum256(wasm)

	// Return the cached module on a hit.
	c.mtx.Lock()
	if ref := c.hitLocked(key); ref != nil {
		c.indexFileLocked(hostPath, ref.e)
		c.mtx.Unlock()
		return ref, nil
	}
	c.mtx.Unlock()

	// Prepare and compile outside mtx; this is the cost a hit saves.
	prepared, err := prepareGuest(wasm)
	if err != nil {
		return nil, err
	}
	mod, err := c.rt.Compile(ctx, prepared.wasm)
	if err != nil {
		return nil, err
	}

	// Keep a module a concurrent miss cached first, else insert this one.
	c.mtx.Lock()
	if ref := c.hitLocked(key); ref != nil {
		c.indexFileLocked(hostPath, ref.e)
		c.mtx.Unlock()
		_ = mod.Close(ctx)
		return ref, nil
	}
	e := &moduleCacheEntry{key: key, mod: mod, globals: prepared.globals, sigIgn: prepared.sigIgn, image: wasm, refs: 1, cached: true}
	c.entries[key] = c.lru.PushFront(e)
	c.indexFileLocked(hostPath, e)
	closed := c.evictLocked()
	c.mtx.Unlock()

	// Close evicted modules no process references.
	for _, m := range closed {
		_ = m.Close(ctx)
	}
	return &moduleRef{c: c, e: e}, nil
}

// fileEntry returns the cached entry last compiled from the root filesystem
// file at hostPath, or nil. Its image may be read without mtx.
func (c *moduleCache) fileEntry(hostPath string) *moduleCacheEntry {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.files[hostPath]
}

// acquireEntry returns a new reference to e if it is still cached, or nil.
// The caller found e with fileEntry and checked that the file holds e.image.
func (c *moduleCache) acquireEntry(e *moduleCacheEntry) *moduleRef {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if !e.cached {
		return nil
	}
	return c.hitLocked(e.key)
}

// indexFileLocked records e as the entry compiled from the root filesystem
// file at hostPath, clearing the index first when it is full.
func (c *moduleCache) indexFileLocked(hostPath string, e *moduleCacheEntry) {
	if hostPath == "" {
		return
	}
	if _, ok := c.files[hostPath]; !ok && len(c.files) >= moduleCacheFilesCap {
		clear(c.files)
	}
	c.files[hostPath] = e
}

// hitLocked returns a new reference to the cached entry for key, or nil.
func (c *moduleCache) hitLocked(key [sha256.Size]byte) *moduleRef {
	// Look up the entry and mark it most recently used.
	el, ok := c.entries[key]
	if !ok {
		return nil
	}
	c.lru.MoveToFront(el)
	e := el.Value.(*moduleCacheEntry)
	e.refs++
	return &moduleRef{c: c, e: e}
}

// evictLocked drops least recently used entries past moduleCacheCap and
// returns the modules of those no process references, for the caller to
// close outside mtx. A referenced entry closes on its last release.
func (c *moduleCache) evictLocked() []engine.Module {
	var closed []engine.Module
	for c.lru.Len() > moduleCacheCap {
		old := c.lru.Remove(c.lru.Back()).(*moduleCacheEntry)
		delete(c.entries, old.key)
		maps.DeleteFunc(c.files, func(_ string, e *moduleCacheEntry) bool {
			return e == old
		})
		old.cached = false
		if old.refs == 0 {
			closed = append(closed, old.mod)
		}
	}
	return closed
}

// module returns the referenced compiled module.
func (r *moduleRef) module() engine.Module {
	return r.e.mod
}

// globals returns the export names of the module's mutable globals.
func (r *moduleRef) globals() []string {
	return r.e.globals
}

// dup returns a second reference to the same module, or nil for a nil
// reference, as a process built without a program holds.
func (r *moduleRef) dup() *moduleRef {
	// A process without a program holds no reference.
	if r == nil {
		return nil
	}

	// Count the new reference.
	r.c.mtx.Lock()
	r.e.refs++
	r.c.mtx.Unlock()
	return &moduleRef{c: r.c, e: r.e}
}

// release drops the reference, closing the module if the cache already
// evicted it and this was the last reference.
func (r *moduleRef) release(ctx context.Context) {
	// Drop the reference; an evicted entry closes with its last one.
	r.c.mtx.Lock()
	r.e.refs--
	closeMod := r.e.refs == 0 && !r.e.cached
	r.c.mtx.Unlock()
	if closeMod {
		_ = r.e.mod.Close(ctx)
	}
}
