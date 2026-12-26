package packahead

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/pkg/errors"
)

// openCarryLog opens a Log of copies holding blocks in one finalized pack, each
// with its read bit set, and returns the pack's sequence number.
func openCarryLog(t *testing.T, blocks []Block) (*Log, uint64) {
	// Open the Log and write the blocks.
	t.Helper()
	l, err := Open(t.Context(), t.TempDir(), Options{Copies: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	if err := l.Append(t.Context(), blocks); err != nil {
		t.Fatal(err)
	}
	for _, b := range blocks {
		if _, found, err := l.Get(b.Key); err != nil || !found {
			t.Fatalf("get: found %v, err %v", found, err)
		}
	}

	return l, finalizeOpen(t, l)
}

// finalizeOpen rotates the open pack, waits until it is final and returns its
// sequence number.
func finalizeOpen(t testing.TB, l *Log) uint64 {
	t.Helper()
	// Rotate the pack and wait until it is final.
	release, err := l.writeMtx.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	seq := l.open.seq
	err = l.rotate()
	release()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := l.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		p := l.packs[seq]
		return p != nil && p.state == packFinal, nil
	}); err != nil {
		t.Fatal(err)
	}
	return seq
}

// TestReadFollowsCarry reads one value without pause while evictions carry it
// from pack to pack. A read that looked it up in a pack that was then evicted
// finds the carried copy, so no read misses it.
func TestReadFollowsCarry(t *testing.T) {
	// Read the value until the evictions end.
	b := testBlock(t, 1, 3000)
	l, seq := openCarryLog(t, []Block{b})
	stop, missed := make(chan struct{}), make(chan error, 1)
	go func() {
		defer close(missed)
		for {
			select {
			case <-stop:
				return
			default:
			}
			value, found, err := l.Get(b.Key)
			if err != nil || !found || !bytes.Equal(value, b.Value) {
				missed <- errors.Errorf("found %v, err %v", found, err)
				return
			}
		}
	}()

	// Carry it through many packs. Each carry clears its read bit, so set it.
	for range 200 {
		if _, err := l.EvictCarry(t.Context(), seq, 1<<20); err != nil {
			t.Fatal(err)
		}
		l.MarkRead([][]byte{b.Key})
		seq = finalizeOpen(t, l)
	}
	close(stop)
	if err := <-missed; err != nil {
		t.Fatalf("a read missed the carried value: %v", err)
	}
}

// TestCarryKeepsRemoval removes a value after a carry chose it. The carry does
// not write it back.
func TestCarryKeepsRemoval(t *testing.T) {
	// Choose both values, then remove one.
	blocks := []Block{testBlock(t, 1, 3000), testBlock(t, 2, 3000)}
	l, seq := openCarryLog(t, blocks)
	p := l.packs[seq]
	l.Remove(blocks[0].Key)

	// Write both, as the carry does with the values it chose.
	if _, _, err := l.write(t.Context(), blocks, p); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := l.Get(blocks[0].Key); found {
		t.Error("the carry brought a removed value back")
	}
	if _, found, _ := l.Get(blocks[1].Key); !found {
		t.Error("the carry lost a value that was not removed")
	}
}

// TestCloseDuringCarry closes the Log while an eviction is claimed and still
// has to write its values. The write fails and Close returns.
func TestCloseDuringCarry(t *testing.T) {
	// Claim the eviction.
	b := testBlock(t, 1, 3000)
	l, seq := openCarryLog(t, []Block{b})
	p, _, release, err := l.evicting(t.Context(), seq)
	if err != nil || p == nil {
		t.Fatalf("claim: pack %v, err %v", p, err)
	}

	// Close the Log, and write once it refuses new work.
	closed := make(chan struct{})
	go func() {
		l.Close()
		close(closed)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := l.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		return l.closed && l.maintDone, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.write(ctx, []Block{b}, p); err != ErrClosed {
		t.Fatalf("write during close: %v, want ErrClosed", err)
	}
	release()

	// Close ends after the eviction does.
	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("close never returned")
	}
}
