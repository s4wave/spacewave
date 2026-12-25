package file

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	bucket_mock "github.com/s4wave/spacewave/db/bucket/mock"
)

// newRangeWriter opens a writer over an empty file in its own transaction.
func newRangeWriter(ctx context.Context, tb testing.TB) *Writer {
	tb.Helper()
	btx, bcs := block.NewTransaction(bucket_mock.NewMockBucket("writer-ranges", nil), nil, nil, nil)
	root := &File{}
	bcs.SetBlock(root, true)
	return NewWriter(NewHandle(ctx, bcs, root), btx, nil)
}

// writeRangeBlob stores data as a raw blob the file references.
func writeRangeBlob(ctx context.Context, tb testing.TB, w *Writer, data []byte) *block.BlockRef {
	tb.Helper()
	bcs := w.bcs.DetachTransaction()
	bcs.SetRefAtCursor(nil, true)
	if _, err := blob.BuildBlobWithBytes(ctx, data, bcs); err != nil {
		tb.Fatal(err)
	}
	ref, _, err := bcs.GetTransaction().Write(ctx, true)
	if err != nil {
		tb.Fatal(err)
	}
	return ref
}

// TestRandomRangeWrites checks that a file written at random offsets reads
// back what was last written to each byte, and keeps only ranges that a newer
// range does not cover, in order.
func TestRandomRangeWrites(t *testing.T) {
	// Write, reference and truncate at random against a plain byte slice.
	ctx := t.Context()
	for seed := range uint64(20) {
		rnd := rand.New(rand.NewPCG(seed, 0)) //nolint:gosec // a fixed sequence.
		w := newRangeWriter(ctx, t)
		var want []byte
		for step := range 120 {
			// Change the file and the model alike.
			off := rnd.IntN(60) * 512
			data := bytes.Repeat([]byte{byte(step + 1)}, 1+rnd.IntN(12*512))
			var truncated bool
			var err error
			switch op := rnd.IntN(10); {
			case op == 0:
				truncated = true
				want = resizeModel(want, off)
				err = w.Truncate(uint64(off)) //nolint:gosec // not negative.
			case op < 5:
				want = overlayModel(want, off, data)
				err = w.WriteBlob(uint64(off), uint64(len(data)), writeRangeBlob(ctx, t, w, data)) //nolint:gosec // not negative.
			default:
				want = overlayModel(want, off, data)
				err = w.WriteBytes(uint64(off), data) //nolint:gosec // not negative.
			}
			if err != nil {
				t.Fatalf("seed %d step %d: %v", seed, step, err)
			}

			// Read the file back through the same transaction.
			if _, err := w.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(w)
			if err != nil {
				t.Fatalf("seed %d step %d: read: %v", seed, step, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("seed %d step %d: file differs from what was written", seed, step)
			}

			// Require ordered ranges, none of them covered after a write.
			ranges := w.root.GetRanges()
			for i, rng := range ranges {
				if i != 0 && !ranges[i-1].LessThanRange(rng) {
					t.Fatalf("seed %d step %d: range %d is out of order", seed, step, i)
				}
				if !truncated && rangeCoveredByHigherNonce(ranges, i) {
					t.Fatalf("seed %d step %d: range %d is covered", seed, step, i)
				}
			}
		}
		_ = w.Close()
	}
}

// resizeModel returns data cut or extended with zeros to size bytes.
func resizeModel(data []byte, size int) []byte {
	if size <= len(data) {
		return data[:size]
	}
	return append(data, make([]byte, size-len(data))...)
}

// overlayModel returns data with patch written at off.
func overlayModel(data []byte, off int, patch []byte) []byte {
	if end := off + len(patch); end > len(data) {
		data = resizeModel(data, end)
	}
	copy(data[off:], patch)
	return data
}

// BenchmarkWriteRanges writes a file's ranges in ascending and in random order
// in one transaction, as a parallel download or a database file does.
func BenchmarkWriteRanges(b *testing.B) {
	for _, count := range []int{100, 1000, 4000} {
		for _, order := range []string{"ascending", "random"} {
			b.Run(order+"/"+strconv.Itoa(count), func(b *testing.B) {
				// Place each range apart from its neighbors, so none merge.
				const size = 8 << 10
				offsets := rand.New(rand.NewPCG(1, 2)).Perm(count) //nolint:gosec // a fixed order.
				if order == "ascending" {
					for i := range offsets {
						offsets[i] = i
					}
				}

				// Reference one blob from every range of a new file.
				b.ReportAllocs()
				for b.Loop() {
					w := newRangeWriter(b.Context(), b)
					ref := writeRangeBlob(b.Context(), b, w, make([]byte, size))
					for _, i := range offsets {
						if err := w.WriteBlob(uint64(i*2*size), size, ref); err != nil { //nolint:gosec // not negative.
							b.Fatal(err)
						}
					}
				}
			})
		}
	}
}
