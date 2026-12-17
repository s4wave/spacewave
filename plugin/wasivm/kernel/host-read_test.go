//go:build !js || goscript

package kernel

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"sync/atomic"
	"testing"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/memfs"
	"github.com/go-git/go-billy/v6/util"
)

// gatedFS holds its first Open until gate closes, as a root filesystem read
// waits for a block the CDN has not delivered yet.
type gatedFS struct {
	billy.Filesystem
	// opened is set by the first Open, the only one the gate holds.
	opened atomic.Bool
	// entered closes when the first Open starts waiting.
	entered chan struct{}
	// gate releases the first Open.
	gate chan struct{}
}

// Open waits on the gate the first time, then opens the file.
func (g *gatedFS) Open(name string) (billy.File, error) {
	// Hold the first Open until the gate closes.
	if !g.opened.Swap(true) {
		close(g.entered)
		<-g.gate
	}
	return g.Filesystem.Open(name)
}

// TestHostReadReleasesKernelLock checks that a read of a root filesystem file
// waits without the kernel lock, so other host calls run meanwhile, and that
// it reserves its range of the offset first, so a second read of the same
// description takes the following bytes.
func TestHostReadReleasesKernelLock(t *testing.T) {
	// Back /tmp/slow with a gated root filesystem file.
	p, mem := fsTestProcess()
	k := p.kernel
	host := &gatedFS{Filesystem: memfs.New(), entered: make(chan struct{}), gate: make(chan struct{})}
	if err := util.WriteFile(host, "slow", []byte("abcdefgh"), 0o644); err != nil {
		t.Fatal(err)
	}
	k.vfs.host = host
	fd, node := openTestFile(p, "slow", nil)
	node.hostPath, node.size = "slow", 8
	ctx := context.WithValue(context.Background(), processContextKey{}, p)

	// Start a read that waits in the root filesystem.
	const first, second = 1024, 2048
	done := make(chan uint64)
	go func() {
		k.mu.Lock()
		res := p.sysRead(ctx, fd, first, 4)
		k.mu.Unlock()
		done <- res
	}()
	<-host.entered
	defer func() {
		select {
		case <-host.gate:
		default:
			close(host.gate)
		}
	}()

	// The kernel lock is free while it waits, and the offset is past its range.
	if !k.mu.TryLock() {
		t.Fatal("kernel lock held across a root filesystem read")
	}
	of := p.fds[fd]
	if of.offset != 4 {
		t.Fatalf("offset during the read = %d, want 4", of.offset)
	}

	// A second read of the description takes the next four bytes.
	if res := p.sysRead(ctx, fd, second, 4); res != 4 {
		t.Fatalf("second read = %#x, want 4", res)
	}
	k.mu.Unlock()

	// Let the first read finish and check both reads and the offset.
	close(host.gate)
	if res := <-done; res != 4 {
		t.Fatalf("first read = %#x, want 4", res)
	}
	got1, _ := mem.Read(first, 4)
	got2, _ := mem.Read(second, 4)
	if !bytes.Equal(got1, []byte("abcd")) || !bytes.Equal(got2, []byte("efgh")) {
		t.Fatalf("reads = %q, %q; want abcd, efgh", got1, got2)
	}
	if of.offset != 8 {
		t.Fatalf("offset after both reads = %d, want 8", of.offset)
	}
}

