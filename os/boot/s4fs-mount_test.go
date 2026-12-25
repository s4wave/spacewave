//go:build linux

package boot

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/osfs"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_s4fs "github.com/s4wave/spacewave/db/unixfs/s4fs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	unixfs_world_testbed "github.com/s4wave/spacewave/db/unixfs/world/testbed"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// skipWithoutS4FS skips the test where this process cannot mount s4fs.
func skipWithoutS4FS(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/dev/s4fs"); err != nil {
		t.Skip(err)
	}
	if os.Geteuid() != 0 {
		t.Skip("mounting s4fs requires root")
	}
}

// TestS4FSPartialWriteKeepsFile verifies that a write covering part of a page
// the kernel has not read keeps the rest of the file, both in the mount and in
// the stored file. It needs root and the s4fs kernel module.
func TestS4FSPartialWriteKeepsFile(t *testing.T) {
	// Store files the kernel has never read.
	skipWithoutS4FS(t)
	stored, target := t.TempDir(), t.TempDir()
	want := make([]byte, 3*os.Getpagesize()+100)
	for i := range want {
		want[i] = byte('a' + i%26)
	}
	for _, name := range []string{"append", "patch"} {
		if err := os.WriteFile(filepath.Join(stored, name), want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mnt, err := MountS4FS(t.Context(), "/dev/s4fs", target, unixfs_billy.NewBillyFSCursor(osfs.New(stored), ""), 4, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mnt.Close() })

	// Append to one file and overwrite bytes across a page boundary in another.
	patch := []byte("PATCH")
	patchAt := os.Getpagesize() - 2
	writes := []struct {
		// name is the file written.
		name string
		// flag opens it for the write.
		flag int
		// at is the write's offset, or the file's end when it appends.
		at int
		// want is the file's content afterwards.
		want []byte
	}{
		{"append", os.O_WRONLY | os.O_APPEND, len(want), append(bytes.Clone(want), patch...)},
		{"patch", os.O_WRONLY, patchAt, append(append(bytes.Clone(want[:patchAt]), patch...), want[patchAt+len(patch):]...)},
	}
	for _, w := range writes {
		// Write without reading the file first.
		f, err := os.OpenFile(filepath.Join(target, w.name), w.flag, 0)
		if err != nil {
			t.Fatal(err)
		}
		if w.flag&os.O_APPEND != 0 {
			_, err = f.Write(patch)
		} else {
			_, err = f.WriteAt(patch, int64(w.at))
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		// Compare the mounted and the stored file.
		for _, dir := range []string{target, stored} {
			got, err := os.ReadFile(filepath.Join(dir, w.name))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, w.want) {
				at := 0
				for at < min(len(got), len(w.want)) && got[at] == w.want[at] {
					at++
				}
				t.Fatalf("%s in %s: %d bytes, want %d; first difference at %d", w.name, dir, len(got), len(w.want), at)
			}
		}
	}
}

// worldMount is a mounted World filesystem.
type worldMount struct {
	// target is the mountpoint.
	target string
	// mnt is the mount.
	mnt *S4FSMount
	// outside edits the filesystem from outside the mount.
	outside *unixfs.FSHandle
	// fence waits until the mount serves every edit committed before the call.
	fence func() error
}

// mountWorld mounts a new World filesystem.
func mountWorld(t *testing.T) *worldMount {
	// Create the filesystem and the outside writer.
	t.Helper()
	skipWithoutS4FS(t)
	ctx, le := t.Context(), logrus.NewEntry(logrus.New())
	htb, err := hydra_testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(htb.Release)

	// Open the outside writer.
	outside, wtb, err := unixfs_world_testbed.BuildTestbed(htb, "work", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(outside.Release)

	// Mount it through another cursor.
	target := t.TempDir()
	cur, _ := unixfs_world.NewFSCursorWithWriter(ctx, le, wtb.WorldState, "work", unixfs_world.FSType_FSType_FS_NODE, wtb.Volume.GetPeerID())
	mnt, err := MountS4FS(ctx, "/dev/s4fs", target, cur, 4, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := mnt.Close(); err != nil {
			t.Error(err)
		}
	})

	// The cursor follows the World from its first use on.
	if _, err := os.Stat(target); err != nil {
		t.Fatal(err)
	}
	return &worldMount{target: target, mnt: mnt, outside: outside, fence: func() error {
		// Read the committed revision.
		obj, err := world.MustGetObject(ctx, wtb.WorldState, "work")
		if err != nil {
			return err
		}
		defer world.ReleaseObjectState(obj)

		// Wait until the mount's cursor follows it.
		_, rev, err := obj.GetRootRef(ctx)
		if err != nil {
			return err
		}
		return cur.WaitObjectRev(ctx, rev)
	}}
}

// ringRequests returns how many requests the kernel sent the server.
func ringRequests(t *testing.T, mnt *S4FSMount) uint64 {
	// Read the counters of the kernel module.
	t.Helper()
	stats, err := unixfs_s4fs.ReadKernelStats(mnt.Dev())
	if err != nil {
		t.Fatal(err)
	}
	return stats.RingRequests
}

// TestS4FSShowsOutsideEdits verifies that a mount shows edits, new files and
// removed files of an outside writer, and that the kernel asks the server
// nothing while the tree stands still. It needs root and the s4fs kernel
// module.
func TestS4FSShowsOutsideEdits(t *testing.T) {
	// Open the mount and define the outside edits and the checks.
	m, ctx := mountWorld(t), t.Context()
	edited, created := filepath.Join(m.target, "edited"), filepath.Join(m.target, "created")
	fence := func(err error) {
		t.Helper()
		if err := errors.Join(err, m.fence()); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, text string) error {
		return m.outside.MknodWithContent(ctx, name, unixfs.NewFSCursorNodeType_File(), int64(len(text)), strings.NewReader(text), 0o644, time.Now())
	}
	reads := func(name, want string) {
		t.Helper()
		if got, err := os.ReadFile(name); err != nil || string(got) != want {
			t.Fatalf("read %q, %v, want %q", got, err, want)
		}
	}

	// A missing file fails with ErrNotExist.
	missing := func(name string) {
		t.Helper()
		if _, err := os.Stat(name); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(name, err)
		}
	}

	// An unchanged tree costs no requests.
	fence(write("edited", "old"))
	reads(edited, "old")
	missing(created)
	before := ringRequests(t, m.mnt)
	for range 100 {
		reads(edited, "old")
		missing(created)
	}
	if sent := ringRequests(t, m.mnt) - before; sent != 0 {
		t.Fatalf("%d requests for cached files", sent)
	}

	// The mount shows each kind of edit.
	f, err := m.outside.Lookup(ctx, "edited")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Release()
	fence(errors.Join(f.WriteAt(ctx, 0, []byte("newer"), time.Now()), f.Sync(ctx)))
	reads(edited, "newer")
	fence(write("created", "new"))
	reads(created, "new")
	fence(m.outside.Remove(ctx, []string{"created"}, time.Now()))
	missing(created)
}

