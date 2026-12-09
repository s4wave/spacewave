package volume_controller

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/volume"
	common_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/sirupsen/logrus"
)

// yieldTestVolume wraps a test volume with controllable Collect, ProveFront,
// and WritersWaiting hooks for testing runGCSweep foreground backoff.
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

// TestRunGCSweepYieldsWhenWritersWaiting checks that runGCSweep skips the
// ProveFront burst and backs off by gcYieldPause when a foreground writer waits.
func TestRunGCSweepYieldsWhenWritersWaiting(t *testing.T) {
	// Configure short deterministic pauses and restore defaults on cleanup.
	prevYield, prevCont := gcYieldPause, gcContinuePause
	gcYieldPause = 40 * time.Millisecond
	gcContinuePause = 5 * time.Millisecond
	t.Cleanup(func() {
		gcYieldPause = prevYield
		gcContinuePause = prevCont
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

	// Start runGCSweep with an interval longer than gcYieldPause.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &Controller{
		le:     logrus.NewEntry(logrus.New()),
		config: &Config{GcIntervalDur: "200ms"},
		volume: ccontainer.NewCContainer[*volumeCtxPair](nil),
	}
	c.volume.SetValue(&volumeCtxPair{vol: vol, ctx: ctx})
	done := make(chan error, 1)
	go func() { done <- c.runGCSweep(ctx) }()

	// Wait for two Collect passes and verify the backoff gap and zero proves.
	t1 := <-vol.collectAt
	t2 := <-vol.collectAt
	cancel()
	<-done
	if got := t2.Sub(t1); got < gcYieldPause-10*time.Millisecond {
		t.Fatalf("gap between passes while writer waited = %v, want >= %v", got, gcYieldPause)
	}
	if got := vol.proves.Load(); got != 0 {
		t.Fatalf("ProveFront called %d times while writer waited, want 0", got)
	}
}

// delegatingVolume is a volume that views storage collected elsewhere.
type delegatingVolume struct {
	*common_kvtx.Volume
}

// DelegatesGC marks the volume as a view of collected storage.
func (delegatingVolume) DelegatesGC() {}

// TestRunGCSweepSkipsDelegatingVolume checks a controller whose volume views
// storage collected elsewhere returns without collecting.
func TestRunGCSweepSkipsDelegatingVolume(t *testing.T) {
	// The sweep ends at once instead of collecting on its short interval.
	ctx := t.Context()
	c := newTestController(delegatingVolume{newTestVolume(t)}, ctx)
	if err := c.runGCSweep(ctx); err != nil {
		t.Fatalf("runGCSweep error = %v, want nil", err)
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

// newTestController returns a controller collecting vol every millisecond.
func newTestController(vol volume.Volume, ctx context.Context) *Controller {
	c := &Controller{
		le:     logrus.NewEntry(logrus.New()),
		config: &Config{GcIntervalDur: "1ms"},
		volume: ccontainer.NewCContainer[*volumeCtxPair](nil),
	}
	c.volume.SetValue(&volumeCtxPair{vol: vol, ctx: ctx})
	return c
}