// TestHostReadGivesBackShortRead checks that a read past the end of a root
// filesystem file leaves the offset at the end of the bytes it took.
func TestHostReadGivesBackShortRead(t *testing.T) {
	// Back /tmp/short with a root filesystem file of three bytes.
	p, _ := fsTestProcess()
	host := memfs.New()
	if err := util.WriteFile(host, "short", []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.kernel.vfs.host = host
	fd, node := openTestFile(p, "short", nil)
	node.hostPath, node.size = "short", 3

	// Read more than it holds.
	ctx := context.WithValue(context.Background(), processContextKey{}, p)
	p.kernel.mu.Lock()
	res := p.sysRead(ctx, fd, 1024, 16)
	p.kernel.mu.Unlock()
	if res != 3 {
		t.Fatalf("read = %#x, want 3", res)
	}
	if off := p.fds[fd].offset; off != 3 {
		t.Fatalf("offset = %d, want 3", off)
	}
}

// TestHostWriteReleasesKernelLock checks that a first write to a root
// filesystem file fetches it without the kernel lock, and that an appending
// write takes the file's end only after the fetch, so it lands after a write
// another description made meanwhile.
func TestHostWriteReleasesKernelLock(t *testing.T) {
	// Back two appending descriptions of /tmp/log with a gated file.
	p, _ := fsTestProcess()
	k := p.kernel
	host := &gatedFS{Filesystem: memfs.New(), entered: make(chan struct{}), gate: make(chan struct{})}
	if err := util.WriteFile(host, "log", []byte("base"), 0o644); err != nil {
		t.Fatal(err)
	}
	k.vfs.host = host
	fd1, node := openTestFile(p, "log", nil)
	node.hostPath, node.size = "log", 4
	p.fds[fd1].flags = oWRONLY | oAPPEND
	fd2 := p.installFD(&OpenFile{node: node, path: "/tmp/log", flags: oWRONLY | oAPPEND}, false)
	ctx := context.WithValue(context.Background(), processContextKey{}, p)

	// Start a write that waits for the fetch.
	done := make(chan uint64)
	go func() {
		k.mu.Lock()
		res := p.writeOutBytes(ctx, fd1, []byte("ab"))
		k.mu.Unlock()
		done <- res
	}()
	select {
	case <-host.entered:
	case res := <-done:
		t.Fatalf("write returned %#x without fetching the file first", res)
	}
	defer func() {
		select {
		case <-host.gate:
		default:
			close(host.gate)
		}
	}()

	// The kernel lock is free meanwhile, and the other description appends.
	if !k.mu.TryLock() {
		t.Fatal("kernel lock held across a root filesystem fetch for a write")
	}
	if res := p.writeOutBytes(ctx, fd2, []byte("xy")); res != 2 {
		t.Fatalf("second write = %#x, want 2", res)
	}
	k.mu.Unlock()

	// The first write appends after the second.
	close(host.gate)
	if res := <-done; res != 2 {
		t.Fatalf("first write = %#x, want 2", res)
	}
	got, err := util.ReadFile(host.Filesystem, "log")
	if err != nil || string(got) != "basexyab" {
		t.Fatalf("file = %q, %v; want basexyab", got, err)
	}
	if !node.hostLocal {
		t.Fatal("written node not marked local")
	}
}

// TestHostMmapReleasesKernelLock checks that mmap of a root filesystem file
// fetches its range without the kernel lock, then fills the memory.
func TestHostMmapReleasesKernelLock(t *testing.T) {
	// Back /tmp/map with a gated root filesystem file.
	p, mem := fsTestProcess()
	k := p.kernel
	host := &gatedFS{Filesystem: memfs.New(), entered: make(chan struct{}), gate: make(chan struct{})}
	if err := util.WriteFile(host, "map", []byte("abcdefgh"), 0o644); err != nil {
		t.Fatal(err)
	}
	k.vfs.host = host
	fd, node := openTestFile(p, "map", nil)
	node.hostPath, node.size = "map", 8
	ctx := context.WithValue(context.Background(), processContextKey{}, p)

	// Start a private mapping that waits for the fetch.
	done := make(chan uint64)
	go func() {
		k.mu.Lock()
		res := p.sysMmap(ctx, mmapTestAddr, 8, 0, 0x2, fd, 0)
		k.mu.Unlock()
		done <- res
	}()
	select {
	case <-host.entered:
	case res := <-done:
		t.Fatalf("mmap returned %#x without fetching the file first", res)
	}
	defer func() {
		select {
		case <-host.gate:
		default:
			close(host.gate)
		}
	}()

	// The kernel lock is free meanwhile.
	if !k.mu.TryLock() {
		t.Fatal("kernel lock held across a root filesystem fetch for mmap")
	}
	k.mu.Unlock()

	// The mapping holds the file.
	close(host.gate)
	if res := <-done; res != 0 {
		t.Fatalf("mmap = %#x, want 0", res)
	}
	if got, _ := mem.Read(mmapTestAddr, 8); string(got) != "abcdefgh" {
		t.Fatalf("mapped = %q, want abcdefgh", got)
	}
}

// TestHostChangeReleasesKernelLock checks that truncating a root filesystem
// file, at open or through its descriptor, and changing its mode or times
// fetch the file without the kernel lock before the overlay copies it up.
func TestHostChangeReleasesKernelLock(t *testing.T) {
	for _, tc := range []struct {
		name string
		// change runs the operation on /tmp/f, open as fd.
		change func(ctx context.Context, p *Process, fd uint32) uint64
		// want is the file's content afterward.
		want string
		// path is the root filesystem path the file ends at, or "f".
		path string
	}{{
		name: "open-trunc",
		change: func(ctx context.Context, p *Process, _ uint32) uint64 {
			return p.openResolved(ctx, "/tmp/f", oWRONLY|oTRUNC, 0)
		},
	}, {
		name: "ftruncate",
		change: func(ctx context.Context, p *Process, fd uint32) uint64 {
			return uint64(p.wasiFDFileStatSetSize(ctx, fd, 2))
		},
		want: "ab",
	}, {
		name: "fchmod",
		change: func(ctx context.Context, p *Process, fd uint32) uint64 {
			return p.sysFchmod(ctx, fd, 0o600)
		},
		want: "abcd",
	}, {
		name: "futimes",
		change: func(ctx context.Context, p *Process, fd uint32) uint64 {
			return uint64(p.wasiFDFileStatSetTimes(ctx, fd, 0, 0, wasiFilestatSetMtimNow))
		},
		want: "abcd",
	}, {
		name: "rename",
		change: func(ctx context.Context, p *Process, _ uint32) uint64 {
			return p.renameResolved(ctx, "/tmp/f", "/tmp/g")
		},
		want: "abcd",
		path: "/g",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			// Back /tmp/f with a gated root filesystem file.
			p, _ := fsTestProcess()
			k := p.kernel
			host := &gatedFS{Filesystem: memfs.New(), entered: make(chan struct{}), gate: make(chan struct{})}
			if err := util.WriteFile(host, "f", []byte("abcd"), 0o644); err != nil {
				t.Fatal(err)
			}
			k.vfs.host = host
			fd, node := openTestFile(p, "f", nil)
			node.hostPath, node.size = "f", 4
			k.vfs.root.children["tmp"].hostPath = "/"
			ctx := context.WithValue(context.Background(), processContextKey{}, p)

			// Start the change and wait for its fetch.
			done := make(chan uint64)
			go func() {
				k.mu.Lock()
				res := tc.change(ctx, p, fd)
				k.mu.Unlock()
				done <- res
			}()
			select {
			case <-host.entered:
			case res := <-done:
				t.Fatalf("returned %#x without fetching the file first", res)
			}

			// The kernel lock is free meanwhile.
			locked := k.mu.TryLock()
			if locked {
				k.mu.Unlock()
			}
			close(host.gate)
			if !locked {
				t.Fatal("kernel lock held across a root filesystem fetch")
			}

			// The change lands.
			if res := <-done; errnoFailed(res) {
				t.Fatalf("change = %#x", res)
			}
			got, err := util.ReadFile(host.Filesystem, cmp.Or(tc.path, "f"))
			if err != nil || string(got) != tc.want {
				t.Fatalf("file = %q, %v; want %q", got, err, tc.want)
			}
			if !node.hostLocal {
				t.Fatal("changed node not marked local")
			}
		})
	}
}

