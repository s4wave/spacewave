//go:build !js

package device

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"
)

// barrierDevice is a Device whose Read blocks until want reads are inside it
// at once, so a Handle that serializes its reads can never release them.
type barrierDevice struct {
	Device
	// want is the number of reads that must be in Read together.
	want int
	// mtx guards entered.
	mtx sync.Mutex
	// entered counts the reads that reached Read.
	entered int
	// all closes when want reads have reached Read.
	all chan struct{}
}

// newBarrierDevice returns a barrierDevice over a Memory holding data in the
// file "f".
func newBarrierDevice(t *testing.T, want int, data []byte) *barrierDevice {
	// Fill the backing memory device with the file the readers read.
	t.Helper()
	mem := NewMemory()
	if err := mem.Write(t.Context(), []Write{{Name: "f", Data: data}}, true); err != nil {
		t.Fatal(err)
	}
	return &barrierDevice{Device: mem, want: want, all: make(chan struct{})}
}

// Read waits for want concurrent reads, then reads.
func (d *barrierDevice) Read(ctx context.Context, reads []Read) error {
	// Count this read in and open the barrier for the last one to arrive.
	d.mtx.Lock()
	d.entered++
	if d.entered == d.want {
		close(d.all)
	}
	d.mtx.Unlock()

	// Wait for the other reads, failing instead of hanging.
	select {
	case <-d.all:
	case <-time.After(10 * time.Second):
		return context.DeadlineExceeded
	case <-ctx.Done():
		return ctx.Err()
	}
	return d.Device.Read(ctx, reads)
}

// TestHandleConcurrentReadsOverlap checks that two ReadAt calls on one Handle
// are inside Device.Read at the same time. Under an exclusive lock the second
// read never starts, so the first waits out the barrier and fails.
func TestHandleConcurrentReadsOverlap(t *testing.T) {
	// Open a handle on a file whose device blocks until both reads enter.
	data := []byte("0123456789abcdef")
	dev := newBarrierDevice(t, 2, data)
	h, err := OpenHandle(t.Context(), dev, "f")
	if err != nil {
		t.Fatal(err)
	}

	// Read two ranges at once.
	var wg sync.WaitGroup
	got := make([][]byte, 2)
	errs := make([]error, 2)
	for i := range got {
		wg.Go(func() {
			got[i] = make([]byte, 8)
			_, errs[i] = h.ReadAt(got[i], int64(i)*8)
		})
	}
	wg.Wait()

	// Both reads succeeded with their own range.
	for i := range got {
		if errs[i] != nil {
			t.Fatalf("read %d: %v", i, errs[i])
		}
		if want := data[i*8 : i*8+8]; !bytes.Equal(got[i], want) {
			t.Fatalf("read %d = %q; want %q", i, got[i], want)
		}
	}
}

// TestHandleConcurrentMixed runs readers against writers, syncs and truncates
// on one Handle under the race detector. Each writer owns a block and fills it
// with one byte value, and each reader checks that every block it sees is
// uniform, so a torn read or a lost pending write fails the test.
func TestHandleConcurrentMixed(t *testing.T) {
	// Open a handle on a file of blocks, all zero.
	const (
		blocks    = 8
		blockSize = 64
		rounds    = 200
	)
	ctx := t.Context()
	mem := NewMemory()
	if err := mem.Write(ctx, []Write{{Name: "f", Data: make([]byte, blocks*blockSize)}}, true); err != nil {
		t.Fatal(err)
	}
	h, err := OpenHandle(ctx, mem, "f")
	if err != nil {
		t.Fatal(err)
	}

	// Write each block with a growing value, syncing as it goes.
	var wg sync.WaitGroup
	for b := range blocks {
		wg.Go(func() {
			for r := 1; r <= rounds; r++ {
				buf := bytes.Repeat([]byte{byte(r)}, blockSize)
				if _, err := h.WriteAt(buf, int64(b*blockSize)); err != nil {
					t.Error(err)
					return
				}
				if r%16 == 0 {
					if err := h.Sync(); err != nil {
						t.Error(err)
						return
					}
				}
				// A write the caller saw succeed is visible to its own read.
				back := make([]byte, blockSize)
				if _, err := h.ReadAt(back, int64(b*blockSize)); err != nil {
					t.Error(err)
					return
				}
				if !bytes.Equal(back, buf) {
					t.Errorf("block %d round %d read back %v", b, r, back[:4])
					return
				}
			}
		})
	}

	// Truncate to the same length while the others run, which resizes the
	// file without changing a byte, and issue pending writes.
	wg.Go(func() {
		for range rounds / 4 {
			if err := h.Truncate(int64(blocks * blockSize)); err != nil {
				t.Error(err)
				return
			}
			if err := h.Issue(); err != nil {
				t.Error(err)
				return
			}
		}
	})

	// Read every block repeatedly and require each to be uniform.
	for range 4 {
		wg.Go(func() {
			buf := make([]byte, blocks*blockSize)
			for range rounds {
				if _, err := h.ReadAt(buf, 0); err != nil {
					t.Error(err)
					return
				}
				for b := range blocks {
					block := buf[b*blockSize : (b+1)*blockSize]
					if !bytes.Equal(block, bytes.Repeat(block[:1], blockSize)) {
						t.Errorf("block %d is torn: %v", b, block[:8])
						return
					}
				}
				if size, err := h.Size(); err != nil || size != blocks*blockSize {
					t.Errorf("Size = %d, %v", size, err)
					return
				}
			}
		})
	}
	wg.Wait()

	// After the final sync the device holds each block's last value.
	if err := h.Sync(); err != nil {
		t.Fatal(err)
	}
	final := make([]byte, blocks*blockSize)
	if _, err := h.ReadAt(final, 0); err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte{byte(rounds)}, blocks*blockSize)
	if !bytes.Equal(final, want) {
		t.Fatal("the final image lost a write")
	}
}