// TestS4FSNeverReadsOldContent verifies the guarantee of S4FSFreshness.tla on
// the kernel module: while an outside writer replaces a file, every page read
// through an open after a fence is at least as new as the fence. It needs root
// and the s4fs kernel module.
func TestS4FSNeverReadsOldContent(t *testing.T) {
	// Store a file whose pages all name its revision.
	m, ctx := mountWorld(t), t.Context()
	page, pages := os.Getpagesize(), 40
	content := func(rev uint64) []byte {
		return bytes.Repeat(binary.LittleEndian.AppendUint64(nil, rev), page*pages/8)
	}

	// Open the file as the outside writer.
	err := m.outside.Mknod(ctx, true, []string{"file"}, unixfs.NewFSCursorNodeType_File(), 0o644, time.Now())
	if err := errors.Join(err, m.fence()); err != nil {
		t.Fatal(err)
	}
	f, err := m.outside.Lookup(ctx, "file")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Release()

	// Replace it while readers check each page against the fence they passed.
	var served atomic.Uint64
	var stop atomic.Bool
	var wg sync.WaitGroup
	var reads, fresh atomic.Uint64
	for range 6 {
		wg.Go(func() {
			for !stop.Load() {
				fence := served.Load()
				got, err := os.ReadFile(filepath.Join(m.target, "file"))
				if err != nil {
					t.Error(err)
					return
				}
				for at := 0; at+page <= len(got); at += page {
					rev := binary.LittleEndian.Uint64(got[at:])
					if rev < fence {
						t.Errorf("page %d has revision %d after a fence at %d", at/page, rev, fence)
						return
					}
					if rev > fence {
						fresh.Add(1)
					}
				}
				reads.Add(1)
			}
		})
	}
	for rev := uint64(1); rev <= 150 && !t.Failed(); rev++ {
		if err := errors.Join(f.WriteAt(ctx, 0, content(rev), time.Now()), f.Sync(ctx), m.fence()); err != nil {
			t.Error(err)
		}
		served.Store(rev)
	}
	stop.Store(true)
	wg.Wait()
	t.Logf("%d reads, %d pages newer than the fence", reads.Load(), fresh.Load())
}

