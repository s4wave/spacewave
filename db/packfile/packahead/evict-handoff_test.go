package packahead

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// handoffLog opens a Log of packs of at most blocks values, closed when the
// test ends.
func handoffLog(t *testing.T, blocks int) *Log {
	t.Helper()
	l, err := Open(t.Context(), t.TempDir(), Options{MaxPackBlocks: blocks})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

// appendEach appends each block in its own batch.
func appendEach(t *testing.T, l *Log, blocks ...Block) {
	t.Helper()
	for _, b := range blocks {
		if err := l.Append(t.Context(), []Block{b}); err != nil {
			t.Fatal(err)
		}
	}
}

// mustGet reports whether the Log serves key with value.
func mustGet(t *testing.T, l *Log, b Block) bool {
	t.Helper()
	value, found, err := l.Get(b.Key)
	if err != nil {
		t.Fatal(err)
	}
	if found && !bytes.Equal(value, b.Value) {
		t.Fatalf("key %x served the wrong value", b.Key)
	}
	return found
}

// TestEvictToHandsOffLiveValues hands off a pack whose values GC removed
// before and after its upload, one a put revived before the upload and one a
// put stored again after it, in a later pack. Only the values the pack still
// serves are handed off, each while the pack serves it, with its read mark,
// and the pack is gone afterwards.
func TestEvictToHandsOffLiveValues(t *testing.T) {
	// Fill the first pack with five values. Remove b2 and b3 before the
	// upload, and revive b3 with a put, which keeps it in place.
	ctx := t.Context()
	l := handoffLog(t, 5)
	b := make([]Block, 6)
	for i := range b {
		b[i] = testBlock(t, i, 256)
	}
	appendEach(t, l, b[:5]...)
	l.Remove(b[2].Key)
	l.Remove(b[3].Key)
	appendEach(t, l, b[3], b[5])
	first := waitFinalized(t, l, 1)[0]

	// Upload it, which drops b2. Then remove b1 and b4, store b1 again in the
	// next pack, and read b0.
	l.MarkUploaded(first.Seq)
	l.Remove(b[1].Key)
	l.Remove(b[4].Key)
	appendEach(t, l, b[1])
	l.MarkRead([][]byte{b[0].Key})

	// Hand it off, checking the pack still serves each value handed.
	var handed []EvictedValue
	res, err := l.EvictTo(ctx, first.Seq, func(_ context.Context, values []EvictedValue) error {
		for _, v := range values {
			if !mustGet(t, l, v.Block) {
				t.Errorf("value %x handed off after the Log dropped it", v.Key)
			}
		}
		handed = append(handed, values...)
		return nil
	})
	if err != nil || res.HandoffErr != nil {
		t.Fatalf("evict: %v, hand-off: %v", err, res.HandoffErr)
	}

	// b0, read, and the revived b3 are handed off with their bytes. b2 and
	// b4 were removed, and b1 lives in the next pack.
	want := []EvictedValue{{Block: b[0], Read: true}, {Block: b[3]}}
	if !slices.EqualFunc(handed, want, func(a, b EvictedValue) bool {
		return bytes.Equal(a.Key, b.Key) && bytes.Equal(a.Value, b.Value) && a.Read == b.Read
	}) {
		var got []string
		for _, v := range handed {
			i := slices.IndexFunc(b, func(x Block) bool { return bytes.Equal(x.Key, v.Key) })
			got = append(got, fmt.Sprintf("b%d read=%v", i, v.Read))
		}
		t.Fatalf("handed off %v, want b0 read and b3", got)
	}
	if res.Handed != 2 || res.HandedBytes != 512 {
		t.Fatalf("result %+v, want 2 values of 512 bytes", res)
	}

	// The pack is gone, and the value stored again is still served.
	if mustGet(t, l, b[0]) || mustGet(t, l, b[3]) || mustGet(t, l, b[4]) {
		t.Fatal("the evicted pack still serves its values")
	}
	if !mustGet(t, l, b[1]) {
		t.Fatal("the value stored again in the next pack is lost")
	}
	if packs, _ := l.GetPacks(); slices.ContainsFunc(packs, func(p PackInfo) bool { return p.Seq == first.Seq }) {
		t.Fatal("the evicted pack is still listed")
	}
}

// TestEvictToHandoffFailure stops a hand-off by a failing Handoff after its
// first batch: the eviction still unlinks the pack, as Evict would, and
// counts only the batch taken.
func TestEvictToHandoffFailure(t *testing.T) {
	// Finalize a pack of eight values of 300 KiB, four to a hand-off batch.
	ctx := t.Context()
	l := handoffLog(t, 8)
	b := make([]Block, 9)
	for i := range b {
		b[i] = testBlock(t, i, 300<<10)
	}
	appendEach(t, l, b...)
	first := waitFinalized(t, l, 1)[0]
	l.MarkUploaded(first.Seq)

	// Refuse the second batch.
	errFull := errors.New("full")
	var calls int
	res, err := l.EvictTo(ctx, first.Seq, func(context.Context, []EvictedValue) error {
		if calls++; calls == 2 {
			return errFull
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(res.HandoffErr, errFull) || res.Handed != 4 || calls != 2 {
		t.Fatalf("result %+v after %d calls, want 4 handed and the refusal", res, calls)
	}
	if mustGet(t, l, b[0]) {
		t.Fatal("a failed hand-off kept the pack")
	}
}

// TestEvictToCanceled cancels a hand-off midway: the pack stays, serving
// every value, and the next eviction hands off all of them.
func TestEvictToCanceled(t *testing.T) {
	// Finalize and upload a pack of three values.
	l := handoffLog(t, 3)
	b := make([]Block, 4)
	for i := range b {
		b[i] = testBlock(t, i, 256)
	}
	appendEach(t, l, b...)
	first := waitFinalized(t, l, 1)[0]
	l.MarkUploaded(first.Seq)

	// Cancel inside the hand-off.
	ctx, cancel := context.WithCancel(t.Context())
	_, err := l.EvictTo(ctx, first.Seq, func(ctx context.Context, _ []EvictedValue) error {
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled eviction returned %v", err)
	}
	for _, v := range b[:3] {
		if !mustGet(t, l, v) {
			t.Fatal("a canceled eviction dropped a value")
		}
	}

	// Evict again: every value is handed off.
	res, err := l.EvictTo(t.Context(), first.Seq, func(context.Context, []EvictedValue) error { return nil })
	if err != nil || res.Handed != 3 {
		t.Fatalf("second eviction: %+v, %v; want 3 handed", res, err)
	}
}

// TestEvictToRefusesUnuploaded refuses to hand off a pack the Log has not
// marked uploaded, keeping the pack and handing off nothing.
func TestEvictToRefusesUnuploaded(t *testing.T) {
	l := handoffLog(t, 2)
	b := []Block{testBlock(t, 0, 256), testBlock(t, 1, 256), testBlock(t, 2, 256)}
	appendEach(t, l, b...)
	first := waitFinalized(t, l, 1)[0]
	var calls int
	_, err := l.EvictTo(t.Context(), first.Seq, func(context.Context, []EvictedValue) error {
		calls++
		return nil
	})
	if err == nil || calls != 0 {
		t.Fatalf("hand-off of an unuploaded pack: err %v after %d calls", err, calls)
	}
	if !mustGet(t, l, b[0]) || !mustGet(t, l, b[1]) {
		t.Fatal("a refused hand-off dropped the pack")
	}
}

// TestDrainHandoff drains with a keep of one byte: each uploaded pack is
// evicted through the Handoff the options return while it returns one, and
// the status counts what it took.
func TestDrainHandoff(t *testing.T) {
	// Finalize two packs of two values.
	ctx := t.Context()
	l := handoffLog(t, 2)
	for i := range 5 {
		appendEach(t, l, testBlock(t, i, 256))
	}
	waitFinalized(t, l, 2)

	// Drain, handing every value to took.
	var took int
	d := NewDrain(l, DrainOptions{KeepBytes: 1, Handoff: func() Handoff {
		return func(_ context.Context, values []EvictedValue) error {
			took += len(values)
			return nil
		}
	}})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- d.Run(runCtx, &countRemote{listed: map[string]bool{}}) }()
	deadline := time.After(10 * time.Second)
	for {
		st, changed := d.Status()
		if st.Pending == 0 && st.LocalBytes == 0 && st.Written >= 2 {
			if st.Handed < 4 || st.HandedBytes != st.Handed*256 || st.HandoffFailures != 0 {
				t.Fatalf("status %+v, want at least 4 values of 256 bytes handed off", st)
			}
			break
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("drain did not evict: %+v", st)
		}
	}
	cancel()
	<-done
	if took < 4 {
		t.Fatalf("the hand-off took %d values, want at least 4", took)
	}
}
