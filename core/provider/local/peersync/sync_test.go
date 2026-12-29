package peersync

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/routine"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// syncTest is a sync under test with one Session's transports.
type syncTest struct {
	*Sync
	// t is the test.
	t *testing.T
	// ctx bounds the test.
	ctx context.Context
	// bus is the bus the transports attach to.
	bus bus.Bus
	// key is the Session's key.
	key crypto.PrivKey
	// objects is the object list.
	objects *ccontainer.CContainer[*sobject.SharedObjectList]
	// services, when set, runs as Options.StartServices.
	services func(ctx context.Context, g *Generation) error

	// starts counts the runs of each object's Sync routine.
	starts map[string]*atomic.Int32
	// running counts the object routines that run now.
	running atomic.Int32
	// overlaps counts the objects a generation prepared while routines of
	// another still ran.
	overlaps atomic.Int32
	// hold, when set, keeps a canceled routine running until it closes.
	hold chan struct{}
}

// newSyncTest builds a sync of the named objects that runs nothing yet.
func newSyncTest(t *testing.T, objects ...string) *syncTest {
	// Build the bus and the Session's key.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	// Build the sync, and stop it before the bus goes away.
	s := &syncTest{
		t: t, ctx: ctx, bus: tb.Bus, key: key,
		objects: ccontainer.NewCContainer(listOf(objects...)),
		starts:  make(map[string]*atomic.Int32),
	}
	for _, id := range objects {
		s.starts[id] = &atomic.Int32{}
	}
	s.Sync = New(ctx, logrus.NewEntry(logrus.New()), s.objects, Options{
		BucketID:    func(ref *sobject.SharedObjectRef) string { return ref.GetBlockStoreId() },
		StartObject: s.startObject,
		StartServices: func(ctx context.Context, g *Generation) error {
			if s.services == nil {
				return nil
			}
			return s.services(ctx, g)
		},
	})
	t.Cleanup(s.Stop)
	return s
}

// listOf returns a list of objects, each with a bucket of the same name.
func listOf(ids ...string) *sobject.SharedObjectList {
	list := &sobject.SharedObjectList{}
	for _, id := range ids {
		list.SharedObjects = append(list.SharedObjects, &sobject.SharedObjectListEntry{Ref: &sobject.SharedObjectRef{
			ProviderResourceRef: &provider.ProviderResourceRef{Id: id},
			BlockStoreId:        id,
		}})
	}
	return list
}

// startObject prepares an object whose routine runs until it is canceled.
func (s *syncTest) startObject(_ context.Context, g *Generation, entry *sobject.SharedObjectListEntry) (*Object, error) {
	// Note a routine left from the generation before.
	if len(g.objects) == 0 && s.running.Load() != 0 {
		s.overlaps.Add(1)
	}

	// Count each run of the routine.
	starts := s.starts[entry.GetRef().GetBlockStoreId()]
	worker := routine.NewRoutineContainer()
	worker.SetRoutine(func(ctx context.Context) error {
		s.running.Add(1)
		defer s.running.Add(-1)
		starts.Add(1)
		<-ctx.Done()
		if s.hold != nil {
			<-s.hold
		}
		return ctx.Err()
	})
	return &Object{Sync: worker, Release: func() {}}, nil
}

// runTransport runs a new transport of the Session until stop, which waits until
// it closed.
func (s *syncTest) runTransport() (st *transport.SessionTransport, stop func()) {
	// Run the transport until it is ready.
	s.t.Helper()
	st, err := transport.NewSessionTransport(logrus.NewEntry(logrus.New()), s.bus, s.key, "", "")
	if err != nil {
		s.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	done := make(chan struct{})
	go func() {
		_ = st.Execute(ctx)
		close(done)
	}()
	stop = func() {
		cancel()
		<-done
	}
	s.t.Cleanup(stop)
	if err := st.AwaitReady(s.ctx); err != nil {
		s.t.Fatal(err)
	}
	return st, stop
}

// start starts the sync on st.
func (s *syncTest) start(st *transport.SessionTransport) *Generation {
	s.t.Helper()
	if err := s.Start(s.ctx, st); err != nil {
		s.t.Fatal(err)
	}
	return s.current()
}

// current returns the current generation.
func (s *syncTest) current() *Generation {
	var g *Generation
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { g = s.cur })
	return g
}

