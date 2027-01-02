//go:build !js || goscript

package kernel

import (
	"context"
	"strconv"
	"testing"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/memfs"
	"github.com/go-git/go-billy/v6/util"
)

// newHostProcess returns a process over a root filesystem holding files by
// path.
func newHostProcess(t testing.TB, files map[string]string) (*Process, billy.Filesystem) {
	// Write the files.
	t.Helper()
	host := memfs.New()
	for name, content := range files {
		if err := util.WriteFile(host, name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Start a kernel over them with one process.
	p, _ := newMemProcess(4 * wasmPageSize)
	p.kernel.env = make(map[string]string)
	p.kernel.console = newTTY(p.kernel, false, false)
	p.kernel.initVFS(&Config{RootFS: host})
	return p, host
}

// readGuestFile returns the content the guest reads at path, or the error it
// gets in its place.
func readGuestFile(p *Process, path string) string {
	node := p.kernel.vfs.lookup(path)
	if node == nil {
		return "no file"
	}
	data, errno := p.kernel.readNodeBytes(context.Background(), &OpenFile{node: node, path: path}, 0, 64)
	if errno != 0 {
		return "errno " + strconv.FormatInt(-int64(errno), 10)
	}
	return string(data)
}

// checkFiles checks the guest reads each file of want, and the root filesystem
// holds the same content when host is not nil.
func checkFiles(t *testing.T, p *Process, host billy.Filesystem, want map[string]string) {
	t.Helper()
	for path, content := range want {
		if got := readGuestFile(p, path); got != content {
			t.Errorf("the guest reads %q at %s, want %q", got, path, content)
		}
		if host == nil || content == "no file" {
			continue
		}
		if data, err := util.ReadFile(host, path); err != nil || string(data) != content {
			t.Errorf("the root filesystem holds %q at %s, err %v, want %q", data, path, err, content)
		}
	}
}

// TestRenameDirectoryKeepsFiles checks the files the tree already loaded below
// a directory still read after the directory is renamed.
func TestRenameDirectoryKeepsFiles(t *testing.T) {
	// Load a nested file, then rename the directory above it twice.
	p, host := newHostProcess(t, map[string]string{"/home/a/sub/f": "nested", "/home/a/g": "flat"})
	ctx := context.Background()
	checkFiles(t, p, nil, map[string]string{"/home/a/sub/f": "nested", "/home/a/g": "flat"})
	for _, names := range [][2]string{{"/home/a", "/home/b"}, {"/home/b", "/c"}} {
		if res := p.renameResolved(ctx, names[0], names[1]); res != 0 {
			t.Fatalf("rename %s to %s = %#x", names[0], names[1], res)
		}
	}

	// The files read at the new place and are gone from the old.
	checkFiles(t, p, host, map[string]string{"/c/sub/f": "nested", "/c/g": "flat", "/home/a/g": "no file", "/home/b/g": "no file"})
}

// TestRenameChecks checks rename refuses the moves Linux refuses and leaves
// the files as they were, and replaces an empty directory.
func TestRenameChecks(t *testing.T) {
	// Refuse each move.
	p, host := newHostProcess(t, map[string]string{"/home/a/f": "one", "/home/b/g": "two", "/home/h": "three"})
	ctx := context.Background()
	for _, tc := range []struct {
		from, to string
		want     uint64
	}{
		{"/home/a", "/home/a/inner", negErrno(EINVAL)},
		{"/home/a", "/home/b", negErrno(ENOTEMPTY)},
		{"/home/a", "/home/h", negErrno(ENOTDIR)},
		{"/home/h", "/home/a", negErrno(EISDIR)},
		{"/home/h", "/tmp/h", negErrno(EXDEV)},
		{"/home/h", "/home/h", 0},
	} {
		if res := p.renameResolved(ctx, tc.from, tc.to); res != tc.want {
			t.Errorf("rename %s to %s = %#x, want %#x", tc.from, tc.to, res, tc.want)
		}
	}
	checkFiles(t, p, host, map[string]string{"/home/a/f": "one", "/home/b/g": "two", "/home/h": "three"})

	// Replace a file, then an empty directory.
	for _, names := range [][2]string{{"/home/h", "/home/b/g"}, {"/home/b/g", "/home/g"}, {"/home/a", "/home/b"}} {
		if res := p.renameResolved(ctx, names[0], names[1]); res != 0 {
			t.Fatalf("rename %s to %s = %#x", names[0], names[1], res)
		}
	}
	checkFiles(t, p, host, map[string]string{"/home/b/f": "one", "/home/g": "three", "/home/h": "no file", "/home/a/f": "no file"})
}

// TestHardLinkKeepsContent checks a root filesystem file keeps its content
// under each name left when another is removed, replaced or renamed.
func TestHardLinkKeepsContent(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		// change runs with one file at /obj/tmp and /obj/final, and another at
		// /obj/other.
		change func(p *Process) uint64
		want   map[string]string
	}{{
		name:   "unlink the first name",
		change: func(p *Process) uint64 { return p.unlinkResolved("/obj/tmp", false) },
		want:   map[string]string{"/obj/final": "object", "/obj/tmp": "no file"},
	}, {
		name:   "unlink the second name",
		change: func(p *Process) uint64 { return p.unlinkResolved("/obj/final", false) },
		want:   map[string]string{"/obj/tmp": "object", "/obj/final": "no file"},
	}, {
		name:   "replace the first name",
		change: func(p *Process) uint64 { return p.renameResolved(ctx, "/obj/other", "/obj/tmp") },
		want:   map[string]string{"/obj/final": "object", "/obj/tmp": "other", "/obj/other": "no file"},
	}, {
		name:   "rename the second name over a file",
		change: func(p *Process) uint64 { return p.renameResolved(ctx, "/obj/final", "/obj/other") },
		want:   map[string]string{"/obj/tmp": "object", "/obj/other": "object", "/obj/final": "no file"},
	}, {
		name: "rename the directory, then unlink the first name",
		change: func(p *Process) uint64 {
			if res := p.renameResolved(ctx, "/obj", "/moved"); res != 0 {
				return res
			}
			return p.unlinkResolved("/moved/tmp", false)
		},
		want: map[string]string{"/moved/final": "object", "/obj/final": "no file"},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			// Link the file, as git links an object it wrote to its name.
			p, _ := newHostProcess(t, map[string]string{"/obj/tmp": "object", "/obj/other": "other"})
			if res := p.linkResolved("/obj/tmp", "/obj/final", false); res != 0 {
				t.Fatalf("link = %#x", res)
			}

			// Change the names and read what is left.
			if res := tc.change(p); res != 0 {
				t.Fatalf("change = %#x", res)
			}
			checkFiles(t, p, nil, tc.want)
		})
	}
}

