package provider_spacewave

import (
	"encoding/binary"
	"strconv"
	"testing"
	"time"

	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	"github.com/s4wave/spacewave/net/hash"
)

// newBenchMarks returns the marks of n distinct blocks.
func newBenchMarks(tb testing.TB, n int) []block_store_writeback.Mark {
	tb.Helper()
	marks := make([]block_store_writeback.Mark, n)
	for i := range marks {
		h, err := hash.Sum(hash.HashType_HashType_BLAKE3, binary.BigEndian.AppendUint64(nil, uint64(i)))
		if err != nil {
			tb.Fatal(err)
		}
		marks[i] = block_store_writeback.Mark{Hash: h, Size: 4096}
	}
	return marks
}

// BenchmarkMarkPendingUploads queues the blocks of one cache write in the
// transaction that stores them.
func BenchmarkMarkPendingUploads(b *testing.B) {
	for _, blocks := range []int{1, 64, 1024} {
		b.Run("blocks="+strconv.Itoa(blocks), func(b *testing.B) {
			// Queue the same blocks in a new transaction each time.
			marks := newBenchMarks(b, blocks)
			store := newSyncTestKvStore()
			b.ReportAllocs()
			for b.Loop() {
				tx, err := store.NewTransaction(b.Context(), true)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := markPendingUploads(b.Context(), tx, marks); err != nil {
					b.Fatal(err)
				}
				tx.Discard()
			}
		})
	}
}

// BenchmarkProjectMarked projects one cache write onto a store that holds no
// corrupt block, under the lock its status readers share.
func BenchmarkProjectMarked(b *testing.B) {
	for _, blocks := range []int{1, 64, 1024} {
		b.Run("blocks="+strconv.Itoa(blocks), func(b *testing.B) {
			// Project the same committed summary each time.
			marks := newBenchMarks(b, blocks)
			s := &syncController{}
			state := &PendingUploadState{Count: uint64(blocks), SizeBytes: 4096, PendingSinceNanos: time.Now().UnixNano()}
			b.ReportAllocs()
			for b.Loop() {
				s.projectMarked(state, marks)
			}
		})
	}
}
