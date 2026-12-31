package world_block

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
)

// pagedView is what one run of the view under test read.
type pagedView struct {
	seqno uint64
	keys  []string
}

// watchPages runs a view that lists every object in one transaction.
func watchPages(t *testing.T, engine world.Engine) <-chan pagedView {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	runs, done := make(chan pagedView, 16), make(chan struct{})
	tracked := world.NewReadTrackingEngine(engine)
	go func() {
		defer close(done)
		_ = world.WatchView(ctx, engine, func(ctx context.Context, _ world.WorldState) error {
			var run pagedView
			if err := world.ExecTransaction(ctx, tracked, false, func(ctx context.Context, ws world.WorldState) error {
				seqno, err := ws.GetSeqno(ctx)
				if err != nil {
					return err
				}
				run = pagedView{seqno: seqno}
				it := ws.IterateObjects(ctx, "", false)
				defer it.Close()
				for it.Next() {
					run.keys = append(run.keys, it.Key())
				}
				return it.Err()
			}); err != nil {
				return err
			}
			runs <- run
			return nil
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	return runs
}

// nextPages waits for the next run of the view.
func nextPages(t *testing.T, runs <-chan pagedView) pagedView {
	t.Helper()
	select {
	case run := <-runs:
		return run
	case <-time.After(10 * time.Second):
		t.Fatal("the view did not run")
		return pagedView{}
	}
}

// TestWatchViewMissingPage withholds each page a view reads in turn. While the
// view waits for the page another writer commits. Once the page arrives the
// view must finish over exactly the World it began with, then run once more
// over the new one.
func TestWatchViewMissingPage(t *testing.T) {
	// Withhold one page later in each World, until the view needs no more.
	for withheld, reached := int64(1), true; reached; withheld++ {
		// Commit enough objects for several pages.
		f := newVolumeFixture(t)
		ctx := t.Context()
		w := fixtureWriter(t, f.engine)
		keys := slices.Sorted(slices.Values(fixtureKeys("page/", 20)))
		for _, key := range keys {
			fixtureObject(t, w, key, "body")
		}
		if err := w.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		seqno := headSeqno(t, ctx, f.engine)

		// Open an engine that waits for the page.
		engine := f.openEngine(t, f.authority())
		reads := &atomic.Int64{}
		waiting, supply := make(chan struct{}), make(chan struct{})
		withholdRead(t, engine, reads, withheld, waiting, supply)
		runs := watchPages(t, engine)

		// Commit while the view waits, then supply the page.
		var first pagedView
		select {
		case <-waiting:
			commitVia(t, ctx, f.engine, "page/new")
			select {
			case run := <-runs:
				t.Fatalf("page %d: the view ran without it: %+v", withheld, run)
			case <-time.After(20 * time.Millisecond):
			}
			close(supply)
			first = nextPages(t, runs)
		case first = <-runs:
			reached = false
			close(supply)
			commitVia(t, ctx, f.engine, "page/new")
		case <-time.After(10 * time.Second):
			t.Fatalf("page %d: the view neither waited nor ran", withheld)
		}

		// Expect the first World, then the new one, then no more runs.
		if first.seqno != seqno || !slices.Equal(first.keys, keys) {
			t.Fatalf("page %d: the view read %d objects at %d, want %d at %d", withheld, len(first.keys), first.seqno, len(keys), seqno)
		}
		if run := nextPages(t, runs); run.seqno != seqno+1 || len(run.keys) != len(keys)+1 || !slices.Contains(run.keys, "page/new") {
			t.Fatalf("page %d: the view then read %d objects at %d, want %d at %d", withheld, len(run.keys), run.seqno, len(keys)+1, seqno+1)
		}
		select {
		case run := <-runs:
			t.Fatalf("page %d: the view ran again at %d", withheld, run.seqno)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// commitVia commits one object through engine.
func commitVia(t *testing.T, ctx context.Context, engine *Engine, key string) {
	t.Helper()
	w := fixtureWriter(t, engine)
	fixtureObject(t, w, key, key)
	if err := w.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// withholdRead makes the nth block read of e wait until supply closes, as well
// as every other read of the same block. waiting closes when it is reached.
func withholdRead(t *testing.T, e *Engine, reads *atomic.Int64, nth int64, waiting, supply chan struct{}) {
	// Join the head watch before replacing the store.
	t.Helper()
	e.headWatchRelease()
	if err := e.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Hold the block the nth read asks for.
	var mtx sync.Mutex
	var held *block.BlockRef
	store := e.writeBlockStore
	get := func(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
		mtx.Lock()
		if held == nil && reads.Add(1) == nth {
			held = ref.Clone()
			close(waiting)
		}
		wait := held != nil && held.EqualsRef(ref)
		mtx.Unlock()
		if wait {
			select {
			case <-supply:
			case <-ctx.Done():
				return nil, false, context.Cause(ctx)
			}
		}
		return store.GetBlock(ctx, ref)
	}
	leases, _ := store.(block.LeasedRoots)
	proofs, _ := store.(block.RootProofs)
	locked := e.bcast.Lock()
	e.writeBlockStore = &getFuncStore{StoreOps: store, LeasedRoots: leases, RootProofs: proofs, get: get}
	locked.Unlock()

	// Follow heads again.
	release, err := e.authority.WatchHead(e.closing, e.followHead)
	if err != nil {
		t.Fatal(err)
	}
	e.headWatchRelease = release
}