// TestS4FSStoresChanges verifies that changes made in the mount reach the
// stored filesystem and survive dropped caches. It needs root and the s4fs
// kernel module.
func TestS4FSStoresChanges(t *testing.T) {
	// Make each kind of change.
	m := mountWorld(t)
	at := func(name string) string { return filepath.Join(m.target, name) }
	mtime := time.Unix(1700000000, 123456789)
	dir := at("dir")
	steps := []error{
		os.Mkdir(dir, 0o750),
		os.WriteFile(filepath.Join(dir, "file"), []byte("data"), 0o644),
		os.Chmod(filepath.Join(dir, "file"), 0o741),
		os.Chtimes(filepath.Join(dir, "file"), mtime, mtime),
		os.Chmod(dir, 0o711),
		os.Symlink("../else/./where", at("link")),
	}
	if err := errors.Join(steps...); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); !errors.Is(err, unix.ENOTEMPTY) {
		t.Fatalf("rmdir of a directory with a file: %v", err)
	}

	// Compare the mount without its caches, then the store.
	if err := os.WriteFile("/proc/sys/vm/drop_caches", []byte("3"), 0); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "file"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != 0o741 || !info.ModTime().Equal(mtime) || info.Size() != 4 {
		t.Fatalf("file has mode %v, time %v, size %d", info.Mode(), info.ModTime(), info.Size())
	}
	if info, err = os.Stat(dir); err != nil || info.Mode() != fs.ModeDir|0o711 {
		t.Fatalf("directory: %v, %v", info, err)
	}
	if link, err := os.Readlink(at("link")); err != nil || link != "../else/./where" {
		t.Fatalf("link reads %q, %v", link, err)
	}
	h, _, err := m.outside.LookupPath(t.Context(), "dir/file")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	buf := make([]byte, 8)
	if n, _ := h.ReadAt(t.Context(), 0, buf); string(buf[:n]) != "data" {
		t.Fatalf("stored file reads %q", buf[:n])
	}
}

// TestS4FSRemovesLargeDirectory verifies that a listing larger than one reply is
// complete and that removing every listed entry empties the directory. It needs
// root and the s4fs kernel module.
func TestS4FSRemovesLargeDirectory(t *testing.T) {
	// Store more names than one reply holds.
	m := mountWorld(t)
	names := make([]string, 1500)
	for i := range names {
		names[i] = strconv.Itoa(10000+i) + strings.Repeat("n", 195)
	}
	err := m.outside.Mknod(t.Context(), true, names, unixfs.NewFSCursorNodeType_File(), 0o644, time.Now())
	if err := errors.Join(err, m.fence()); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(m.target); err != nil || len(entries) != len(names) {
		t.Fatalf("%d entries, %v", len(entries), err)
	}

	// Remove the entries in the order the kernel lists them, a few at a time.
	d, err := os.Open(m.target)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for {
		part, err := d.Readdirnames(50)
		for _, name := range part {
			if err := os.Remove(filepath.Join(m.target, name)); err != nil {
				t.Fatal(err)
			}
		}
		if err != nil {
			break
		}
	}
	left, err := os.ReadDir(m.target)
	if err != nil || len(left) != 0 {
		t.Fatalf("%d entries left, %v", len(left), err)
	}
}

