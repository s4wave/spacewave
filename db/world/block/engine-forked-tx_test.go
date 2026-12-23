//go:build !js && !wasip1

package world_block

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/coord"
	kvtx_kvtest "github.com/s4wave/spacewave/db/kvtx/kvtest"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/tx"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	"github.com/s4wave/spacewave/db/world"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/sirupsen/logrus"
)

// forkingEngines returns a function that opens engines, each forking writes in
// a World of its own that holds one object. The test closes each engine.
func forkingEngines(t *testing.T) func(name string) *Engine {
	// Open the Volume the Worlds share.
	t.Helper()
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	le.Logger.SetLevel(logrus.ErrorLevel)
	cs := kvtx_kvtest.NewCountingStore(store_kvtx_inmem.NewStore())
	vol, err := volume_kvtx.NewVolume(ctx, "test/engine-forks", store_kvkey.NewDefaultKVKey(), cs, &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vol.Close() })
	return func(name string) *Engine {
		// Open the engine over the World's own root name.
		t.Helper()
		bkt := volume_controller.NewBucketStore(vol, &bucket.Config{Id: "world", Rev: 1})
		cursor := bucket_lookup.NewCursor(ctx, nil, le, nil, bkt, nil, &bucket.ObjectRef{BucketId: "world"}, &bucket.BucketOpArgs{BucketId: "world"}, nil)
		t.Cleanup(cursor.Release)
		authority := NewLocalAuthority(le, cursor, WorldRootName(name), nil, coord.Scope{})
		engine, err := NewEngine(ctx, le, cursor.Clone(), world_mock.LookupMockOp, authority, false,
			WithReaderPinDelay(0), WithRecordedOperations(), WithForkedWrites(&ForkedWriteStats{}))
		if err != nil {
			t.Fatal(err)
		}

		// Store the object.
		w := fixtureWriter(t, engine)
		fixtureObject(t, w, "object", "first")
		if err := w.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return engine
	}
}

// closeWithin closes engine and fails the test if that hangs.
func closeWithin(t *testing.T, engine *Engine) {
	t.Helper()
	closed := make(chan error, 1)
	go func() { closed <- engine.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Close did not return")
	}
}

// TestCloseJoinsOpeningFork closes an engine while a fork opens its stage, and
// checks that both return: the open refuses, and Close has waited for it.
func TestCloseJoinsOpeningFork(t *testing.T) {
	// Hold the fork's open at its stage. The head watch reads the store under
	// bcast, and an idle engine has nothing else that does.
	engine := forkingEngines(t)("closing")
	if err := engine.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	hooked := &afterRoots{leasedStore: engine.writeBlockStore.(leasedStore), opening: make(chan struct{}, 1), gate: make(chan struct{})}
	locked := engine.bcast.Lock()
	engine.writeBlockStore = hooked
	locked.Unlock()
	ctx := world.WithReruns(world.WithWriterLease(t.Context()), true)
	opened := make(chan error, 1)
	go func() {
		tx, err := engine.NewTransaction(ctx, true)
		if err == nil {
			tx.Discard()
		}
		opened <- err
	}()
	<-hooked.opening

	// Close the engine, and let the open go on once Close joins it.
	closed := make(chan error, 1)
	go func() { closed <- engine.Close() }()
	<-engine.closing.Done()
	time.Sleep(50 * time.Millisecond)
	select {
	case err := <-closed:
		t.Fatalf("Close returned %v before the fork's open did", err)
	default:
	}
	close(hooked.gate)
	for range 2 {
		select {
		case err := <-opened:
			if err == nil {
				t.Fatal("a fork opened on a closed engine")
			}
		case err := <-closed:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("Close and the fork's open wait for each other")
		}
	}
}

// TestCloseDuringRefusedFork closes engines while a fork that lost commits. The
// commit reports a supersession, the closed engine, or, when Close ended the
// write before its commit began, the discarded transaction a held write reports.
func TestCloseDuringRefusedFork(t *testing.T) {
	open := forkingEngines(t)
	ctx := world.WithReruns(world.WithWriterLease(t.Context()), true)
	for i := range 400 {
		// Fork a write that reads the object and creates another.
		engine := open("refused-" + time.Duration(i).String())
		loser, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := forkReadsAndWrites(ctx, loser); err != nil {
			t.Fatal(err)
		}

		// Change the object, so the fork loses.
		w := fixtureWriter(t, engine)
		fixtureObject(t, w, "object", "second")
		if err := w.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}

		// Commit the fork as the engine closes, a little later each time.
		committed := make(chan error, 1)
		go func() { committed <- loser.Commit(ctx) }()
		time.Sleep(time.Duration(i) * time.Microsecond)
		closeWithin(t, engine)
		if err := <-committed; !world.IsSuperseded(err) && !errors.Is(err, ErrEngineClosed) && !errors.Is(err, tx.ErrDiscarded) {
			t.Fatalf("a fork that lost returned %v, want superseded, closed or discarded", err)
		}
		loser.Discard()
	}
}

// forkReadsAndWrites reads the fixture's object through tx and creates another
// at the same root.
func forkReadsAndWrites(ctx context.Context, tx world.Tx) error {
	// Read the object the test changes.
	obj, found, err := tx.GetObject(ctx, "object")
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("the fixture's object is missing")
	}
	ref, _, err := obj.GetRootRef(ctx)
	if err != nil {
		return err
	}

	// Create the other one.
	created, err := tx.CreateObject(ctx, "other", ref)
	world.ReleaseObjectState(created)
	return err
}
