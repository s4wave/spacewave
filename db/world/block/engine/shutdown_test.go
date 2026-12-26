package world_block_engine

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/volume"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_rpc "github.com/s4wave/spacewave/db/volume/rpc"
	volume_rpc_client "github.com/s4wave/spacewave/db/volume/rpc/client"
	volume_rpc_server "github.com/s4wave/spacewave/db/volume/rpc/server"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// shutdownTimeout bounds each step of a shutdown under test.
const shutdownTimeout = 20 * time.Second

// shutdownBucketID is the bucket of the World under test.
const shutdownBucketID = "shutdown-bucket"

// TestControllerFencesBeforeVolumeCloses checks that an engine's shutdown fence
// runs while its volume is open, whichever of the two controllers stops first,
// that the fence stores what an ephemeral World still buffers, and that the
// volume closes without waiting for the engine's controller to stop.
func TestControllerFencesBeforeVolumeCloses(t *testing.T) {
	// Name each order in which the two controllers can stop. The bus of a
	// process that exits cancels both at once.
	orders := []struct {
		name string
		stop func(f *shutdownFixture, relEngine func())
	}{
		{"volume first", func(f *shutdownFixture, relEngine func()) {
			f.relVolume()
			relEngine()
		}},
		{"engine first", func(f *shutdownFixture, relEngine func()) {
			relEngine()
			f.relVolume()
		}},
		{"together", func(f *shutdownFixture, relEngine func()) {
			f.cancel()
			f.relVolume()
			relEngine()
		}},
	}

	// Run each order on a World with an authority and on an ephemeral one.
	for _, order := range orders {
		t.Run(order.name+"/writable", func(t *testing.T) { testFenceBeforeVolumeClose(t, false, order.stop) })
		t.Run(order.name+"/ephemeral", func(t *testing.T) { testFenceBeforeVolumeClose(t, true, order.stop) })
	}
}

// testFenceBeforeVolumeClose commits an object to a World, stops its volume and
// engine with stop, and checks the order the volume saw.
func testFenceBeforeVolumeClose(t *testing.T, ephemeral bool, stop func(f *shutdownFixture, relEngine func())) {
	// Commit an object, and have the volume look for its World root as it closes.
	f := newShutdownFixture(t)
	relEngine, eng := f.startEngine(t, "world", ephemeral)
	f.vol.watchRoots(commitObject(t, eng, "before-shutdown"))

	// Stop the controllers, which must not wait on each other forever.
	stopWithin(t, func() { stop(f, relEngine) })
	f.requireFenced(t)
}

// TestControllersShareVolumeClose checks that a volume that stops first waits
// for the fence of every World engine on it.
func TestControllersShareVolumeClose(t *testing.T) {
	// Buffer a commit in each of three ephemeral Worlds on one volume.
	f := newShutdownFixture(t)
	var roots []*block.BlockRef
	var stops []func()
	for _, id := range []string{"a", "b", "c"} {
		relEngine, eng := f.startEngine(t, id, true)
		stops = append(stops, relEngine)
		roots = append(roots, commitObject(t, eng, "object-"+id))
	}
	f.vol.watchRoots(roots...)

	// Stop the volume, then the engines.
	stopWithin(t, f.relVolume)
	f.requireFenced(t)
	for _, relEngine := range stops {
		stopWithin(t, relEngine)
	}
	f.requireFenced(t)
}

// TestControllerOpenEndsWithVolume checks that a volume closes while an engine
// on it still waits to open its World.
func TestControllerOpenEndsWithVolume(t *testing.T) {
	// Start an engine whose read of its head never answers.
	f := newShutdownFixture(t)
	reading := make(chan struct{})
	f.vol.stallRoots(reading)
	relEngine, exited := f.addEngine(t, "stalled", false)
	select {
	case <-reading:
	case <-time.After(shutdownTimeout):
		t.Fatal("the engine did not read its head")
	}

	// Stop only the volume. The engine reports it, so its loader starts it again.
	stopWithin(t, f.relVolume)
	select {
	case err := <-exited:
		if !errors.Is(err, volume.ErrVolumeClosed) {
			t.Fatalf("the engine exited with %v, want %v", err, volume.ErrVolumeClosed)
		}
	case <-time.After(shutdownTimeout):
		t.Fatal("the engine did not exit")
	}
	stopWithin(t, relEngine)
}