// await waits until ok, which runs under the lock, reports true.
func (s *syncTest) await(what string, ok func() bool) {
	s.t.Helper()
	err := s.bcast.Wait(s.ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) { return ok(), nil })
	if err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
}

// newPeerID returns the ID of a peer nobody runs.
func newPeerID(t *testing.T) peer.ID {
	t.Helper()
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestStartReplacesAfterRelease checks that a Start on a new transport waits
// until the generation before it released everything, and that a Start on the
// same transport joins.
func TestStartReplacesAfterRelease(t *testing.T) {
	// Join the generation that already runs on the transport.
	s := newSyncTest(t, "a", "b")
	first, _ := s.runTransport()
	g := s.start(first)
	if s.start(first) != g {
		t.Fatal("a second Start on the transport replaced the generation")
	}
	for s.running.Load() != 2 {
		time.Sleep(time.Millisecond)
	}

	// Replace it while its routines are slow to exit.
	s.hold = make(chan struct{})
	second, _ := s.runTransport()
	started := make(chan error, 1)
	go func() { started <- s.Start(s.ctx, second) }()
	<-g.ctx.Done()
	select {
	case err := <-started:
		t.Fatalf("the replacement started before the first released: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if s.Store("a") != nil || s.Status() != StatusStarting {
		t.Fatal("reads still use the generation being replaced")
	}

	// It starts once they exited.
	close(s.hold)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	if n := s.overlaps.Load(); n != 0 {
		t.Fatalf("%d objects started beside the generation before", n)
	}
	if s.Store("a") == nil || s.Status() != StatusRunning {
		t.Fatal("the replacement serves no reads")
	}
}

// TestGenerationEndsWithTransport checks that a generation ends when its
// transport closes, and that a Start on the closed transport fails.
func TestGenerationEndsWithTransport(t *testing.T) {
	// Close the transport under a running generation.
	s := newSyncTest(t, "a")
	st, stop := s.runTransport()
	g := s.start(st)
	stop()
	<-g.stopped
	if running, _ := s.Running(); running || s.Store("a") != nil || s.running.Load() != 0 {
		t.Fatal("the generation outlived its transport")
	}

	// Nothing starts on it any more.
	if err := s.Start(s.ctx, st); err == nil {
		t.Fatal("the sync started on a closed transport")
	}
	if s.current() != nil {
		t.Fatal("the failed start stayed current")
	}
}

// TestStartOutlivesCaller checks that a caller that gives up leaves the start
// running, and that a service that fails ends it with its error.
func TestStartOutlivesCaller(t *testing.T) {
	// Give up while the services start.
	s := newSyncTest(t, "a")
	entered, proceed := make(chan struct{}), make(chan error, 1)
	s.services = func(context.Context, *Generation) error {
		close(entered)
		return <-proceed
	}
	st, _ := s.runTransport()
	ctx, cancel := context.WithCancel(s.ctx)
	started := make(chan error, 1)
	go func() { started <- s.Start(ctx, st) }()
	<-entered
	cancel()
	if err := <-started; !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller got %v, want canceled", err)
	}

	// The start goes on without the caller.
	proceed <- nil
	s.start(st)

	// A failing service ends a start with its error.
	s.Stop()
	failure := errors.New("no service")
	s.services = func(context.Context, *Generation) error { return failure }
	if err := s.Start(s.ctx, st); !errors.Is(err, failure) {
		t.Fatalf("the start returned %v, want %v", err, failure)
	}
	if s.current() != nil {
		t.Fatal("the failed start stayed current")
	}
}

// TestStopWaitsForRoutines checks that Stop returns only after every routine
// exited, for a second caller too.
func TestStopWaitsForRoutines(t *testing.T) {
	// Stop twice while the routine is slow to exit.
	s := newSyncTest(t, "a")
	st, _ := s.runTransport()
	g := s.start(st)
	for s.running.Load() != 1 {
		time.Sleep(time.Millisecond)
	}
	s.hold = make(chan struct{})
	stopped := make(chan struct{}, 2)
	for range 2 {
		go func() {
			s.Stop()
			stopped <- struct{}{}
		}()
	}
	<-g.ctx.Done()
	select {
	case <-stopped:
		t.Fatal("Stop returned while a routine ran")
	case <-time.After(50 * time.Millisecond):
	}

	// Both return once it exited.
	close(s.hold)
	<-stopped
	<-stopped
	if n := s.running.Load(); n != 0 {
		t.Fatalf("%d routines outlived Stop", n)
	}
}

// TestRestartObject checks that a restart runs one object's exchange again and
// leaves the generation and its other objects alone.
func TestRestartObject(t *testing.T) {
	// Restart one of two objects.
	s := newSyncTest(t, "a", "b")
	st, _ := s.runTransport()
	g := s.start(st)
	for s.running.Load() != 2 {
		time.Sleep(time.Millisecond)
	}
	if !s.RestartObject("a") {
		t.Fatal("a synced object was not restarted")
	}
	for s.starts["a"].Load() != 2 || s.running.Load() != 2 {
		time.Sleep(time.Millisecond)
	}
	if n := s.starts["b"].Load(); n != 1 || s.current() != g {
		t.Fatalf("the restart touched the rest: b ran %d times", n)
	}

	// An unknown object restarts nothing.
	if s.RestartObject("c") || s.starts["a"].Load() != 2 {
		t.Fatal("an unknown object restarted something")
	}

	// One that left the list stops.
	s.objects.SetValue(listOf("b"))
	s.await("the object stops", func() bool { return g.objects["a"] == nil })
	if s.RestartObject("a") {
		t.Fatal("an object that left the list restarted")
	}
}

// slowLinkBus runs hook after it added each link request.
type slowLinkBus struct {
	bus.Bus
	// hook runs before AddDirective returns.
	hook func()
	// released counts the references released.
	released atomic.Int32
}

// AddDirective adds the directive, runs the hook and counts the release.
func (b *slowLinkBus) AddDirective(
	ctx context.Context,
	dir directive.Directive,
	handler directive.ReferenceHandler,
) (directive.Instance, directive.Reference, error) {
	inst, ref, err := b.Bus.AddDirective(ctx, dir, handler)
	if err != nil {
		return nil, nil, err
	}
	b.hook()
	return inst, &countedRef{Reference: ref, released: &b.released}, nil
}

// countedRef counts its release.
type countedRef struct {
	directive.Reference
	// released is the count.
	released *atomic.Int32
}

// Release releases the reference and counts it.
func (r *countedRef) Release() {
	r.Reference.Release()
	r.released.Add(1)
}

// TestLinkDroppedWhileAdded checks that a link nobody wants any more by the time
// the bus returns it is released.
func TestLinkDroppedWhileAdded(t *testing.T) {
	// Drop the peer while the bus adds its link.
	s := newSyncTest(t)
	st, _ := s.runTransport()
	g, remote := s.start(st), newPeerID(t)
	b := &slowLinkBus{Bus: g.bus, hook: func() { s.DropPeer(remote) }}
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { g.bus = b })
	if err := s.RetainPeer(s.ctx, remote); err != nil {
		t.Fatal(err)
	}
	if n := b.released.Load(); n != 1 || len(g.links) != 0 {
		t.Fatalf("released %d links and kept %d, want 1 and 0", n, len(g.links))
	}
}

