package unixfs_s4fs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	unixfs_world_testbed "github.com/s4wave/spacewave/db/unixfs/world/testbed"
	"github.com/sirupsen/logrus"
)

// worldMount is a server over a World filesystem and a handle that edits the
// filesystem from outside the mount.
type worldMount struct {
	t *testing.T
	// srv serves the mount.
	srv *Server
	// outside writes through its own cursor.
	outside *unixfs.FSHandle
	// writer commits the server's writes.
	writer *unixfs_world.FSWriter
}

// newWorldMount serves a new World filesystem.
func newWorldMount(t *testing.T) *worldMount {
	// Create the filesystem and the outside writer.
	t.Helper()
	ctx, le := t.Context(), logrus.NewEntry(logrus.New())
	htb, err := hydra_testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(htb.Release)
	outside, wtb, err := unixfs_world_testbed.BuildTestbed(htb, "work", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(outside.Release)

	// Serve it through another cursor.
	cur, writer := unixfs_world.NewFSCursorWithWriter(ctx, le, wtb.WorldState, "work", unixfs_world.FSType_FSType_FS_NODE, wtb.Volume.GetPeerID())
	root, err := unixfs.NewFSHandle(cur)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(root.Release)
	srv, err := NewServerFromHandle(root, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return &worldMount{t: t, srv: srv, outside: outside, writer: writer}
}

// call runs req and fails the test unless the server answers it with want.
func (m *worldMount) call(want ErrCode, req Request) Response {
	// Send the request.
	m.t.Helper()
	req.ID, req.Gen = 1, m.srv.Generation()
	resp := m.srv.Handle(m.t.Context(), req)

	// Check its result.
	if resp.Err != want || resp.Cacheable != (want == ErrOK) {
		m.t.Fatalf("op %d on inode %d name %q: error %d, want %d", req.Op, req.Inode, req.Name, resp.Err, want)
	}
	return resp
}

// lookup returns the reply for an existing entry.
func (m *worldMount) lookup(dir uint64, name string) Response {
	m.t.Helper()
	return m.call(ErrOK, Request{Op: OpLookup, Inode: dir, Name: name})
}

// edit runs an outside edit and waits until the server counts a change.
func (m *worldMount) edit(edit func(root *unixfs.FSHandle) error) {
	// Commit the edit after a request, because the server counts only changes
	// of a tree it was read from.
	m.t.Helper()
	m.call(ErrOK, Request{Op: OpGetAttr, Inode: RootInode})
	before := m.srv.changes.current()
	if err := edit(m.outside); err != nil {
		m.t.Fatal(err)
	}

	// Wait for the served root to change.
	for end := time.Now().Add(10 * time.Second); m.srv.changes.current() == before; {
		if time.Now().After(end) {
			m.t.Fatal("the server did not count the edit")
		}
		time.Sleep(time.Millisecond)
	}
}

// write stores text in the file name below root.
func (m *worldMount) write(root *unixfs.FSHandle, name, text string) error {
	// Open the file.
	f, err := root.Lookup(m.t.Context(), name)
	if err != nil {
		return err
	}
	defer f.Release()

	// Commit the write.
	if err := f.WriteAt(m.t.Context(), 0, []byte(text), time.Now()); err != nil {
		return err
	}
	return f.Sync(m.t.Context())
}

// read returns the stored content of the file name.
func (m *worldMount) read(name string) string {
	// Open the file from outside the mount.
	m.t.Helper()
	f, err := m.outside.Lookup(m.t.Context(), name)
	if err != nil {
		m.t.Fatal(err)
	}
	defer f.Release()

	// Read all of it.
	buf := make([]byte, 64)
	n, err := f.ReadAt(m.t.Context(), 0, buf)
	if err != nil && !errors.Is(err, io.EOF) {
		m.t.Fatal(err)
	}
	return string(buf[:n])
}

// TestServerSeesOutsideEdits verifies the server's part of S4FSFreshness.tla:
// once the epoch moved, a lookup returns the new content, and versions change
// exactly with content.
func TestServerSeesOutsideEdits(t *testing.T) {
	// Store a file and a directory.
	m, ctx := newWorldMount(t), t.Context()
	file, dir := unixfs.NewFSCursorNodeType_File(), unixfs.NewFSCursorNodeType_Dir()
	m.edit(func(root *unixfs.FSHandle) error {
		return root.Mknod(ctx, true, []string{"dir"}, dir, 0o755, time.Now())
	})
	m.edit(func(root *unixfs.FSHandle) error {
		return root.Mknod(ctx, true, []string{"a"}, file, 0o644, time.Now())
	})
	m.edit(func(root *unixfs.FSHandle) error { return m.write(root, "a", "old") })

	// An unchanged tree keeps versions, numbers and the epoch.
	oldA, oldDir := m.lookup(RootInode, "a"), m.lookup(RootInode, "dir")
	missing := m.call(ErrNOENT, Request{Op: OpLookup, Inode: RootInode, Name: "b"})
	epoch := m.srv.changes.current()
	if again := m.lookup(RootInode, "a"); again.Inode != oldA.Inode || again.Version != oldA.Version || again.ParentVersion != oldA.ParentVersion {
		t.Fatalf("lookup changed without an edit: %+v then %+v", oldA, again)
	}
	if missing.ParentVersion != oldA.ParentVersion || oldA.ParentVersion == 0 || m.srv.changes.current() != epoch {
		t.Fatalf("directory version %x, of the missing entry %x", oldA.ParentVersion, missing.ParentVersion)
	}

	// An edit changes the file's version and leaves the directory's alone.
	m.edit(func(root *unixfs.FSHandle) error { return m.write(root, "a", "newer") })
	newA := m.lookup(RootInode, "a")
	page := m.call(ErrOK, Request{Op: OpReadPage, Inode: newA.Inode, Size: 64})
	if string(page.Data) != "newer" || newA.Size != 5 {
		t.Fatalf("read %q, size %d after the edit", page.Data, newA.Size)
	}
	if newA.Inode != oldA.Inode || newA.Version == oldA.Version || page.Version != newA.Version || newA.ParentVersion == oldA.ParentVersion {
		t.Fatalf("lookup before %+v, after %+v, page version %x", oldA, newA, page.Version)
	}
	if again := m.lookup(RootInode, "dir"); again.Version != oldDir.Version || again.Inode != oldDir.Inode {
		t.Fatalf("directory before %+v, after %+v", oldDir, again)
	}

	// Created and removed entries appear and disappear.
	m.edit(func(root *unixfs.FSHandle) error { return root.Mknod(ctx, true, []string{"b"}, dir, 0o700, time.Now()) })
	if b := m.lookup(RootInode, "b"); b.Mode != fs.ModeDir|0o700 {
		t.Fatalf("mode of the new directory: %v", b.Mode)
	}
	m.edit(func(root *unixfs.FSHandle) error { return root.Remove(ctx, []string{"a"}, time.Now()) })
	m.call(ErrNOENT, Request{Op: OpLookup, Inode: RootInode, Name: "a"})
	m.call(ErrNOENT, Request{Op: OpReadPage, Inode: oldA.Inode, Size: 64})
}

// TestServerKeepsInodes verifies that inode numbers survive renames and closed
// handles, and that the server stores what each change operation carries.
func TestServerKeepsInodes(t *testing.T) {
	// Create a directory with files while the server keeps one unused handle.
	m, mtime := newWorldMount(t), time.Unix(1700000000, 123456789)
	m.srv.inodes.limit = 1
	dir := m.call(ErrOK, Request{Op: OpMkdir, Inode: RootInode, Name: "dir", Mode: 0o755})
	m.call(ErrEXIST, Request{Op: OpMkdir, Inode: RootInode, Name: "dir", Mode: 0o755})
	files := make([]Response, 5)
	for i := range files {
		name := "file-" + strconv.Itoa(i)
		files[i] = m.call(ErrOK, Request{Op: OpCreate, Inode: dir.Inode, Name: name, Mode: 0o600, Mtime: mtime})
		m.call(ErrOK, Request{Op: OpWritePage, Inode: files[i].Inode, Data: []byte(name), Mtime: mtime})
	}
	if n := m.srv.inodes.idle.Len(); n > 1 {
		t.Fatalf("%d unused handles open", n)
	}

	// Numbers still name the files after their directory moved.
	m.call(ErrOK, Request{Op: OpRename, Inode: RootInode, Name: "dir", Offset: int64(RootInode), Data: []byte("moved")})
	if moved := m.lookup(RootInode, "moved"); moved.Inode != dir.Inode {
		t.Fatalf("renamed directory has number %d, had %d", moved.Inode, dir.Inode)
	}
	for i, f := range files {
		name := "file-" + strconv.Itoa(i)
		page := m.call(ErrOK, Request{Op: OpReadPage, Inode: f.Inode, Size: 64})
		attrs := m.call(ErrOK, Request{Op: OpGetAttr, Inode: f.Inode})
		if string(page.Data) != name || attrs.Mode != 0o600 || !attrs.Mtime.Equal(mtime) {
			t.Fatalf("%s: read %q, mode %v, time %v", name, page.Data, attrs.Mode, attrs.Mtime)
		}
	}

	// A mode change keeps the time, and a time change is stored.
	m.call(ErrOK, Request{Op: OpSetAttr, Inode: files[0].Inode, Size: SetAttrMode, Mode: 0o755})
	attrs := m.call(ErrOK, Request{Op: OpGetAttr, Inode: files[0].Inode})
	if attrs.Mode != 0o755 || !attrs.Mtime.Equal(mtime) {
		t.Fatalf("after chmod: mode %v, time %v", attrs.Mode, attrs.Mtime)
	}
	later := mtime.Add(time.Hour)
	m.call(ErrOK, Request{Op: OpSetAttr, Inode: files[0].Inode, Size: SetAttrMtime, Mtime: later})
	if attrs := m.call(ErrOK, Request{Op: OpGetAttr, Inode: files[0].Inode}); !attrs.Mtime.Equal(later) {
		t.Fatalf("after utimes: time %v", attrs.Mtime)
	}

	// A link keeps its target as written.
	// The store cannot hold an empty path, so a link to the root names ".".
	for target, want := range map[string]string{"../a/./b": "../a/./b", "/etc/../x": "/etc/../x", "x": "x", "/": "/."} {
		link := m.call(ErrOK, Request{Op: OpSymlink, Inode: RootInode, Name: "link", Data: []byte(target)})
		if got := string(m.call(ErrOK, Request{Op: OpReadlink, Inode: link.Inode}).Data); got != want {
			t.Fatalf("target %q reads %q", target, got)
		}
		if link.Mode&fs.ModeSymlink == 0 || link.Size != uint64(len(want)) {
			t.Fatalf("link %q: mode %v, size %d", target, link.Mode, link.Size)
		}
		m.call(ErrOK, Request{Op: OpUnlink, Inode: RootInode, Name: "link"})
	}

	// A removed file loses its number, and only an empty directory goes.
	m.call(ErrNOTEMPTY, Request{Op: OpUnlink, Inode: RootInode, Name: "moved"})
	for i, f := range files {
		m.call(ErrOK, Request{Op: OpUnlink, Inode: dir.Inode, Name: "file-" + strconv.Itoa(i)})
		m.call(ErrNOENT, Request{Op: OpGetAttr, Inode: f.Inode})
	}
	m.call(ErrOK, Request{Op: OpUnlink, Inode: RootInode, Name: "moved"})
}

// TestReadDirPages verifies that a listing larger than one reply arrives in
// parts that together hold every entry once.
func TestReadDirPages(t *testing.T) {
	// Store more names than one reply holds.
	m, ctx := newWorldMount(t), t.Context()
	names := make([]string, 1000)
	for i := range names {
		names[i] = strconv.Itoa(10000+i) + strings.Repeat("n", 195)
	}
	if err := m.outside.Mknod(ctx, true, names, unixfs.NewFSCursorNodeType_File(), 0o644, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Read the parts through the wire encoding, while someone adds an entry
	// before the last one read, which moves the position of the rest.
	var got []string
	var after string
	frame := make([]byte, WireRespSize)
	for parts := 0; ; parts++ {
		resp := m.call(ErrOK, Request{Op: OpReadDir, Inode: RootInode, Name: after})
		if err := EncodeWireResponse(frame, resp); err != nil {
			t.Fatal(err)
		}
		entries, more := readWireDirents(frame)
		got = append(got, entries...)
		after = got[len(got)-1]
		m.edit(func(root *unixfs.FSHandle) error {
			return root.Mknod(ctx, true, []string{"0" + strconv.Itoa(parts)}, unixfs.NewFSCursorNodeType_File(), 0o644, time.Now())
		})
		if !more {
			if parts == 0 {
				t.Fatal("one reply held the whole listing")
			}
			break
		}
	}
	if strings.Join(got, " ") != strings.Join(names, " ") {
		t.Fatalf("listed %d of %d entries", len(got), len(names))
	}
}

// TestFlushOrdersWrites verifies that a flush stores a file's writes, so an
// outside edit made after the program closed the file stays.
func TestFlushOrdersWrites(t *testing.T) {
	// Write through the mount and close the file.
	m := newWorldMount(t)
	f := m.call(ErrOK, Request{Op: OpCreate, Inode: RootInode, Name: "f", Mode: 0o644})
	m.call(ErrOK, Request{Op: OpWritePage, Inode: f.Inode, Data: []byte("mount")})
	m.call(ErrOK, Request{Op: OpFlush, Inode: f.Inode})
	if got := m.read("f"); got != "mount" {
		t.Fatalf("after the flush the file holds %q", got)
	}

	// Edit the file outside, then store everything the mount still buffers.
	m.edit(func(root *unixfs.FSHandle) error { return m.write(root, "f", "outer") })
	time.Sleep(1500 * time.Millisecond)
	m.call(ErrOK, Request{Op: OpFsync, Inode: RootInode})
	if got := m.read("f"); got != "outer" {
		t.Fatalf("the outside edit became %q", got)
	}

	// A read-only mount has nothing to store.
	m.srv.SetReadOnly(true)
	m.call(ErrOK, Request{Op: OpFlush, Inode: f.Inode})
}

// TestLostWriteIsCounted verifies that the server counts a write it accepted and
// could not store, whichever operation met the failure.
func TestLostWriteIsCounted(t *testing.T) {
	// Refuse the commit of a buffered write.
	m := newWorldMount(t)
	f := m.call(ErrOK, Request{Op: OpCreate, Inode: RootInode, Name: "f", Mode: 0o644})
	refuse := func(context.Context, uint64) error { return errors.New("refused") }
	lost := func(want uint64, op Op) {
		t.Helper()
		if got := m.call(ErrOK, Request{Op: op, Inode: f.Inode, Data: []byte("text")}).Lost; got != want {
			t.Fatalf("operation %d reports %d lost writes, want %d", op, got, want)
		}
	}

	// Another program's stat meets the failure. Every later flush reports it.
	lost(0, OpWritePage)
	m.writer.SetConfirmFunc(refuse)
	m.srv.Handle(t.Context(), Request{ID: 1, Gen: m.srv.Generation(), Op: OpGetAttr, Inode: f.Inode})
	m.writer.SetConfirmFunc(nil)
	lost(1, OpFlush)
	lost(1, OpFlush)
	lost(1, OpFsync)

	// The server meets it when it closes the file's unused handle.
	m.srv.inodes.limit = 0
	m.writer.SetConfirmFunc(refuse)
	lost(1, OpWritePage)
	m.writer.SetConfirmFunc(nil)
	lost(2, OpFlush)

	// A sync of the tree returns the first error once.
	m.call(ErrIO, Request{Op: OpFsync, Inode: RootInode})
	m.call(ErrOK, Request{Op: OpFsync, Inode: RootInode})

	// Learning the file again starts from the current count.
	if got := m.lookup(RootInode, "f").Lost; got != 2 {
		t.Fatalf("a lookup reports %d lost writes, want 2", got)
	}

	// A write is lost when someone moves the file before the server stores it.
	m.srv.inodes.limit = maxOpenHandles
	lost(2, OpWritePage)
	if err := m.outside.RenameEntry(t.Context(), "f", m.outside, "g", time.Now()); err != nil {
		t.Fatal(err)
	}
	lost(3, OpFlush)

	// Storing a file that is gone loses nothing more.
	lost(3, OpFlush)
	lost(3, OpFsync)
}

// TestReplacedFileKeepsNewContent verifies that a write to a file which a rename
// replaces never reaches the file that took its name.
func TestReplacedFileKeepsNewContent(t *testing.T) {
	// Replace the file several times.
	m := newWorldMount(t)
	m.call(ErrOK, Request{Op: OpCreate, Inode: RootInode, Name: "a", Mode: 0o644})
	send := func(req Request) {
		req.ID, req.Gen = 2, m.srv.Generation()
		m.srv.Handle(t.Context(), req)
	}
	for range 10 {
		// Store a new file beside the old one.
		old := m.lookup(RootInode, "a")
		fresh := m.call(ErrOK, Request{Op: OpCreate, Inode: RootInode, Name: "c", Mode: 0o644})
		m.call(ErrOK, Request{Op: OpWritePage, Inode: fresh.Inode, Data: []byte("new")})

		// Hold up the rename until it waits for the other requests.
		var wg sync.WaitGroup
		m.srv.moves.RLock()
		wg.Go(func() {
			send(Request{Op: OpRename, Inode: RootInode, Name: "c", Offset: int64(RootInode), Data: []byte("a")})
		})
		for m.srv.moves.TryRLock() {
			m.srv.moves.RUnlock()
			time.Sleep(time.Millisecond)
		}

		// Write to the old file, which then waits for the rename.
		wg.Go(func() {
			send(Request{Op: OpWritePage, Inode: old.Inode, Data: []byte("old")})
		})
		time.Sleep(5 * time.Millisecond)
		m.srv.moves.RUnlock()
		wg.Wait()

		// The name holds the new file's bytes. Read them through the mount, since
		// the outside view may not show the last commit yet.
		m.call(ErrOK, Request{Op: OpFsync, Inode: RootInode})
		page := m.call(ErrOK, Request{Op: OpReadPage, Inode: m.lookup(RootInode, "a").Inode, Size: 8})
		if got := string(page.Data); got != "new" {
			t.Fatalf("the new file holds %q", got)
		}
	}
}

// TestRenameKeepsWrites verifies that a write the server accepted while it
// renames the file is stored.
func TestRenameKeepsWrites(t *testing.T) {
	// Write each number while the file moves.
	m := newWorldMount(t)
	names := []string{"a", "b"}
	f := m.call(ErrOK, Request{Op: OpCreate, Inode: RootInode, Name: names[0], Mode: 0o644})
	for i := range 60 {
		text := strconv.Itoa(1000 + i)
		var wg sync.WaitGroup
		var resp Response
		wg.Go(func() {
			resp = m.srv.Handle(t.Context(), Request{ID: 2, Gen: m.srv.Generation(), Op: OpWritePage, Inode: f.Inode, Data: []byte(text)})
		})
		m.call(ErrOK, Request{Op: OpRename, Inode: RootInode, Name: names[i%2], Offset: int64(RootInode), Data: []byte(names[(i+1)%2])})
		wg.Wait()

		// The file has it after a flush.
		m.call(ErrOK, Request{Op: OpFlush, Inode: f.Inode})
		page := m.call(ErrOK, Request{Op: OpReadPage, Inode: f.Inode, Size: 64})
		if resp.Err != ErrOK || string(page.Data) != text {
			t.Fatalf("write %s: error %d, the file holds %q", text, resp.Err, page.Data)
		}
	}
}

// TestLookupForgetsReplacedEntry verifies that a name keeps one inode record
// when its entry changes type outside the mount.
func TestLookupForgetsReplacedEntry(t *testing.T) {
	// Replace the entry by one of the other type several times.
	m, ctx := newWorldMount(t), t.Context()
	kinds := []unixfs.FSCursorNodeType{unixfs.NewFSCursorNodeType_File(), unixfs.NewFSCursorNodeType_Dir()}
	var last uint64
	for i := range 6 {
		if i != 0 {
			m.edit(func(root *unixfs.FSHandle) error { return root.Remove(ctx, []string{"x"}, time.Now()) })
		}
		m.edit(func(root *unixfs.FSHandle) error {
			return root.Mknod(ctx, true, []string{"x"}, kinds[i%2], 0o755, time.Now())
		})

		// The entry has a new number and the old one is gone.
		x := m.lookup(RootInode, "x")
		if x.Inode == last {
			t.Fatalf("the replaced entry kept number %d", last)
		}
		if last != 0 {
			m.call(ErrNOENT, Request{Op: OpGetAttr, Inode: last})
		}
		last = x.Inode
	}
	if n := len(m.srv.inodes.inodes); n != 1 {
		t.Fatalf("%d records for one name", n)
	}
}
