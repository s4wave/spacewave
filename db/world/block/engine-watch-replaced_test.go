package world_block

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
)

// replacedWorld is an Engine with two histories from one base.
type replacedWorld struct {
	*Engine
	// base precedes both histories.
	base *bucket.ObjectRef
	// first adds "first" to the base, and second adds "second" at the same seqno.
	first, second *bucket.ObjectRef
	// seqno is the seqno of first and second.
	seqno uint64
}

// newReplacedWorld returns an Engine at the first of two histories.
func newReplacedWorld(t *testing.T) *replacedWorld {
	// Commit both histories.
	t.Helper()
	ctx := t.Context()
	w := &replacedWorld{Engine: newRetirementTestEngine(t, ctx, nil)}
	ws := world.NewEngineWorldState(w, true)
	createWatchTestObject(t, ctx, ws, "base")
	w.base = w.GetRootRef()
	createWatchTestObject(t, ctx, ws, "second")
	w.second = w.GetRootRef()
	w.install(t, w.base)
	createWatchTestObject(t, ctx, ws, "first")
	w.first, w.seqno = w.GetRootRef(), headSeqno(t, ctx, w.Engine)

	// Both end at one seqno.
	w.install(t, w.second)
	if got := headSeqno(t, ctx, w.Engine); got != w.seqno {
		t.Fatalf("the histories end at seqnos %d and %d", w.seqno, got)
	}
	w.install(t, w.first)
	return w
}