// TestControllerOutlivesProxyVolume checks that an engine on a proxy volume
// goes on when the proxy's controller stops, as it does when the served
// volume's info changes, and still fences the commits that follow.
func TestControllerOutlivesProxyVolume(t *testing.T) {
	// Serve a volume to a proxy on another bus.
	host := newShutdownFixture(t)
	mux := srpc.NewMux()
	if err := volume_rpc_server.RegisterProxyVolume(mux, volume_rpc_server.NewProxyVolume(t.Context(), host.vol, false)); err != nil {
		t.Fatal(err)
	}
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))
	info, err := volume_rpc.NewSRPCProxyVolumeClient(client).GetVolumeInfo(t.Context(), &volume_rpc.GetVolumeInfoRequest{})
	if err != nil {
		t.Fatal(err)
	}
	guest := newShutdownBus(t)
	guest.vol = host.vol
	proxy := volume_rpc_client.NewProxyVolumeControllerWithClient(guest.tb.Bus, guest.tb.Logger, info.GetVolumeInfo(), nil, client, "")
	guest.relVolume, err = guest.tb.Bus.AddController(guest.ctx, proxy, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(guest.relVolume)

	// Stop the proxy's controller, which the engine must not take for a close.
	relEngine, eng := guest.startEngine(t, "proxied", true)
	host.vol.watchRoots()
	stopWithin(t, guest.relVolume)

	// Commit through the engine, and stop it.
	root := commitObject(t, eng, "after-proxy-stopped")
	host.vol.watchRoots(root)
	stopWithin(t, relEngine)
	guest.requireNoFailedFence(t)

	// The served volume holds the commit as it closes.
	stopWithin(t, host.relVolume)
	host.requireFenced(t)
}

// commitObject creates an object in the World and returns the World's root.
func commitObject(t *testing.T, eng Engine, key string) *block.BlockRef {
	// Commit the object.
	t.Helper()
	obj, err := world.NewEngineWorldState(eng, true).CreateObject(t.Context(), key, nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	return eng.(interface{ GetRootRef() *bucket.ObjectRef }).GetRootRef().GetRootRef()
}

// stopWithin fails the test when stop does not return in time.
func stopWithin(t *testing.T, stop func()) {
	// Stop on another goroutine, since a hang never returns.
	t.Helper()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stop()
	}()
	select {
	case <-stopped:
	case <-time.After(shutdownTimeout):
		t.Fatal("the shutdown did not finish")
	}
}

// requireFenced checks that a fence came before the volume's close and none
// after it, that the volume then held the watched roots, and that none failed.
func (f *shutdownFixture) requireFenced(t *testing.T) {
	// Check the order the volume saw.
	t.Helper()
	f.vol.mtx.Lock()
	defer f.vol.mtx.Unlock()
	if !f.vol.closed || f.vol.syncs == 0 || f.vol.lateSyncs != 0 {
		t.Errorf("closed=%v with %d fences before the close and %d after it, want at least one before and none after",
			f.vol.closed, f.vol.syncs, f.vol.lateSyncs)
	}
	if f.vol.missing != 0 {
		t.Errorf("the volume closed without %d of the last committed roots", f.vol.missing)
	}
	f.requireNoFailedFence(t)
}

// requireNoFailedFence checks that no engine on the bus failed its last fence.
func (f *shutdownFixture) requireNoFailedFence(t *testing.T) {
	t.Helper()
	if failed := f.warnings.matching("world engine shutdown sync failed"); len(failed) != 0 {
		t.Errorf("the shutdown fence failed: %v", failed)
	}
}

