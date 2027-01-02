package fibheap_test

import (
	"math"
	"strconv"
	"testing"

	fibheap "github.com/s4wave/spacewave/db/kvtx/fibheap"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// newInmemHeap returns a heap on a new store that refuses writes in its read
// transactions.
func newInmemHeap(tb testing.TB) *fibheap.FibbonaciHeap {
	tb.Helper()
	heap, err := fibheap.NewFibbonaciHeap(store_kvtx_inmem.NewStore())
	if err != nil {
		tb.Fatal(err)
	}
	return heap
}

// TestUnwrittenHeapReads checks that a heap with no stored state reads as
// empty.
func TestUnwrittenHeapReads(t *testing.T) {
	// Read each property of the heap before its first write.
	ctx := t.Context()
	heap := newInmemHeap(t)
	if empty, err := heap.IsEmpty(ctx); err != nil || !empty {
		t.Fatalf("IsEmpty = %v, %v", empty, err)
	}
	if size, err := heap.Size(ctx); err != nil || size != 0 {
		t.Fatalf("Size = %d, %v", size, err)
	}
	if _, found, err := heap.Lookup(ctx, []byte("a")); err != nil || found {
		t.Fatalf("Lookup = %v, %v", found, err)
	}
	if key, _, err := heap.Min(ctx); err != nil || len(key) != 0 {
		t.Fatalf("Min = %q, %v", key, err)
	}
}

// TestDeleteBesideLowestPriority checks that deleting a key removes it, and not
// the heap's minimum, when the minimum has the lowest priority there is.
func TestDeleteBesideLowestPriority(t *testing.T) {
	// Queue a key at the lowest priority and one to delete.
	ctx := t.Context()
	heap := newInmemHeap(t)
	for key, priority := range map[string]float64{"lowest": math.Inf(-1), "deleted": 1} {
		if err := heap.Enqueue(ctx, []byte(key), priority); err != nil {
			t.Fatal(err)
		}
	}
	if err := heap.Delete(ctx, []byte("deleted")); err != nil {
		t.Fatal(err)
	}

	// Only the other key remains.
	for key, want := range map[string]bool{"lowest": true, "deleted": false} {
		if _, found, err := heap.Lookup(ctx, []byte(key)); err != nil || found != want {
			t.Fatalf("Lookup(%s) = %v, %v, want %v", key, found, err, want)
		}
	}
}

// BenchmarkDequeueMin dequeues and requeues the minimum of a heap of n keys.
// The bytes allocated must not grow with n.
func BenchmarkDequeueMin(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			// Fill the heap, and dequeue once to merge its trees.
			ctx := b.Context()
			heap := newInmemHeap(b)
			for i := range n {
				if err := heap.Enqueue(ctx, strconv.AppendInt(nil, int64(i), 10), float64(i)); err != nil {
					b.Fatal(err)
				}
			}
			if _, _, err := heap.DequeueMin(ctx); err != nil {
				b.Fatal(err)
			}

			// Dequeue the minimum and queue it again at the end.
			b.ReportAllocs()
			for i := n; b.Loop(); i++ {
				key, _, err := heap.DequeueMin(ctx)
				if err != nil {
					b.Fatal(err)
				}
				if err := heap.Enqueue(ctx, key, float64(i)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