// install replaces the World.
func (w *replacedWorld) install(t *testing.T, ref *bucket.ObjectRef) {
	t.Helper()
	if err := w.SetRootRef(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
}

// watchReport is one change a watch reported.
type watchReport struct {
	seqno   uint64
	keys    []string
	unknown bool
}

// watch reports the changes after seqno that interest accepts until the test
// ends, once the change feed holds the watch.
func (w *replacedWorld) watch(t *testing.T, seqno uint64, interest *world.ChangeInterest) <-chan watchReport {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	reports, done := make(chan watchReport, 16), make(chan struct{})
	before := len(w.indexedSubscribers())
	go func() {
		defer close(done)
		_ = w.WatchIndexedChanges(ctx, seqno, interest, func(seqno uint64, changes *world.ChangeSet) error {
			reports <- watchReport{seqno: seqno, keys: slices.Sorted(slices.Values(changes.Keys)), unknown: changes.Unknown}
			return nil
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	for len(w.indexedSubscribers()) == before {
		time.Sleep(time.Millisecond)
	}
	return reports
}

// expectReport waits for one report and checks its seqno, and that it is
// unknown or lists exactly keys.
func expectReport(t *testing.T, reports <-chan watchReport, seqno uint64, keys ...string) {
	t.Helper()
	select {
	case got := <-reports:
		if got.seqno != seqno || got.unknown != (len(keys) == 0) || !slices.Equal(got.keys, keys) {
			t.Fatalf("report = %+v, want %q at %d", got, keys, seqno)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no report of %q at %d", keys, seqno)
	}
}

// expectQuiet checks that a watch reports nothing for a moment.
func expectQuiet(t *testing.T, reports <-chan watchReport) {
	t.Helper()
	select {
	case got := <-reports:
		t.Fatalf("report = %+v, want none", got)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestWatchChangesReplacedWorld replaces the World a watcher follows by one
// that diverged from it, at the same seqno and at a lower one. The watcher must
// be told to read everything again, then receive each later commit.
func TestWatchChangesReplacedWorld(t *testing.T) {
	for name, lower := range map[string]bool{"same seqno": false, "lower seqno": true} {
		t.Run(name, func(t *testing.T) {
			// Watch every change, and one object apart, at the first history.
			ctx := t.Context()
			w := newReplacedWorld(t)
			named, err := world.NewNamedInterest([]string{"base", "named"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			all, some := w.watch(t, w.seqno, world.NewChangeInterest(nil)), w.watch(t, w.seqno, named)
			expectQuiet(t, all)

			// Replace it.
			next, seqno := w.second, w.seqno
			if lower {
				next, seqno = w.base, w.seqno-1
			}
			w.install(t, next)
			expectReport(t, all, seqno)
			expectReport(t, some, seqno)

			// Receive the commits after it, though their seqnos repeat.
			ws := world.NewEngineWorldState(w, true)
			for i, key := range []string{"other", "named"} {
				createWatchTestObject(t, ctx, ws, key)
				expectReport(t, all, seqno+uint64(i)+1, key)
			}
			expectReport(t, some, seqno+2, "named")
			expectQuiet(t, all)
			expectQuiet(t, some)
		})
	}
}

// TestWatchChangesAuthorityReplacedHead reports a head at the seqno of the
// published one with another root, as an Authority does when another writer's
// operation takes the place of a provisional one. A watcher must be told what
// the replacement changed.
func TestWatchChangesAuthorityReplacedHead(t *testing.T) {
	// Commit two histories with one seqno outside the Authority.
	ctx := t.Context()
	f := newVolumeFixture(t)
	head, err := f.engine.authority.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	commit := func(key string) (*block.BlockRef, uint64) {
		t.Helper()
		root := f.base.Clone()
		defer root.Release()
		root.SetRootRef(head.Root)
		other, err := NewEngine(ctx, f.le, root, world_mock.LookupMockOp, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		w := fixtureWriter(t, other)
		fixtureObject(t, w, key, key)
		ref, err := w.CommitBlockTransaction(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return ref.GetRootRef(), headSeqno(t, ctx, other)
	}
	first, seqno := commit("first")
	second, same := commit("second")
	if same != seqno {
		t.Fatalf("the histories end at seqnos %d and %d", seqno, same)
	}

	// Follow the first, then have the Authority replace it.
	pipe := newPipeAuthority(f.store, head)
	engine := f.openEngine(t, pipe)
	pipe.report(first, seqno)
	reports := (&replacedWorld{Engine: engine}).watch(t, seqno, world.NewChangeInterest(nil))
	expectQuiet(t, reports)
	pipe.report(second, seqno)
	expectReport(t, reports, seqno, "first", "second")
}

// TestWatchChangesResumesReplacedWorld starts a watch from a seqno of the first
// history after the World was replaced. The caller holds no root, so the feed
// refreshes it at once when the World is below that seqno. At the same seqno it
// cannot tell what the caller read, so it makes the next change unknown,
// whatever the change names, and only that one.
func TestWatchChangesResumesReplacedWorld(t *testing.T) {
	// Resume below the replaced seqno.
	ctx := t.Context()
	w := newReplacedWorld(t)
	w.install(t, w.base)
	named, err := world.NewNamedInterest([]string{"named"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range changeWatchHeads {
		// Drop the first history from the recorded heads.
		w.install(t, []*bucket.ObjectRef{w.first, w.base}[i%2])
	}
	expectReport(t, w.watch(t, w.seqno+5, named), w.seqno-1)

	// Resume at a seqno both histories have.
	w.install(t, w.second)
	reports := w.watch(t, w.seqno, named)
	expectQuiet(t, reports)
	ws := world.NewEngineWorldState(w, true)
	createWatchTestObject(t, ctx, ws, "other")
	expectReport(t, reports, w.seqno+1)
	createWatchTestObject(t, ctx, ws, "another")
	expectQuiet(t, reports)
	createWatchTestObject(t, ctx, ws, "named")
	expectReport(t, reports, w.seqno+3, "named")
}

// errViewDone ends a view under test.
var errViewDone = errors.New("view done")

// TestWatchViewReplacedDuringRead replaces the World at the same seqno while a
// view reads it. The view must run again, once, over the new World.
func TestWatchViewReplacedDuringRead(t *testing.T) {
	// Replace the World after the first run read it.
	w := newReplacedWorld(t)
	runs := make(chan bool, 4)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		first := true
		done <- world.WatchView(ctx, w, func(ctx context.Context, ws world.WorldState) error {
			obj, found, err := ws.GetObject(ctx, "second")
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			if first {
				first = false
				if err := w.SetRootRef(ctx, w.second); err != nil {
					return err
				}
			}
			runs <- found
			return nil
		})
	}()

	// Expect the old World, then the new one, then nothing.
	for _, want := range []bool{false, true} {
		select {
		case found := <-runs:
			if found != want {
				t.Fatalf("the view found the new object: %v, want %v", found, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no run that finds the new object: %v", want)
		}
	}
	select {
	case <-runs:
		t.Fatal("the view ran again without a change")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// TestWatchViewHeldSeqnoReplaced starts a view from a seqno the caller holds
// after the World was replaced below it. The view must run at once.
func TestWatchViewHeldSeqnoReplaced(t *testing.T) {
	w := newReplacedWorld(t)
	w.install(t, w.base)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err := world.WatchViewWith(ctx, w, world.WatchViewOptions{AfterSeqno: w.seqno}, func(context.Context, world.WorldState) error {
		return errViewDone
	})
	if !errors.Is(err, errViewDone) {
		t.Fatalf("view = %v, want a run over the new World", err)
	}
}
