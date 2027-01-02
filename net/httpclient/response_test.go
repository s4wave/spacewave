package httpclient

import (
	"io"
	"net/http"
	"testing"
)

// countingBody is a zero-filled response body of limited size.
type countingBody struct {
	// left is the number of unread bytes.
	left int
	// read is the number of bytes read.
	read int
	// closed is set by Close.
	closed bool
}

// Read returns the next zero bytes.
func (b *countingBody) Read(p []byte) (int, error) {
	if b.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), b.left)
	b.left -= n
	b.read += n
	return n, nil
}

// Close records the call.
func (b *countingBody) Close() error {
	b.closed = true
	return nil
}

// TestDrainIsBounded checks that a small rest of a body is read, which keeps
// its connection, and that a large one is abandoned.
func TestDrainIsBounded(t *testing.T) {
	for _, size := range []int{1000, 64 << 20} {
		body := &countingBody{left: size}
		DrainAndCloseResponseBody(&http.Response{Body: body})
		if !body.closed {
			t.Errorf("a %d byte body was not closed", size)
		}
		if size == 1000 && body.read != size {
			t.Errorf("read %d of a %d byte body, want all", body.read, size)
		}
		if size > 1<<20 && body.read > 1<<20 {
			t.Errorf("read %d of a %d byte body to close it", body.read, size)
		}
	}
}
