package unixfs_sync

import (
	"io/fs"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	memfs "github.com/go-git/go-billy/v6/memfs"
	billy_util "github.com/go-git/go-billy/v6/util"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
)

// openSourceFS opens a handle on src that the test releases when it ends.
func openSourceFS(tb testing.TB, src fs.FS) *unixfs.FSHandle {
	tb.Helper()
	cursor, err := unixfs_iofs.NewFSCursor(src)
	if err != nil {
		tb.Fatal(err)
	}
	handle, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		cursor.Release()
		tb.Fatal(err)
	}
	tb.Cleanup(handle.Release)
	return handle
}

// vanishedFS lists an entry of its MapFS that no longer opens.
type vanishedFS struct {
	fstest.MapFS
	// gone is the path of the entry.
	gone string
}

// Open fails for the vanished entry.
func (f vanishedFS) Open(name string) (fs.File, error) {
	if name == f.gone {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return f.MapFS.Open(name)
}

// Stat fails for the vanished entry.
func (f vanishedFS) Stat(name string) (fs.FileInfo, error) {
	if name == f.gone {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
	}
	return f.MapFS.Stat(name)
}

// TestSyncSkipsVanishedEntry checks that a source entry removed after its
// directory was listed does not stop the sync of the entries after it.
func TestSyncSkipsVanishedEntry(t *testing.T) {
	// List three files, the first of which is gone when the sync opens it.
	src := vanishedFS{gone: "dir/a", MapFS: fstest.MapFS{
		"dir/a": {Data: []byte("a"), Mode: 0o644},
		"dir/b": {Data: []byte("b"), Mode: 0o644},
		"dir/c": {Data: []byte("c"), Mode: 0o644},
	}}
	out := memfs.New()
	if err := SyncToBilly(t.Context(), out, openSourceFS(t, src), DeleteMode_DeleteMode_DURING, nil); err != nil {
		t.Fatal(err)
	}

	// Require the files after it.
	for _, name := range []string{"b", "c"} {
		if data, err := billy_util.ReadFile(out, "dir/"+name); err != nil || string(data) != name {
			t.Fatalf("file %s = %q, %v", name, data, err)
		}
	}
	if _, err := out.Stat("dir/a"); err == nil {
		t.Fatal("the vanished file was written")
	}
}

// TestSyncReleasesSkippedEntries checks that a delete pass releases the source
// entries it skips because the destination lacks them, by requiring the source
// cursor to be released with the caller's handle.
func TestSyncReleasesSkippedEntries(t *testing.T) {
	// Open a source with a file the destination directory lacks.
	cursor, err := unixfs_iofs.NewFSCursor(fstest.MapFS{"dir/a": {Data: []byte("a"), Mode: 0o644}})
	if err != nil {
		t.Fatal(err)
	}
	handle, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		cursor.Release()
		t.Fatal(err)
	}
	out := memfs.New()
	if err := out.MkdirAll("dir", 0o755); err != nil {
		t.Fatal(err)
	}

	// Run only the delete pass, then release the last handle the caller holds.
	err = SyncToBilly(t.Context(), out, handle, DeleteMode_DeleteMode_ONLY, nil)
	handle.Release()
	if err != nil {
		t.Fatal(err)
	}
	if !cursor.CheckReleased() {
		t.Fatal("the sync kept a handle on the source")
	}
}

// BenchmarkSyncSmallFiles checks out a tree of small files, as a plugin's
// assets or a source checkout is.
func BenchmarkSyncSmallFiles(b *testing.B) {
	// Spread the files over directories of 50.
	const count = 1000
	src := fstest.MapFS{}
	for i := range count {
		src["d"+strconv.Itoa(i/50)+"/f"+strconv.Itoa(i)] = &fstest.MapFile{
			Data: make([]byte, 512), Mode: 0o644, ModTime: time.Unix(1000, 0),
		}
	}
	handle := openSourceFS(b, src)

	// Write every file to a new destination.
	b.ReportAllocs()
	for b.Loop() {
		if err := SyncToBilly(b.Context(), memfs.New(), handle, DeleteMode_DeleteMode_DURING, nil); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Microseconds())/float64(b.N*count), "us/file")
}