// shutdownFixture runs a volume and a World engine on one bus, under a context
// that ends both.
type shutdownFixture struct {
	// tb supplies the bus.
	tb *testbed.Testbed
	// ctx is the context of both controllers.
	ctx context.Context
	// cancel ends ctx.
	cancel context.CancelFunc
	// vol is the volume.
	vol *shutdownVolume
	// relVolume stops the volume's controller and waits for it.
	relVolume func()
	// warnings holds the warnings the controllers log.
	warnings *warningHook
}

// newShutdownBus starts a bus with no volume, whose logger keeps its warnings.
func newShutdownBus(t *testing.T) *shutdownFixture {
	// Start the bus.
	log := logrus.New()
	warnings := &warningHook{}
	log.AddHook(warnings)
	le := logrus.NewEntry(log)
	tb, err := testbed.NewTestbed(t.Context(), le, testbed.WithVolumeConfig(nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	return &shutdownFixture{tb: tb, ctx: ctx, cancel: cancel, warnings: warnings}
}

// newShutdownFixture starts a file volume holding one bucket.
func newShutdownFixture(t *testing.T) *shutdownFixture {
	// Start the volume with the World's bucket, recording its fences and close.
	f := newShutdownBus(t)
	ctx := f.ctx
	path := filepath.Join(t.TempDir(), "shutdown.s4wave")
	info := controller.NewInfo("test/shutdown-volume", controller.MustParseVersion("0.0.1"), "shutdown test volume")
	vc := volume_controller.NewController(f.tb.Logger, nil, f.tb.Bus, info, func(ctx context.Context, le *logrus.Entry) (volume.Volume, error) {
		vol, err := volume_s4db.NewVolume(ctx, le, &volume_s4db.Config{Path: path})
		if err != nil {
			return nil, err
		}
		if _, _, _, err := vol.ApplyBucketConfig(ctx, &bucket.Config{Id: shutdownBucketID, Rev: 1}); err != nil {
			return nil, errors.Join(err, vol.Close())
		}
		return &shutdownVolume{Volume: vol}, nil
	})
	var err error
	f.relVolume, err = f.tb.Bus.AddController(ctx, vc, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.relVolume)
	vol, err := vc.GetVolume(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.vol = vol.(*shutdownVolume)
	return f
}

// addEngine starts a World engine with an ID on the volume. It returns the
// engine's stop, which waits for it, and the error it exits with.
func (f *shutdownFixture) addEngine(t *testing.T, id string, ephemeral bool) (func(), <-chan error) {
	_, rel, exited := f.addEngineController(t, id, ephemeral)
	return rel, exited
}

// addEngineController is addEngine, returning the controller too.
func (f *shutdownFixture) addEngineController(t *testing.T, id string, ephemeral bool) (*Controller, func(), <-chan error) {
	// Start the engine's controller on the bus.
	t.Helper()
	head := &bucket.ObjectRef{BucketId: shutdownBucketID}
	conf := NewConfig("test-shutdown-"+id, f.vol.GetID(), shutdownBucketID, "", head, nil, true)
	conf.Ephemeral = ephemeral
	ctrl, err := NewController(f.tb.Logger, f.tb.Bus, conf, transform_all.BuildFactorySet())
	if err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	rel, err := f.tb.Bus.AddController(f.ctx, ctrl, func(err error) { exited <- err })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rel)
	return ctrl, rel, exited
}

// startEngine is addEngine for an engine that opens. It returns the engine's
// stop and its World.
func (f *shutdownFixture) startEngine(t *testing.T, id string, ephemeral bool) (func(), Engine) {
	// End the wait for the World when the engine exits.
	t.Helper()
	ctrl, rel, exited := f.addEngineController(t, id, ephemeral)
	ctx, cancel := context.WithTimeout(t.Context(), shutdownTimeout)
	defer cancel()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go func() {
		select {
		case err := <-exited:
			stop(err)
		case <-ctx.Done():
		}
	}()

	// Wait for its World.
	eng, err := ctrl.GetWorldEngine(ctx)
	if err != nil {
		t.Fatal(err, context.Cause(ctx))
	}
	return rel, eng
}

// shutdownVolume records the order of a volume's fences and its close.
type shutdownVolume struct {
	// Volume is the recorded volume.
	volume.Volume

	// mtx guards below fields.
	mtx sync.Mutex
	// roots are the roots Close looks for.
	roots []*block.BlockRef
	// missing counts the roots the volume did not hold when it closed.
	missing int
	// stalled closes at the first read of a named root, which then waits for
	// its context to end. It is nil when reads answer.
	stalled chan struct{}
	// closed is set as the volume begins to close.
	closed bool
	// syncs counts the fences since watchRoots that came before the close.
	syncs int
	// lateSyncs counts the fences that came after the close began.
	lateSyncs int
}

// watchRoots counts fences from now on and has Close look for roots.
func (v *shutdownVolume) watchRoots(roots ...*block.BlockRef) {
	v.mtx.Lock()
	defer v.mtx.Unlock()
	v.roots, v.syncs = roots, 0
}

// stallRoots makes reads of named roots wait for their context to end, and
// closes reading at the first.
func (v *shutdownVolume) stallRoots(reading chan struct{}) {
	v.mtx.Lock()
	defer v.mtx.Unlock()
	v.stalled = reading
}

// GetBucketRoot reads a named root, or stalls.
func (v *shutdownVolume) GetBucketRoot(ctx context.Context, bucketID, name string) (*block.BlockRef, error) {
	// Report the first stalled read.
	v.mtx.Lock()
	stalled := v.stalled
	if stalled != nil {
		select {
		case <-stalled:
		default:
			close(stalled)
		}
	}
	v.mtx.Unlock()

	// Wait for the context, or read the root.
	if stalled != nil {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return v.Volume.GetBucketRoot(ctx, bucketID, name)
}

// Sync counts the fence and runs it.
func (v *shutdownVolume) Sync(ctx context.Context) (bool, error) {
	// Count the fence on its side of the close.
	v.mtx.Lock()
	if v.closed {
		v.lateSyncs++
	} else {
		v.syncs++
	}
	v.mtx.Unlock()

	// Run the fence on the volume.
	return v.Volume.Sync(ctx)
}

// Close records what the volume holds as it closes.
func (v *shutdownVolume) Close() error {
	// Look for the watched roots on the first close.
	v.mtx.Lock()
	if !v.closed {
		for _, root := range v.roots {
			if stored, err := v.GetBlockExists(context.Background(), root); err != nil || !stored {
				v.missing++
			}
		}
	}
	v.closed = true
	v.mtx.Unlock()

	// Close the volume.
	return v.Volume.Close()
}

// warningHook keeps the warnings and errors a logger writes.
type warningHook struct {
	// mtx guards entries.
	mtx sync.Mutex
	// entries holds each message with its error.
	entries [][2]string
}

// Levels selects warnings and errors.
func (h *warningHook) Levels() []logrus.Level {
	return []logrus.Level{logrus.ErrorLevel, logrus.WarnLevel}
}

// Fire keeps the entry.
func (h *warningHook) Fire(e *logrus.Entry) error {
	// Read the entry's error, if it has one.
	var cause string
	if err, ok := e.Data[logrus.ErrorKey].(error); ok {
		cause = err.Error()
	}

	// Keep it with its message.
	h.mtx.Lock()
	defer h.mtx.Unlock()
	h.entries = append(h.entries, [2]string{e.Message, cause})
	return nil
}

// matching returns the errors of the entries with the message.
func (h *warningHook) matching(message string) []string {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	var out []string
	for _, e := range h.entries {
		if e[0] == message {
			out = append(out, e[1])
		}
	}
	return out
}

// _ is a type assertion
var (
	_ volume.Volume = (*shutdownVolume)(nil)
	_ logrus.Hook   = (*warningHook)(nil)
)