// TestLinksFollowDemand checks that a link lasts while a Space, the account or
// RetainPeer wants it, and that each generation makes the wanted links.
func TestLinksFollowDemand(t *testing.T) {
	// Record demand before anything runs.
	s := newSyncTest(t, "a")
	kept, shared := newPeerID(t), newPeerID(t)
	if err := s.RetainPeer(s.ctx, kept); !errors.Is(err, errNotRunning) {
		t.Fatalf("RetainPeer with no generation = %v", err)
	}
	if err := s.HoldObjectPeers(s.ctx, "a", []peer.ID{kept, shared}); !errors.Is(err, errNotRunning) {
		t.Fatalf("HoldObjectPeers with no generation = %v", err)
	}

	// Each generation links the wanted peers.
	var g *Generation
	requireLinks := func(step string, want ...peer.ID) {
		// Compare the kept links and the requests on the bus.
		t.Helper()
		var got []peer.ID
		s.await(step, func() bool {
			got = got[:0]
			for id := range g.links {
				got = append(got, id)
			}
			slices.Sort(got)
			slices.Sort(want)
			return slices.Equal(got, want)
		})
		var asked int
		for _, inst := range g.bus.GetDirectives() {
			if dir, ok := inst.GetDirective().(link.EstablishLinkWithPeer); ok && slices.Contains(want, dir.EstablishLinkTargetPeerId()) {
				asked++
			}
		}
		if asked != len(want) {
			t.Fatalf("%s: the bus carries %d of %d links", step, asked, len(want))
		}
	}
	for range 2 {
		st, stop := s.runTransport()
		g = s.start(st)
		requireLinks("start", kept, shared)
		stop()
		<-g.stopped
	}

	// A peer two want stays until both let go, and a Space that left the list
	// lets go of its peers.
	st, _ := s.runTransport()
	g = s.start(st)
	s.DropPeer(kept)
	requireLinks("the Space still holds it", kept, shared)
	if err := s.HoldAccountPeers(s.ctx, []peer.ID{shared}); err != nil {
		t.Fatal(err)
	}
	s.objects.SetValue(listOf())
	requireLinks("the Space left", shared)
}

