package volume_collect

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	block_gc "github.com/s4wave/spacewave/db/block/gc"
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
