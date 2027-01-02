package plugin_host_scheduler

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/bus/inmem"
	"github.com/aperturerobotics/controllerbus/directive"
	directive_controller "github.com/aperturerobotics/controllerbus/directive/controller"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	"github.com/s4wave/spacewave/db/world/testbed"
	"github.com/sirupsen/logrus"
)

type failFirstAddDirectiveBus struct {
	bus.Bus
	calls atomic.Int32
}

func (b *failFirstAddDirectiveBus) AddDirective(
	ctx context.Context,
	dir directive.Directive,
	cb directive.ReferenceHandler,
) (directive.Instance, directive.Reference, error) {
	if b.calls.Add(1) == 1 {
		return nil, nil, errors.New("transient bus error")
	}
	return b.Bus.AddDirective(ctx, dir, cb)
}

type trackingRef struct {
	directive.Reference
	onRelease func()
}

func (r *trackingRef) Release() {
	r.onRelease()
	r.Reference.Release()
}

type trackingAddDirectiveBus struct {
	bus.Bus
	activeRefs atomic.Int32
}

func (b *trackingAddDirectiveBus) AddDirective(
	ctx context.Context,
	dir directive.Directive,
	cb directive.ReferenceHandler,
) (directive.Instance, directive.Reference, error) {
	di, ref, err := b.Bus.AddDirective(ctx, dir, cb)
	if err != nil || ref == nil {
		return di, ref, err
	}
	b.activeRefs.Add(1)
	var released atomic.Bool
	return di, &trackingRef{
		Reference: ref,
		onRelease: func() {
			if released.CompareAndSwap(false, true) {
				b.activeRefs.Add(-1)
			}
		},
	}, nil
}

// TestEnsureManifestStoreReleasesBusEngine verifies ensureManifestStore clears
// its temporary BusEngine so no LookupWorldEngine reference leaks after return.
func TestEnsureManifestStoreReleasesBusEngine(t *testing.T) {
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	tracked := &trackingAddDirectiveBus{Bus: tb.Bus}
	ctrl := &Controller{
		bus:    tracked,
		conf:   &Config{EngineId: tb.EngineID},
		objKey: "plugin-host-sweep-test",
	}
	if err := ctrl.ensureManifestStore(ctx); err != nil {
		t.Fatalf("ensureManifestStore failed: %v", err)
	}
	if active := tracked.activeRefs.Load(); active != 0 {
		t.Fatalf("ensureManifestStore leaked %d active LookupWorldEngine directive reference(s)", active)
	}
}

// TestBucketMountWakeRetriesAfterAddDirectiveError verifies a failed
// AddDirective does not permanently poison w.watched for that bucket ID.
func TestBucketMountWakeRetriesAfterAddDirectiveError(t *testing.T) {
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	fb := &failFirstAddDirectiveBus{Bus: inmem.NewBus(directive_controller.NewController(ctx, le))}
	mounts := newBucketMountWake(ctx, fb, func() {})
	candidates := []*bldr_manifest_world.StartupManifestCandidateEligibility{
		{ObjectKey: "ref/a", UnmountedBucketID: "bucket-retry"},
	}

	// First attempt fails transiently.
	if err := mounts.watch(ctx, candidates); err == nil {
		t.Fatal("expected first watch call to fail")
	}

	// Second attempt must retry AddDirective instead of skipping bucket-retry.
	if err := mounts.watch(ctx, candidates); err != nil {
		t.Fatalf("second watch call failed: %v", err)
	}
	if got := fb.calls.Load(); got != 2 {
		t.Fatalf("expected 2 AddDirective calls (initial failure + retry), got %d", got)
	}
}