// TestS4FSCloseStoresWrites verifies the guarantee of S4FSClose.tla on the
// kernel module: a closed file's writes are stored, and an outside edit made
// after the close stays. It needs root and the s4fs kernel module.
func TestS4FSCloseStoresWrites(t *testing.T) {
	// Write each file, close it and replace it from outside at once.
	m, ctx := mountWorld(t), t.Context()
	const files = 20
	name := func(i int) string { return "file" + strconv.Itoa(i) }
	for i := range files {
		if err := os.WriteFile(filepath.Join(m.target, name(i)), []byte("mount"), 0o644); err != nil {
			t.Fatal(err)
		}
		f := m.open(t, name(i))
		err := errors.Join(f.WriteAt(ctx, 0, []byte("outer"), time.Now()), f.Sync(ctx))
		f.Release()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Storing everything the mount holds changes none of them.
	unix.Sync()
	if err := m.fence(); err != nil {
		t.Fatal(err)
	}
	for i := range files {
		if got, err := os.ReadFile(filepath.Join(m.target, name(i))); err != nil || string(got) != "outer" {
			t.Fatalf("%s holds %q: %v", name(i), got, err)
		}
	}

	// A file removed while open has nothing left to store.
	f, err := os.Create(filepath.Join(m.target, "gone"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("temporary")
	if err := errors.Join(err, os.Remove(f.Name()), f.Close()); err != nil {
		t.Fatal(err)
	}
}

// TestS4FSListsWhileChanging verifies that listing a directory that takes
// several requests ends while its entries keep changing, and has each entry
// that stays exactly once. It needs root and the s4fs kernel module.
func TestS4FSListsWhileChanging(t *testing.T) {
	// Store more entries than one reply holds.
	m, ctx := mountWorld(t), t.Context()
	names := make([]string, 2000)
	for i := range names {
		names[i] = strconv.Itoa(10000+i) + strings.Repeat("n", 195)
	}
	file := unixfs.NewFSCursorNodeType_File()
	if err := errors.Join(m.outside.Mknod(ctx, true, names, file, 0o644, time.Now()), m.fence()); err != nil {
		t.Fatal(err)
	}

	// Add and remove entries before, between and after the others, until the
	// listings are done.
	var stop atomic.Bool
	var changes atomic.Uint64
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; !stop.Load(); i++ {
			other := []string{[]string{"0", "10500", "11999z"}[i%3] + "other"}
			if err := errors.Join(m.outside.Mknod(ctx, true, other, file, 0o644, time.Now()), m.outside.Remove(ctx, other, time.Now())); err != nil {
				t.Error(err)
				return
			}
			changes.Add(2)
		}
	})
	listings := 0
	for ; changes.Load() < 200 && !t.Failed(); listings++ {
		ents, err := os.ReadDir(m.target)
		if err != nil {
			t.Error(err)
			break
		}
		var got []string
		for _, ent := range ents {
			if !strings.HasSuffix(ent.Name(), "other") {
				got = append(got, ent.Name())
			}
		}
		if !slices.Equal(got, names) {
			t.Errorf("listed %d of %d entries", len(got), len(names))
			break
		}
	}

	// Stop the changes.
	stop.Store(true)
	wg.Wait()
	t.Logf("%d changes during %d listings", changes.Load(), listings)
}

// TestS4FSStoresMappedWrites verifies that writes through a mapping are stored
// when it is unmapped, although the file was closed before them. It needs root
// and the s4fs kernel module.
func TestS4FSStoresMappedWrites(t *testing.T) {
	// Map a file and close it.
	m, ctx := mountWorld(t), t.Context()
	name := filepath.Join(m.target, "mapped")
	if err := os.WriteFile(name, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := unix.Mmap(int(f.Fd()), 0, 6, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}

	// Write through the mapping and unmap it. Then edit the file outside.
	copy(data, "mapped")
	if err := unix.Munmap(data); err != nil {
		t.Fatal(err)
	}
	outside := m.open(t, "mapped")
	defer outside.Release()
	if err := errors.Join(outside.WriteAt(ctx, 0, []byte("edited"), time.Now()), outside.Sync(ctx)); err != nil {
		t.Fatal(err)
	}

	// The edit stays.
	unix.Sync()
	if err := m.fence(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(name); err != nil || string(got) != "edited" {
		t.Fatalf("the file holds %q: %v", got, err)
	}
}

// TestS4FSStoresAppendsDuringWriteback verifies that appends reach the store
// while other closes write the same file back. It needs root and the s4fs kernel
// module.
func TestS4FSStoresAppendsDuringWriteback(t *testing.T) {
	// Append lines while others open and close the file.
	m, ctx := mountWorld(t), t.Context()
	name := filepath.Join(m.target, "log")
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	var closes atomic.Uint64
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for !stop.Load() {
				other, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND, 0)
				if err := errors.Join(err, other.Close()); err != nil {
					t.Error(err)
					return
				}
				closes.Add(1)
			}
		})
	}

	// Each line names its number, so a lost one shows. Keep going until enough
	// closes met an append.
	var want bytes.Buffer
	for i := 0; i < 20000 || closes.Load() < 200 && !t.Failed(); i++ {
		line := strconv.Itoa(1000000+i) + strings.Repeat("x", 92) + "\n"
		want.WriteString(line)
		if _, err := f.WriteString(line); err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	wg.Wait()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// The stored file has every byte once the outside handle caught up.
	outside := m.open(t, "log")
	defer outside.Release()
	got, n := make([]byte, want.Len()+1), 0
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && !bytes.Equal(got[:n], want.Bytes()); {
		if n, err = readFull(ctx, outside, got); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d closes during the appends", closes.Load())
	if !bytes.Equal(got[:n], want.Bytes()) {
		at := 0
		for at < min(n, want.Len()) && got[at] == want.Bytes()[at] {
			at++
		}
		t.Fatalf("stored %d of %d bytes, first difference at %d", n, want.Len(), at)
	}
}

// mountStored mounts a new directory, which it returns, at target.
func mountStored(t *testing.T) (stored, target string, mnt *S4FSMount) {
	// Unmount it with the test.
	t.Helper()
	skipWithoutS4FS(t)
	stored, target = t.TempDir(), t.TempDir()
	mnt, err := MountS4FS(t.Context(), "/dev/s4fs", target, unixfs_billy.NewBillyFSCursor(osfs.New(stored), ""), 4, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mnt.Close() })
	return stored, target, mnt
}

