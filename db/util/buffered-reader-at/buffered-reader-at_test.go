package buffered_reader_at

import (
	"bytes"
	"errors"
	"io"
	"sync"
	"testing"
)

// shiftedReader is a SliceReaderAt whose SliceReadAt returns a range
// starting before the requested offset, exercising the offset-shift path.
type shiftedReader struct {
	data []byte
}

// SliceReadAt returns the full buffer starting at offset 0.
func (r *shiftedReader) SliceReadAt(offset, length int64) (int64, []byte, error) {
	return 0, r.data, nil
}

// ReadAt reads from the backing data.
func (r *shiftedReader) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(r.data)) {
		return 0, io.EOF
	}
	n := copy(p, r.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// TestConcurrentReadAt exercises concurrent ReadAt calls across shifted
// slice reads and plain ReaderAt paths.
func TestConcurrentReadAt(t *testing.T) {
	// Build deterministic data for overlapping reads from a shifted source.
	data := make([]byte, 64<<10)
	for i := range data {
		data[i] = byte(i)
	}
	br := NewBufferedReaderAt(&shiftedReader{data: data}, 4096)

	// Read every data range concurrently and verify the returned bytes.
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Add(1)
		go func(w int) {
			// Verify each buffered range while retaining worker completion tracking.
			defer wg.Done()
			buf := make([]byte, 512)
			for off := int64(0); off+int64(len(buf)) <= int64(len(data)); off += 512 {
				n, err := br.ReadAt(buf, off)
				if err != nil && err != io.EOF {
					t.Errorf("ReadAt(%d): %v", off, err)
					return
				}
				for i := range n {
					if buf[i] != byte(int(off)+i) {
						t.Errorf("data mismatch at %d: %d != %d", int(off)+i, buf[i], byte(int(off)+i))
						return
					}
				}
			}
		}(w)
	}

	// Require every concurrent reader to complete before ending the test.
	wg.Wait()
}

type retryReader struct{ attempts int }

func (r *retryReader) ReadAt(p []byte, off int64) (int, error) {
	r.attempts++
	if r.attempts == 1 {
		return 0, errors.New("temporary network error")
	}
	for idx := range p {
		p[idx] = byte(off + int64(idx))
	}
	return len(p), nil
}

func TestReadAtRetriesFailedRange(t *testing.T) {
	// Create a buffered source that fails its first range read.
	source := &retryReader{}
	reader := NewBufferedReaderAt(source, 16)
	buf := make([]byte, 4)

	// Require the first source failure to reach the buffered reader caller.
	if _, err := reader.ReadAt(buf, 3); err == nil {
		t.Fatal("expected first read to fail")
	}

	// Verify the next read reloads the failed range and returns its bytes.
	if n, err := reader.ReadAt(buf, 3); err != nil || n != len(buf) {
		t.Fatalf("retry: n=%d err=%v", n, err)
	}
	if source.attempts != 2 {
		t.Fatalf("attempts=%d, want 2", source.attempts)
	}
	for idx, value := range buf {
		if value != byte(idx+3) {
			t.Fatalf("unexpected range: %v", buf)
		}
	}
}

// growingReader is a source that answers a read with only the bytes it has so
// far, without reporting its end.
type growingReader struct {
	// data is the whole content.
	data []byte
	// limit is how much of a read it answers.
	limit int
}

// ReadAt reads at most limit bytes.
func (r *growingReader) ReadAt(p []byte, off int64) (int, error) {
	// Report the end only past it.
	if off >= int64(len(r.data)) {
		return 0, io.EOF
	}
	return copy(p[:min(len(p), r.limit)], r.data[off:]), nil
}

// TestReadAtEndsWithSource checks reads that cross or start past the end of the
// source, before and after its last page is cached.
func TestReadAtEndsWithSource(t *testing.T) {
	// Serve ten bytes in pages of four.
	reader := NewBufferedReaderAt(bytes.NewReader([]byte("0123456789")), 4)
	for range 2 {
		for _, tc := range []struct {
			off  int64
			size int
			want string
			err  error
		}{
			{0, 4, "0123", nil},
			{6, 4, "6789", nil},
			{6, 8, "6789", io.EOF},
			{9, 2, "9", io.EOF},
			{10, 1, "", io.EOF},
			{400, 1, "", io.EOF},
		} {
			buf := make([]byte, tc.size)
			n, err := reader.ReadAt(buf, tc.off)
			if string(buf[:n]) != tc.want || err != tc.err {
				t.Fatalf("read %d at %d = %q, %v, want %q, %v", tc.size, tc.off, buf[:n], err, tc.want, tc.err)
			}
		}
	}

	// Refuse an offset before the start.
	if _, err := reader.ReadAt(make([]byte, 1), -1); err == nil || err == io.EOF {
		t.Fatalf("read at -1 = %v", err)
	}
}

// TestReadAtContinuesShortRange checks that a source which answers a page only
// in part is asked for the rest.
func TestReadAtContinuesShortRange(t *testing.T) {
	// Read everything from a source that returns three bytes at a time.
	data := []byte("the quick brown fox jumps over the lazy dog")
	reader := NewBufferedReaderAt(&growingReader{data: data, limit: 3}, 16)
	for range 2 {
		buf := make([]byte, len(data))
		if n, err := reader.ReadAt(buf, 0); err != nil || !bytes.Equal(buf[:n], data) {
			t.Fatalf("read = %q, %v", buf[:n], err)
		}
	}
}
