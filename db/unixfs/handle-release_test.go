package unixfs

import (
	"context"
	"io"
	"slices"
	"strconv"
	"testing"
	"time"
)

// fakeDirOps is a directory that holds every name.
type fakeDirOps struct {
	fakeOps
}

// GetIsDirectory reports a directory.
func (o *fakeDirOps) GetIsDirectory() bool { return true }

// GetIsFile reports that the node is not a file.
func (o *fakeDirOps) GetIsFile() bool { return false }

// Lookup opens an empty directory under any name.
func (o *fakeDirOps) Lookup(ctx context.Context, name string) (FSCursor, error) {
	return &fakeCursor{ops: &fakeDirOps{}}, nil
}

// openHandles opens count handles below a new root: one per name, or count
// handles on one name when shared is set.
func openHandles(tb testing.TB, count int, shared bool) (*FSHandle, []*FSHandle) {
	// Open the root.
	root, err := NewFSHandle(&fakeCursor{ops: &fakeDirOps{}})
	if err != nil {
		tb.Fatal(err)
	}

	// Look up the children.
	handles := make([]*FSHandle, count)
	for i := range handles {
		name := "shared"
		if !shared {
			name = strconv.Itoa(1e6 + i)
		}
		if handles[i], err = root.Lookup(tb.Context(), name); err != nil {
			tb.Fatal(err)
		}
	}
	return root, handles
}

// TestReleaseManyHandles releases the handles of one directory in several
// orders and checks that each release drops only its own inode.
func TestReleaseManyHandles(t *testing.T) {
	for _, shared := range []bool{true, false} {
		// Release every third handle, then the rest from the end.
		root, handles := openHandles(t, 100, shared)
		for i := 0; i < len(handles); i += 3 {
			handles[i].Release()
		}
		for i, h := range handles {
			if !shared && (i%3 == 0) != h.i().checkReleased() {
				t.Fatalf("shared=%v handle %d inode released = %v", shared, i, h.i().checkReleased())
			}
		}
		for i, handle := range slices.Backward(handles) {
			released := i%3 == 0 && (!shared || i == 0)
			if handle.i().checkReleased() != released {
				t.Fatalf("shared=%v handle %d inode released = %v", shared, i, !released)
			}
			handle.Release()
		}

		// The pins may keep recent inodes until the root goes.
		root.Release()
		for i, h := range handles {
			if !h.i().checkReleased() {
				t.Fatalf("shared=%v handle %d inode still live", shared, i)
			}
		}
		if n := len(root.i().children) + len(root.i().refs); n != 0 {
			t.Fatalf("shared=%v root keeps %d children and refs", shared, n)
		}
	}
}

// BenchmarkReleaseHandles measures releasing every open handle of a directory,
// newest first.
func BenchmarkReleaseHandles(b *testing.B) {
	for _, shared := range []bool{true, false} {
		for _, count := range []int{2000, 20000} {
			b.Run("shared="+strconv.FormatBool(shared)+"/handles="+strconv.Itoa(count), func(b *testing.B) {
				for range b.N {
					b.StopTimer()
					root, handles := openHandles(b, count, shared)
					b.StartTimer()
					for _, handle := range slices.Backward(handles) {
						handle.Release()
					}
					b.StopTimer()
					root.Release()
				}
			})
		}
	}
}

// fakeEOFOps is a file that reports io.EOF with the last bytes read.
type fakeEOFOps struct {
	fakeFileOps
}

// ReadAt reads committed bytes and reports EOF at the end of the file.
func (o *fakeEOFOps) ReadAt(ctx context.Context, offset int64, data []byte) (int64, error) {
	n, err := o.fakeFileOps.ReadAt(ctx, offset, data)
	if err == nil && int(offset+n) == len(o.data) {
		err = io.EOF
	}
	return n, err
}

// TestHandleReadWriterReadsToEOF reads a file whose last read carries EOF.
func TestHandleReadWriterReadsToEOF(t *testing.T) {
	// Open a small file.
	ops := &fakeEOFOps{}
	ops.data = []byte("hello world")
	h, err := NewFSHandle(&fakeCursor{ops: ops})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()

	// Read in pieces until EOF, bounding the calls.
	rw := NewFSHandleReadWriter(t.Context(), h, func() time.Time { return time.Time{} })
	var got []byte
	buf := make([]byte, 4)
	for range 10 {
		n, err := rw.Read(buf)
		got = append(got, buf[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if string(got) != "hello world" {
		t.Fatalf("read %q", got)
	}

	// A refused seek leaves the position alone.
	if _, err := rw.Seek(-1, io.SeekStart); err == nil {
		t.Fatal("seek before the start succeeded")
	}
	if _, err := rw.Seek(0, 7); err == nil {
		t.Fatal("seek with an unknown whence succeeded")
	}
	if pos, err := rw.Seek(0, io.SeekCurrent); err != nil || pos != int64(len(got)) {
		t.Fatalf("position after refused seeks = %d, %v", pos, err)
	}
}

// TestReadFileReportsStatError checks that ReadFile does not read a file it
// cannot stat as empty.
func TestReadFileReportsStatError(t *testing.T) {
	// Open a handle whose context is already done.
	h, err := NewFSHandle(&fakeCursor{ops: &fakeFileOps{data: []byte("data")}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	// The failed stat must surface.
	if data, err := ReadFile(ctx, h); err == nil {
		t.Fatalf("read %q without an error", data)
	}
}