// TestS4FSRefusedTruncateKeepsFile has the server refuse to resize a file with
// unsent writes. The mount must keep its size and bytes, and store them later. It
// needs root and the s4fs kernel module.
func TestS4FSRefusedTruncateKeepsFile(t *testing.T) {
	// Store a file and change it without sending the change.
	stored, target, mnt := mountStored(t)
	want := bytes.Repeat([]byte("spacewave "), 2000)
	if err := os.WriteFile(filepath.Join(target, "file"), want, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(target, "file"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	copy(want[len(want)-5:], "dirty")
	if _, err := f.WriteAt([]byte("dirty"), int64(len(want)-5)); err != nil {
		t.Fatal(err)
	}

	// Fail to cut it and to extend it.
	mnt.srv.SetReadOnly(true)
	for _, size := range []int64{0, 100, int64(len(want)) + 10000} {
		if err := f.Truncate(size); !errors.Is(err, unix.EROFS) {
			t.Fatalf("truncate to %d: %v", size, err)
		}
		info, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() != int64(len(want)) {
			t.Fatalf("a refused truncate to %d left %d bytes, want %d", size, info.Size(), len(want))
		}
		got := make([]byte, len(want))
		if _, err := f.ReadAt(got, 0); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("a refused truncate to %d changed the bytes: %v", size, err)
		}
	}
	mnt.srv.SetReadOnly(false)

	// Store the change, then resize it for real.
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{len(want), 100, 9000} {
		if err := f.Truncate(int64(size)); err != nil {
			t.Fatal(err)
		}
		want = append(want[:min(size, len(want))], make([]byte, max(0, size-len(want)))...)
		for _, dir := range []string{target, stored} {
			if got, err := os.ReadFile(filepath.Join(dir, "file")); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("%d bytes in %s after a truncate to %d: %v", len(got), dir, size, err)
			}
		}
	}
}

