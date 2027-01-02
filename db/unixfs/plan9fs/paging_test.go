package plan9fs

import (
	"math"
	"strconv"
	"testing"
	"testing/fstest"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
)

// newWideServer serves a directory of n files with the root attached and open
// as fid 0.
func newWideServer(tb testing.TB, n int, msize uint32) *Server {
	// Open a handle over the files.
	tb.Helper()
	files := make(fstest.MapFS, n)
	for i := range n {
		files["file-"+strconv.Itoa(1000000+i)] = &fstest.MapFile{}
	}
	cursor, err := unixfs_iofs.NewFSCursor(files)
	if err != nil {
		tb.Fatal(err)
	}
	handle, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		tb.Fatal(err)
	}
	srv := NewServer(handle)
	tb.Cleanup(srv.ReleaseAll)

	// Negotiate the message size, attach and open the root.
	version := NewWriteBuffer(32)
	version.WriteU32(msize)
	version.WriteString("9P2000.L")
	attach := NewWriteBuffer(32)
	attach.WriteU32(0)
	attach.WriteU32(0xFFFFFFFF)
	attach.WriteString("user")
	attach.WriteString("")
	attach.WriteU32(1000)
	open := NewWriteBuffer(8)
	open.WriteU32(0)
	open.WriteU32(0)
	exchange(tb, srv, TVERSION, version.Bytes())
	exchange(tb, srv, TATTACH, attach.Bytes())
	exchange(tb, srv, TLOPEN, open.Bytes())
	return srv
}

// exchange sends one request, requires its success response and returns the
// whole response.
func exchange(tb testing.TB, srv *Server, kind uint8, payload []byte) []byte {
	tb.Helper()
	resp, err := srv.HandleMessage(tb.Context(), buildMessage(kind, 1, payload))
	if err != nil {
		tb.Fatal(err)
	}
	if resp[4] != kind+1 {
		tb.Fatalf("request %d: response type %d", kind, resp[4])
	}
	return resp
}

// readWholeDir reads fid 0 page by page, as a client does, and returns the
// names and the length of the largest response.
func readWholeDir(tb testing.TB, srv *Server, count uint32) ([]string, int) {
	tb.Helper()
	var names []string
	var offset uint64
	largest := 0
	for {
		// Ask for the page after the last entry read.
		req := NewWriteBuffer(16)
		req.WriteU32(0)
		req.WriteU64(offset)
		req.WriteU32(count)
		resp := exchange(tb, srv, TREADDIR, req.Bytes())
		largest = max(largest, len(resp))
		page := NewReadBuffer(resp[headerSize+4:])
		if page.Remaining() == 0 {
			return names, largest
		}

		// Decode its entries.
		for page.Remaining() != 0 {
			page.ReadQID()
			offset = page.ReadU64()
			page.ReadU8()
			names = append(names, page.ReadString())
			if page.Err() != nil {
				tb.Fatal(page.Err())
			}
		}
	}
}

// TestReaddirFitsMessageSize checks that a client asking for more than the
// negotiated message size gets pages that fit it and every entry once.
func TestReaddirFitsMessageSize(t *testing.T) {
	const msize = 4096
	srv := newWideServer(t, 500, msize)
	names, largest := readWholeDir(t, srv, math.MaxUint32)
	if largest > msize {
		t.Errorf("response of %d bytes passes the message size %d", largest, msize)
	}
	if len(names) != 500 {
		t.Fatalf("read %d entries, want 500", len(names))
	}
	for i, name := range names {
		if want := "file-" + strconv.Itoa(1000000+i); name != want {
			t.Fatalf("entry %d is %q, want %q", i, name, want)
		}
	}
}

// TestReaddirCountTooSmall checks that a count no entry fits fails instead of
// reading as the end of the directory.
func TestReaddirCountTooSmall(t *testing.T) {
	srv := newWideServer(t, 3, 8192)
	req := NewWriteBuffer(16)
	req.WriteU32(0)
	req.WriteU64(0)
	req.WriteU32(8)
	resp, err := srv.HandleMessage(t.Context(), buildMessage(TREADDIR, 1, req.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	assertRLError(t, resp, EIO)
}

// TestPartialWalkInPlaceKeepsFid checks that a walk in place that stops early
// leaves the fid where it was, as the client expects of a failed walk.
func TestPartialWalkInPlaceKeepsFid(t *testing.T) {
	// Walk fid 0 onto itself through a name that does not exist.
	srv := newTestServer(t)
	defer srv.ReleaseAll()
	attachTestRoot(t, t.Context(), srv)
	walk := NewWriteBuffer(64)
	walk.WriteU32(0)
	walk.WriteU32(0)
	walk.WriteU16(2)
	walk.WriteString("subdir")
	walk.WriteString("nope")
	resp := exchange(t, srv, TWALK, walk.Bytes())
	if n := NewReadBuffer(resp[headerSize:]).ReadU16(); n != 1 {
		t.Fatalf("walked %d names, want 1", n)
	}

	// The fid still lists the root.
	names := doReaddir(t, t.Context(), srv, 0)
	if len(names) != 2 || names[0] != "hello.txt" {
		t.Fatalf("fid 0 lists %v", names)
	}
}

// TestClonedFidKeepsQIDPath checks that a fid reports one QID path, which its
// clone shares and another file does not.
func TestClonedFidKeepsQIDPath(t *testing.T) {
	// Clone the root fid and walk a third to a file.
	srv, ctx := newTestServer(t), t.Context()
	defer srv.ReleaseAll()
	attachTestRoot(t, ctx, srv)
	clone := NewWriteBuffer(16)
	clone.WriteU32(0)
	clone.WriteU32(1)
	clone.WriteU16(0)
	exchange(t, srv, TWALK, clone.Bytes())
	doWalk(t, ctx, srv, 0, 2, "hello.txt")

	// Compare the paths their attributes report.
	path := func(fid uint32) uint64 {
		r := NewReadBuffer(sendGetattr(t, ctx, srv, fid)[headerSize:])
		_ = r.ReadU64()
		return r.ReadQID().Path
	}
	if root := path(0); root != path(0) || root != path(1) || root == path(2) {
		t.Fatalf("paths %d, %d and %d", root, path(1), path(2))
	}
}

// TestHugeOffsets checks that an offset past the signed range reads nothing and
// refuses a write, instead of reaching the file as a negative one.
func TestHugeOffsets(t *testing.T) {
	// Open the fixture file.
	srv, ctx := newTestServer(t), t.Context()
	defer srv.ReleaseAll()
	attachTestRoot(t, ctx, srv)
	doWalk(t, ctx, srv, 0, 1, "hello.txt")
	sendLopen(t, ctx, srv, 1)

	// Read and write at the unsigned maximum.
	if data := doRead(t, ctx, srv, 1, math.MaxUint64, 16); len(data) != 0 {
		t.Errorf("read %q", data)
	}
	write := NewWriteBuffer(32)
	write.WriteU32(1)
	write.WriteU64(math.MaxUint64)
	write.WriteU32(1)
	write.WriteBytes([]byte("x"))
	resp, err := srv.HandleMessage(ctx, buildMessage(TWRITE, 1, write.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	assertRLError(t, resp, EINVAL)
}

// BenchmarkReaddirPages measures reading a whole directory in 8 KiB pages.
func BenchmarkReaddirPages(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			srv := newWideServer(b, n, 8192)
			for b.Loop() {
				if names, _ := readWholeDir(b, srv, 8000); len(names) != n {
					b.Fatalf("read %d entries", len(names))
				}
			}
		})
	}
}
