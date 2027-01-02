package blob

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// newFailingFixture opens a chunked blob of four 64 KiB chunks whose second
// chunk fails to read with err.
func newFailingFixture(t *testing.T, err error) *Reader {
	t.Helper()
	reader, store := newReadAheadFixture(t, t.Context(), 4, 64<<10)
	store.failIdx, store.failErr = 1, err
	for _, gate := range store.gates {
		close(gate)
	}
	return reader
}

// TestTruncateUnreadableChunk checks that shrinking a chunked blob to a raw one
// fails when a kept chunk does not read, instead of storing zeros for it.
func TestTruncateUnreadableChunk(t *testing.T) {
	for _, failErr := range []error{errors.New("store offline"), io.EOF} {
		t.Run(failErr.Error(), func(t *testing.T) {
			// Shrink the blob below the raw high-water mark, past the lost chunk.
			reader := newFailingFixture(t, failErr)
			defer reader.Close()
			err := reader.root.Truncate(t.Context(), reader.bcs, nil, 200<<10)

			// The blob keeps its chunks.
			if err == nil {
				t.Fatalf("truncate = <nil> with %d zeros in place of a chunk", bytes.Count(reader.root.GetRawData(), []byte{0}))
			}
			if got := len(reader.root.GetChunkIndex().GetChunks()); got != 4 {
				t.Fatalf("blob keeps %d chunks, want 4", got)
			}
		})
	}
}

// TestReaderFetchEOFIsNotZeros checks that a store which fails a chunk read
// with io.EOF, as a closed connection does, does not read as a zero tail.
func TestReaderFetchEOFIsNotZeros(t *testing.T) {
	reader := newFailingFixture(t, io.EOF)
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("read %d bytes, %d of them zeros, %v; want %v", len(data), bytes.Count(data, []byte{0}), err, io.ErrUnexpectedEOF)
	}
}

// TestShortInput checks that input which ends before its declared length is an
// error in the chunked representation, as it is in the raw one.
func TestShortInput(t *testing.T) {
	// Declare more bytes than the reader holds, above the raw high-water mark.
	const declared, held = 2 * DefChunkingMaxSize, DefChunkingMaxSize
	short := func() io.Reader { return bytes.NewReader(bytes.Repeat([]byte{7}, held)) }
	newCursor := func() *block.Cursor {
		_, bcs := block.NewTransaction(block_mock.NewMockStore(0), nil, nil, nil)
		return bcs
	}

	// Build a new blob.
	if b, err := BuildBlob(t.Context(), declared, short(), newCursor(), nil); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("build = %d bytes, %v; want %v", b.GetTotalSize(), err, io.ErrUnexpectedEOF)
	}

	// Append to a raw blob and to a chunked one.
	for _, size := range []int{1 << 10, 2 * DefChunkingMaxSize} {
		bcs := newCursor()
		b, err := BuildBlobWithBytes(t.Context(), bytes.Repeat([]byte{9}, size), bcs)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.AppendData(t.Context(), declared, short(), bcs, nil); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("append to %d bytes = %d bytes, %v; want %v", size, b.GetTotalSize(), err, io.ErrUnexpectedEOF)
		}
	}
}

// scopeContext counts the contexts derived from it that are not released.
type scopeContext struct {
	context.Context
	// done makes the context cancelable without a parent the context package
	// knows, so it calls AfterFunc for each derived context.
	done chan struct{}
	// open counts the derived contexts.
	open int
}

// Done returns the context's own channel.
func (c *scopeContext) Done() <-chan struct{} { return c.done }

// AfterFunc counts a derived context until it stops watching.
func (c *scopeContext) AfterFunc(func()) func() bool {
	c.open++
	return func() bool { c.open--; return true }
}

// TestCompareBlobsReleasesReaders checks that a comparison releases both
// readers, whose contexts otherwise stay with the caller's until it ends.
func TestCompareBlobsReleasesReaders(t *testing.T) {
	// Compare two blobs of one size whose chunks differ.
	ctx := &scopeContext{Context: t.Context(), done: make(chan struct{})}
	var cursors [2]*block.Cursor
	for i := range cursors {
		_, cursors[i] = block.NewTransaction(block_mock.NewMockStore(0), nil, nil, nil)
		if _, err := BuildBlobWithBytes(t.Context(), bytes.Repeat([]byte{byte(i)}, 2*DefChunkingMaxSize), cursors[i]); err != nil {
			t.Fatal(err)
		}
	}
	if same, err := CompareBlobs(ctx, cursors[0], cursors[1]); err != nil || same {
		t.Fatalf("compare = %v, %v; want different blobs", same, err)
	}

	// Both readers are closed.
	if ctx.open != 0 {
		t.Fatalf("comparison left %d reader contexts open", ctx.open)
	}
}