// TestS4FSTruncateDuringWriteback cuts a file while others send its pages. None may
// extend the stored file again. It needs root and the s4fs kernel module.
func TestS4FSTruncateDuringWriteback(t *testing.T) {
	// Send the pages all the time.
	stored, target, _ := mountStored(t)
	f, err := os.OpenFile(filepath.Join(target, "file"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var stop atomic.Bool
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop.Store(true)
	for range 3 {
		wg.Go(func() {
			for !stop.Load() {
				if err := unix.SyncFileRange(int(f.Fd()), 0, 0, unix.SYNC_FILE_RANGE_WRITE); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}

	// Write pages and cut them off again.
	page := bytes.Repeat([]byte{'x'}, 40*os.Getpagesize())
	for i := range 2000 {
		size := 100 + i%5000
		if _, err := f.WriteAt(page, 0); err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(int64(size)); err != nil {
			t.Fatal(err)
		}
		if i%10 == 0 {
			if err := f.Sync(); err != nil {
				t.Fatal(err)
			}
		}
		got, err := os.Stat(filepath.Join(stored, "file"))
		if err != nil {
			t.Fatal(err)
		}
		if got.Size() != int64(size) {
			t.Fatalf("round %d stored %d bytes, want %d", i, got.Size(), size)
		}
	}
}

// TestS4FSDisconnectWhileServing disconnects mounts whose requests are running. The
// race detector checks the use of the device and of its descriptor. It needs root
// and the s4fs kernel module.
func TestS4FSDisconnectWhileServing(t *testing.T) {
	skipWithoutS4FS(t)
	for range 50 {
		// Keep the server and the device busy.
		stored, target := t.TempDir(), t.TempDir()
		mnt, err := MountS4FS(t.Context(), "/dev/s4fs", target, unixfs_billy.NewBillyFSCursor(osfs.New(stored), ""), 4, false)
		if err != nil {
			t.Fatal(err)
		}
		var served atomic.Uint64
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Go(func() {
				for name := filepath.Join(target, strconv.Itoa(i)); os.WriteFile(name, []byte("x"), 0o644) == nil; {
					served.Add(1)
				}
			})
		}
		wg.Go(func() {
			for {
				if _, err := unixfs_s4fs.ReadKernelStats(mnt.Dev()); err != nil {
					if !errors.Is(err, os.ErrClosed) {
						t.Error(err)
					}
					return
				}
			}
		})

		// End it in the middle of that.
		for served.Load() < 20 {
			time.Sleep(time.Millisecond)
		}
		mnt.Disconnect()
		wg.Wait()
		if err := mnt.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// open opens the file name for the outside writer, which follows the World and
// can see a new file a little later than the mount does.
func (m *worldMount) open(t *testing.T, name string) *unixfs.FSHandle {
	// Look it up until it appears.
	t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		f, err := m.outside.Lookup(t.Context(), name)
		if err == nil {
			return f
		}
		if time.Now().After(end) {
			t.Fatal(err)
		}
	}
}

// readFull reads f from its start until buf is full or the file ends.
func readFull(ctx context.Context, f *unixfs.FSHandle, buf []byte) (int, error) {
	// Read part by part.
	read := 0
	for read < len(buf) {
		n, err := f.ReadAt(ctx, int64(read), buf[read:])
		read += int(n)
		if errors.Is(err, io.EOF) || err == nil && n == 0 {
			break
		}
		if err != nil {
			return read, err
		}
	}
	return read, nil
}