// TestHardLinkCounts checks the link count follows link and unlink, and that
// the root filesystem holds a file whose first name went.
func TestHardLinkCounts(t *testing.T) {
	// Link a file twice, then remove its names oldest first.
	p, host := newHostProcess(t, map[string]string{"/obj/a": "object"})
	node := p.kernel.vfs.lookup("/obj/a")
	for i, name := range []string{"/obj/b", "/obj/c"} {
		if res := p.linkResolved("/obj/a", name, false); res != 0 || node.nlink != uint32(i+2) {
			t.Fatalf("link %s = %#x with %d links, want %d", name, res, node.nlink, i+2)
		}
	}
	for i, name := range []string{"/obj/a", "/obj/b"} {
		if res := p.unlinkResolved(name, false); res != 0 || node.nlink != uint32(2-i) {
			t.Fatalf("unlink %s = %#x with %d links, want %d", name, res, node.nlink, 2-i)
		}
	}
	checkFiles(t, p, host, map[string]string{"/obj/c": "object"})

	// The last name takes the file with it.
	if res := p.unlinkResolved("/obj/c", false); res != 0 {
		t.Fatalf("unlink = %#x", res)
	}
	if entries, err := host.ReadDir("/obj"); err != nil || len(entries) != 0 {
		t.Fatalf("the root filesystem still holds %v, err %v", entries, err)
	}
}