// gatedDirFS holds its first ReadDir once armed, as a listing of a root
// filesystem directory waits for blocks the CDN has not delivered yet, and
// counts the listings.
type gatedDirFS struct {
	billy.Filesystem
	// armed starts gating, after the test's setup lists the root.
	armed atomic.Bool
	// listed counts the ReadDir calls made while armed.
	listed atomic.Int32
	// entered closes when the first armed ReadDir starts waiting.
	entered chan struct{}
	// gate releases the first armed ReadDir.
	gate chan struct{}
}

// ReadDir waits on the gate the first time it is armed, then lists dir.
func (g *gatedDirFS) ReadDir(dir string) ([]fs.DirEntry, error) {
	// Hold the first armed listing until the gate closes.
	if g.armed.Load() && g.listed.Add(1) == 1 {
		close(g.entered)
		<-g.gate
	}
	return g.Filesystem.ReadDir(dir)
}

// TestHostLookupReleasesKernelLock checks that a PATH search through cold
// root filesystem directories fetches them without the kernel lock, then
// finds the program, and that a second search fetches nothing.
func TestHostLookupReleasesKernelLock(t *testing.T) {
	// Back /usr/bin/tool with a gated root filesystem.
	p, _ := newMemProcess(4 * wasmPageSize)
	k := p.kernel
	host := &gatedDirFS{Filesystem: memfs.New(), entered: make(chan struct{}), gate: make(chan struct{})}
	if err := util.WriteFile(host, "/usr/bin/tool", []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	k.vfs = newVFS()
	k.vfs.host = host
	k.vfs.loadHostChildren(k.vfs.root, "/")
	host.armed.Store(true)
	p.env = map[string]string{"PATH": "/sbin:/usr/bin"}
	ctx := context.WithValue(context.Background(), processContextKey{}, p)

	// Start the search and wait for its fetch.
	done := make(chan string)
	go func() {
		k.mu.Lock()
		path := p.lookPath(ctx, "tool")
		k.mu.Unlock()
		done <- path
	}()
	select {
	case <-host.entered:
	case path := <-done:
		t.Fatalf("returned %q without fetching the directories first", path)
	}

	// The kernel lock is free meanwhile.
	locked := k.mu.TryLock()
	if locked {
		k.mu.Unlock()
	}
	close(host.gate)
	if !locked {
		t.Fatal("kernel lock held across a root filesystem fetch")
	}

	// The search finds the program and leaves its directories warm.
	if path := <-done; path != "/usr/bin/tool" {
		t.Fatalf("lookPath = %q", path)
	}
	usr := k.vfs.root.children["usr"]
	if !usr.listed || !usr.children["bin"].listed {
		t.Fatal("searched directories not listed")
	}

	// A second search lists nothing.
	listed := host.listed.Load()
	k.mu.Lock()
	path := p.lookPath(ctx, "tool")
	k.mu.Unlock()
	if path != "/usr/bin/tool" || host.listed.Load() != listed {
		t.Fatalf("second lookPath = %q after %d more listings", path, host.listed.Load()-listed)
	}
}

// TestPrivateRootFSAnswersFromTree checks that over a private root
// filesystem a repeated PATH search for a missing program and a stat of a
// host file ask the root filesystem nothing, and that the names the kernel
// creates and removes in a listed directory are found and gone. Over a shared
// root filesystem a program added from outside is found.
func TestPrivateRootFSAnswersFromTree(t *testing.T) {
	for _, private := range []bool{true, false} {
		t.Run(fmt.Sprint("private=", private), func(t *testing.T) {
			// Back /usr/bin/tool with a counting root filesystem.
			p, mem := newMemProcess(4 * wasmPageSize)
			k := p.kernel
			host := &countingFS{Filesystem: memfs.New()}
			if err := util.WriteFile(host.Filesystem, "/usr/bin/tool", []byte("x"), 0o755); err != nil {
				t.Fatal(err)
			}
			k.vfs = newVFS()
			k.vfs.host = host
			k.vfs.private = private
			k.vfs.loadHostChildren(k.vfs.root, "/")
			p.env = map[string]string{"PATH": "/usr/sbin:/usr/bin"}
			ctx := context.WithValue(context.Background(), processContextKey{}, p)
			k.mu.Lock()
			defer k.mu.Unlock()

			// Search twice for a missing program, then stat the tool.
			if path := p.lookPath(ctx, "nosuch"); path != "" {
				t.Fatalf("lookPath(nosuch) = %q", path)
			}
			calls := host.calls.Load()
			if path := p.lookPath(ctx, "nosuch"); path != "" {
				t.Fatalf("second lookPath(nosuch) = %q", path)
			}
			tool := k.vfs.lookup("/usr/bin/tool")
			p.writeStat(mem, 0, tool)
			if got := host.calls.Load() - calls; private && got != 0 {
				t.Fatalf("second search and stat made %d root filesystem calls", got)
			}

			// A truncate records the size and a new modification time, which
			// a shared root filesystem reports instead.
			before := tool.mtime
			if errno := p.truncateNode(ctx, tool, 0); errno != 0 {
				t.Fatalf("truncate: %d", int64(errno))
			}
			p.writeStat(mem, 0, tool)
			if tool.size != 0 || (private && !tool.mtime.After(before)) {
				t.Fatalf("after truncate size %d, mtime %v not after %v", tool.size, tool.mtime, before)
			}

			// A program added from outside is found only over a shared root.
			if err := util.WriteFile(host.Filesystem, "/usr/bin/nosuch", []byte("x"), 0o755); err != nil {
				t.Fatal(err)
			}
			want := "/usr/bin/nosuch"
			if private {
				want = ""
			}
			if path := p.lookPath(ctx, "nosuch"); path != want {
				t.Fatalf("lookPath(nosuch) after an outside write = %q, want %q", path, want)
			}

			// The kernel's own names are found in the listed directory, and
			// a removed one is gone.
			if errno := p.mkdirResolved("/usr/bin/sub", 0o755); errno != 0 {
				t.Fatalf("mkdir: %d", int64(errno))
			}
			if _, errno := p.createFile("/usr/bin/sub/f", 0, 0o644); errno != 0 {
				t.Fatalf("create: %d", int64(errno))
			}
			if _, errno := p.createFile("/usr/bin/new", 0, 0o755); errno != 0 {
				t.Fatalf("create: %d", int64(errno))
			}
			if k.vfs.lookup("/usr/bin/sub/f") == nil || p.lookPath(ctx, "new") != "/usr/bin/new" {
				t.Fatal("created names not found")
			}
			if errno := p.unlinkResolved("/usr/bin/new", false); errno != 0 {
				t.Fatalf("unlink: %d", int64(errno))
			}
			if path := p.lookPath(ctx, "new"); path != "" {
				t.Fatalf("lookPath(new) after unlink = %q", path)
			}
		})
	}
}