// TestRecordNotNeeded checks that a current generation refuses the record, and
// that the next Start clears it.
func TestRecordNotNeeded(t *testing.T) {
	// Record it with nothing running, which ends both waits.
	s := newSyncTest(t, "a")
	waited := make(chan block.StoreOps, 1)
	go func() { waited <- s.WaitStore(s.ctx, "a") }()
	waitNotNeeded := make(chan error, 1)
	go func() { waitNotNeeded <- s.WaitNotNeeded(s.ctx) }()
	if !s.RecordNotNeeded() || s.Status() != StatusNotNeeded {
		t.Fatal("not needed was not recorded")
	}
	if store := <-waited; store != nil {
		t.Fatal("a wait returned a store nobody serves")
	}
	if err := <-waitNotNeeded; err != nil {
		t.Fatalf("WaitNotNeeded = %v, want nil", err)
	}

	// A generation clears and then refuses it.
	st, _ := s.runTransport()
	s.start(st)
	if s.RecordNotNeeded() || s.Status() != StatusRunning {
		t.Fatal("not needed was recorded over a running generation")
	}
	if s.WaitStore(s.ctx, "a") == nil {
		t.Fatal("a running generation has no store")
	}

	// It does not come back once the generation stopped.
	s.Stop()
	if s.Status() != StatusStarting {
		t.Fatalf("status after Stop = %v, want starting", s.Status())
	}
}

// TestReadsTakeNoLock checks that a block read's calls return while another
// caller holds the lock, and allocate nothing.
func TestReadsTakeNoLock(t *testing.T) {
	s := newSyncTest(t, "a")
	st, _ := s.runTransport()
	s.start(st)
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		allocs := testing.AllocsPerRun(100, func() {
			if s.Store("a") == nil || s.Status() != StatusRunning {
				t.Fatal("a read found no store")
			}
		})
		if allocs != 0 {
			t.Fatalf("a read allocates %v times", allocs)
		}
	})
}

// TestServeRemount checks that a store unmounted after its replacement mounted
// leaves the replacement serving.
func TestServeRemount(t *testing.T) {
	// Replace the first mount, then release it.
	s := newSyncTest(t)
	first, second := &block.NopStoreOps{}, &block.NopStoreOps{}
	releaseFirst := s.Serve("a", first)
	releaseSecond := s.Serve("a", second)
	releaseFirst()
	if s.servedReads("a") == nil {
		t.Fatal("releasing the replaced mount withdrew its replacement")
	}

	// The last release withdraws the reads.
	releaseSecond()
	if s.servedReads("a") != nil {
		t.Fatal("the bucket is still served")
	}
}
