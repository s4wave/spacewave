package volume_collect

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/block/refscan"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	common_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/sirupsen/logrus"
)

// yieldTestVolume wraps a test volume with controllable Collect, ProveFront,
// and WritersWaiting hooks for testing Run's foreground backoff.
type yieldTestVolume struct {
	*common_kvtx.Volume
	waiting   atomic.Bool
	collects  atomic.Int32
	proves    atomic.Int32
	maintains atomic.Int32
	collectAt chan time.Time
	onCollect func(n int32) block_gc.CollectResult
	onProve   func(n int32) block_gc.FrontProof
}

// KeepCollecting implements volume.Collector.
func (*yieldTestVolume) KeepCollecting() func() { return func() {} }

// Collect records each pass timestamp and delegates to onCollect.
func (v *yieldTestVolume) Collect(context.Context) (block_gc.CollectResult, error) {
	n := v.collects.Add(1)
	select {
	case v.collectAt <- time.Now():
	default:
	}
	if v.onCollect != nil {
		return v.onCollect(n), nil
	}
	return block_gc.CollectResult{}, nil
}

// ProveFront records each front-proof call and delegates to onProve.
func (v *yieldTestVolume) ProveFront(context.Context) (block_gc.FrontProof, error) {
	n := v.proves.Add(1)
	if v.onProve != nil {
		return v.onProve(n), nil
	}
	return block_gc.FrontProof{}, nil
}

// Maintenance records that Run asked the storage to reclaim space.
func (v *yieldTestVolume) Maintenance(context.Context) error {
	v.maintains.Add(1)
	return nil
}

// WritersWaiting reports the injected foreground-writer state.
func (v *yieldTestVolume) WritersWaiting() bool {
	return v.waiting.Load()
}

// TestRunYieldsWhenWritersWaiting checks that Run skips the ProveFront burst
// and backs off by yieldPause when a foreground writer waits.
func TestRunYieldsWhenWritersWaiting(t *testing.T) {
	// Configure short deterministic pauses and restore defaults on cleanup.
	prevYield, prevCont := yieldPause, continuePause
	yieldPause = 40 * time.Millisecond
	continuePause = 5 * time.Millisecond
	t.Cleanup(func() {
		yieldPause = prevYield
		continuePause = prevCont
	})

	// Prepare a volume with a waiting foreground writer and more GC work left.
	vol := &yieldTestVolume{
		Volume:    newTestVolume(t),
		collectAt: make(chan time.Time, 8),
		onCollect: func(int32) block_gc.CollectResult {
			return block_gc.CollectResult{More: true, FrontScanned: 1}
		},
		onProve: func(int32) block_gc.FrontProof {
			return block_gc.FrontProof{Proved: 1, Next: []byte("next")}
		},
	}
	vol.waiting.Store(true)

	// Run with an interval longer than yieldPause.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, logrus.NewEntry(logrus.New()), vol, 200*time.Millisecond) }()

	// Wait for two Collect passes and verify the backoff gap and zero proves.
	t1 := <-vol.collectAt
	t2 := <-vol.collectAt
	cancel()
	<-done
	if got := t2.Sub(t1); got < yieldPause-10*time.Millisecond {
		t.Fatalf("gap between passes while writer waited = %v, want >= %v", got, yieldPause)
	}
	if got := vol.proves.Load(); got != 0 {
		t.Fatalf("ProveFront called %d times while writer waited, want 0", got)
	}
}

// TestRunMaintainsAfterSweep checks that Run lets the storage reclaim space
// after a pass that deleted blocks only by its sweep, and not after one that
// deleted none.
func TestRunMaintainsAfterSweep(t *testing.T) {
	// Sweep on the first pass alone, and stop at the third.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	vol := &yieldTestVolume{Volume: newTestVolume(t)}
	vol.onCollect = func(n int32) block_gc.CollectResult {
		switch n {
		case 1:
			return block_gc.CollectResult{Swept: 1}
		case 3:
			cancel()
		}
		return block_gc.CollectResult{}
	}

	// Only the sweep's pass asks for maintenance.
	_ = Run(ctx, logrus.NewEntry(logrus.New()), vol, time.Millisecond)
	if passes, got := vol.collects.Load(), vol.maintains.Load(); passes < 3 || got != 1 {
		t.Fatalf("maintained %d times in %d passes, want once", got, passes)
	}
}

// TestRunResumesAfterFlip checks that a flip cannot strand a pending walker,
// even when a writer delays its final call.
func TestRunResumesAfterFlip(t *testing.T) {
	// Configure short deterministic pauses and restore defaults on cleanup.
	prevYield, prevCont := yieldPause, continuePause
	yieldPause = 10 * time.Millisecond
	continuePause = 2 * time.Millisecond
	prevProve := refscan.SetFrontProve(true)
	t.Cleanup(func() {
		yieldPause = prevYield
		continuePause = prevCont
		refscan.SetFrontProve(prevProve)
	})

	// The first proof drains the front but leaves its walk open.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	vol := &yieldTestVolume{Volume: newTestVolume(t)}
	vol.onProve = func(n int32) block_gc.FrontProof {
		if n == 1 {
			vol.waiting.Store(true)
			return block_gc.FrontProof{Proved: 1, Next: []byte{1}}
		}
		if vol.collects.Load() != 3 {
			t.Errorf("resumed at pass %d, want 3", vol.collects.Load())
		}
		return block_gc.FrontProof{}
	}

	// Pass two flips while the writer waits. No subsequent pass scans the
	// front. Pass four must not reopen the completed proof.
	vol.onCollect = func(n int32) block_gc.CollectResult {
		switch n {
		case 1:
			return block_gc.CollectResult{FlipHold: block_gc.FlipHoldFront}
		case 2:
			return block_gc.CollectResult{Flipped: true}
		case 3:
			vol.waiting.Store(false)
		case 5:
			cancel()
		}
		return block_gc.CollectResult{}
	}
	_ = Run(ctx, logrus.NewEntry(logrus.New()), vol, 5*time.Millisecond)
	if vol.collects.Load() < 5 || vol.proves.Load() != 2 {
		t.Fatalf("passes=%d proofs=%d, want at least five passes and two proofs", vol.collects.Load(), vol.proves.Load())
	}
}

// newTestVolume opens an in-memory volume closed when the test ends.
func newTestVolume(t *testing.T) *common_kvtx.Volume {
	// Open the volume on a fresh in-memory store.
	t.Helper()
	vol, err := common_kvtx.NewVolume(t.Context(), "test-volume", store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), nil, false, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vol.Close() })
	return vol
}
