package viewcache

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/s4wave/spacewave/db/block"
	db_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/s4wave/spacewave/db/world/viewstream"
	world_testbed "github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

type testStore struct{ engine world.Engine }

func readsStore(t *testing.T) (*testStore, world.Engine) {
	// Start a real World with the production changelog.
	t.Helper()
	tb, err := world_testbed.Default(t.Context(), world_testbed.WithChangelog())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	return &testStore{engine: tb.Engine}, tb.Engine
}

func seed(t *testing.T, engine world.Engine, key string) {
	// Commit one object so subsequent snapshots carry its changed key.
	t.Helper()
	ctx := t.Context()
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	obj, err := tx.CreateObject(ctx, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	world.ReleaseObjectState(obj)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRevisionCache(t *testing.T) {
	// compute counts its calls and reads a. read opens a snapshot.
	store, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	calls := 0
	compute := func(value int) func(context.Context, world.WorldState) (any, error) {
		return func(ctx context.Context, tx world.WorldState) (any, error) {
			calls++
			if _, err := tx.HasObject(ctx, "a"); err != nil {
				return nil, err
			}
			return value, nil
		}
	}
	read := func() world.Tx {
		tx, err := store.engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(tx.Discard)
		return tx
	}

	// One revision computes the value once.
	old := read()
	for range 3 {
		if got, err := cache.Get(ctx, old, "v", compute(5)); err != nil || got != 5 {
			t.Fatal(got, err)
		}
	}
	if calls != 1 {
		t.Fatal("a revision's value was computed", calls, "times")
	}

	// An unrelated write keeps the value. A write to a replaces the value,
	// for older readers too.
	seed(t, engine, "b")
	if got, _ := cache.Get(ctx, read(), "v", compute(6)); got != 5 || calls != 1 {
		t.Fatal("an unrelated revision recomputed the value", got, calls)
	}
	seed(t, engine, "a")
	current := read()
	if got, _ := cache.Get(ctx, current, "v", compute(7)); got != 7 {
		t.Fatal("a change to what the value read kept the old value", got)
	}
	if got, _ := cache.Get(ctx, old, "v", compute(4)); got != 7 || calls != 2 {
		t.Fatal("an older revision did not share the newest value", got, calls)
	}

	// A value expires at the time it asked to rerun at.
	expiring := func(ctx context.Context, _ world.WorldState) (any, error) {
		calls++
		world.RerunAt(ctx, time.Now())
		return calls, nil
	}
	first, _ := cache.Get(ctx, current, "expiring", expiring)
	if again, _ := cache.Get(ctx, current, "expiring", expiring); again == first {
		t.Fatal("a value outlived the time it asked to rerun at")
	}

	// A failure reaches its caller and is not kept.
	if _, err := cache.Get(ctx, current, "fails", func(context.Context, world.WorldState) (any, error) { return nil, errors.New("boom") }); err == nil {
		t.Fatal("a failure was not returned")
	}
	if got, err := cache.Get(ctx, current, "fails", compute(8)); err != nil || got != 8 {
		t.Fatal("a failure was cached", got, err)
	}

	// A World ahead of its cache does not repeatedly wake cache readers.
	lagging := &Cache{engine: engine}
	before, err := engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lagging.seqno.Store(before)

	// Publish a World revision without moving its watched cache.
	seed(t, engine, "ahead-of-cache")
	after, err := engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lagging.watched.Store(after)

	// Drive cache progress and deadline expiry without wall-clock sleeps.
	synctest.Test(t, func(t *testing.T) {
		// Sample before reading, then wait while the World is already ahead.
		change := lagging.NextChange()
		result := make(chan error, 1)
		go func() {
			result <- change.Wait(t.Context())
		}()
		synctest.Wait()
		if len(result) != 0 {
			t.Fatal("a lagging cache woke on the World's newer revision")
		}

		// Publishing the cache's actual advance wakes the same pending read.
		if err := lagging.Advance(t.Context(), after); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := <-result; err != nil {
			t.Fatal(err)
		}

		// A timer requests a reread. Cancellation still ends the
		// routine.
		change = lagging.NextChange()
		timed, end := context.WithTimeout(t.Context(), time.Second)
		defer end()
		if err := change.Wait(timed); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("deadline = %v", err)
		}
		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		if err := change.Wait(cancelled); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled wait = %v", err)
		}
	})
}

// TestRevisionCacheIndexedParts keeps a value built from a part across a write
// neither read, and drops both when the part's read changes: the index selects
// the outer value through the part's reads.
func TestRevisionCacheIndexedParts(t *testing.T) {
	// The outer value reads b and reuses the part, which reads a.
	store, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	calls := map[string]int{}
	part := func(ctx context.Context, tx world.WorldState) (any, error) {
		calls["part"]++
		return tx.HasObject(ctx, "a")
	}
	outer := func(ctx context.Context, tx world.WorldState) (any, error) {
		calls["outer"]++
		if _, err := tx.HasObject(ctx, "b"); err != nil {
			return nil, err
		}
		return cache.Get(ctx, tx, "part", part)
	}

	// get reads the value name at the newest revision.
	get := func(name string, compute func(context.Context, world.WorldState) (any, error)) any {
		tx, err := store.engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		got, err := cache.Get(ctx, tx, name, compute)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	// Cache the part first, so the outer value reuses it without reading a
	// itself. A write neither read keeps both values.
	get("part", part)
	get("outer", outer)
	seed(t, engine, "c")
	get("outer", outer)
	if calls["outer"] != 1 || calls["part"] != 1 {
		t.Fatal("an unrelated write recomputed", calls)
	}

	// A write the part read drops the outer value too.
	seed(t, engine, "a")
	if got := get("outer", outer); got != true || calls["outer"] != 2 || calls["part"] != 2 {
		t.Fatal("a write to the part's read kept a value", got, calls)
	}
}

// TestRevisionCacheComputingAcrossRevisions computes a value while the World
// moves on: a reader at the newer revision shares it when the changes left its
// reads alone, and computes its own when they touched them.
func TestRevisionCacheComputingAcrossRevisions(t *testing.T) {
	// compute reads readKey, holding until release closes.
	store, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	read := func() world.Tx {
		tx, err := store.engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(tx.Discard)
		return tx
	}
	var calls atomic.Int32
	readKey := "a"
	held := func(started, release chan struct{}) func(context.Context, world.WorldState) (any, error) {
		key := readKey
		return func(ctx context.Context, tx world.WorldState) (any, error) {
			n := calls.Add(1)
			if _, err := tx.HasObject(ctx, key); err != nil {
				return nil, err
			}
			if started != nil {
				close(started)
				<-release
			}
			return n, nil
		}
	}

	// A wanted name is one a reader asked for through Recent first: the
	// build a change passes is then its last built value, which a newer
	// reader accepting its revision takes instead of building another.
	for _, tc := range []struct{ touch, wanted bool }{{false, false}, {true, false}, {true, true}} {
		// Start a computation at the current revision and hold it.
		touch := tc.touch
		name := "v" + strconv.FormatBool(touch) + strconv.FormatBool(tc.wanted)
		readKey = "a-" + name
		calls.Store(0)
		started, release := make(chan struct{}), make(chan struct{})
		first := make(chan any, 1)
		old := read()
		oldSeqno, err := old.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if tc.wanted {
			if _, _, ok := cache.Recent(ctx, oldSeqno, 0, name, held(nil, nil)); ok {
				t.Fatal("recent answered a name never built")
			}
		}
		go func() {
			value, err := cache.Get(ctx, old, name, held(started, release))
			if err != nil {
				t.Error(err)
			}
			first <- value
		}()
		<-started

		// Move the World on, touching a or not, and read at the new
		// revision while the first computation still runs.
		key := "unrelated-" + name
		if touch {
			key = readKey
		}
		seed(t, engine, key)
		second := make(chan any, 1)
		newer := read()
		go func() {
			value, err := cache.Get(WithFloor(ctx, oldSeqno), newer, name, held(nil, nil))
			if err != nil {
				t.Error(err)
			}
			second <- value
		}()

		// Once the newer reader moved the cache past the first computation,
		// release it: the newer reader shares it only when a was left alone.
		seqno, err := newer.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			cache.mtx.Lock()
			caught := cache.seqno.Load() >= seqno
			cache.mtx.Unlock()
			if caught {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the newer reader never moved the cache")
			}
		}
		close(release)
		if got := <-first; got != int32(1) {
			t.Fatal("the first reader got", got)
		}
		got := <-second
		if want := int32(1); !touch && (got != want || calls.Load() != 1) {
			t.Fatal("an untouched value was not shared:", got, calls.Load())
		}
		if touch && !tc.wanted && (got != int32(2) || calls.Load() != 2) {
			t.Fatal("a touched value was shared at the newer revision:", got, calls.Load())
		}
		if !tc.wanted {
			continue
		}
		if got != int32(1) {
			t.Fatal("the newer reader built again instead of taking the last built value:", got)
		}

		// A reader whose floor the last built value misses, such as one
		// that must see its own write, still reads a current value.
		value, err := cache.Get(WithFloor(ctx, seqno), newer, name, held(nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		if value == int32(1) {
			t.Fatal("a reader above the last built value's revision got it")
		}
	}
}

// TestRevisionCachePartBehindHead reads a part while computing a value whose
// snapshot the cache moves past: the part comes from the value's own snapshot,
// without opening the newest revision, and is not kept for newer readers.
func TestRevisionCachePartBehindHead(t *testing.T) {
	// part reports whether c exists in the snapshot it reads.
	store, engine := readsStore(t)
	ctx := t.Context()
	opens := &countingEngine{Engine: engine}
	cache := &Cache{engine: opens}
	parts := 0
	part := func(ctx context.Context, tx world.WorldState) (any, error) {
		parts++
		return tx.HasObject(ctx, "c")
	}
	read := func() world.Tx {
		tx, err := store.engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(tx.Discard)
		return tx
	}

	// While the outer value computes before c, c is written and a newer
	// reader moves the cache past the outer snapshot.
	got, err := cache.Get(ctx, read(), "outer", func(ctx context.Context, tx world.WorldState) (any, error) {
		seed(t, engine, "c")
		if _, err := cache.Get(ctx, read(), "newer", func(context.Context, world.WorldState) (any, error) { return 0, nil }); err != nil {
			return nil, err
		}
		return cache.Get(ctx, tx, "part", part)
	})
	if err != nil || got != false {
		t.Fatal("the part did not come from the outer snapshot", got, err)
	}
	if opens.opened.Load() != 0 {
		t.Fatal("the part opened", opens.opened.Load(), "transactions")
	}

	// A reader at the newest revision computes the part again.
	if got, err := cache.Get(ctx, read(), "part", part); err != nil || got != true || parts != 2 {
		t.Fatal("the outer snapshot's part was kept", got, err, parts)
	}

	// A part computed behind the cache whose reads the changes since left
	// alone is kept: the next reader shares it. The cache reads changes
	// from the engine itself, which reports what changed.
	cache = &Cache{engine: engine}
	untouched := 0
	other := func(ctx context.Context, tx world.WorldState) (any, error) {
		untouched++
		return tx.HasObject(ctx, "d")
	}
	if _, err := cache.Get(ctx, read(), "outer-2", func(ctx context.Context, tx world.WorldState) (any, error) {
		seed(t, engine, "e")
		if _, err := cache.Get(ctx, read(), "newer-2", func(context.Context, world.WorldState) (any, error) { return 0, nil }); err != nil {
			return nil, err
		}
		return cache.Get(ctx, tx, "other", other)
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := cache.Get(ctx, read(), "other", other); err != nil || got != false || untouched != 1 {
		t.Fatal("an untouched part computed behind the cache was not kept", got, err, untouched)
	}
}

// TestRevisionCacheClaimantLeaves keeps one computation running for its
// waiters after the caller computing it leaves.
func TestRevisionCacheClaimantLeaves(t *testing.T) {
	// Open the snapshot shared by the claimant and its waiters.
	store, engine := readsStore(t)
	ctx := t.Context()
	opens := &countingEngine{Engine: engine}
	cache := &Cache{engine: opens}
	tx, err := store.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tx.Discard)

	// Hold the first computation until the test lets it finish.
	started := make(chan struct{})
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	var calls atomic.Int32
	compute := func(ctx context.Context, _ world.WorldState) (any, error) {
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
				return 5, nil
			case <-ctx.Done():
				t.Error("the computation ended with its claimant")
				return nil, ctx.Err()
			}
		}
		return 5, nil
	}

	// Claim the computation with a context the test can cancel.
	owner, cancel := context.WithCancel(ctx)
	defer cancel()
	ownerErr := make(chan error, 1)
	go func() {
		_, err := cache.Get(owner, tx, "v", compute)
		ownerErr <- err
	}()
	<-started

	// Waiters queue behind it, then its caller leaves.
	const waiters = 8
	results := make(chan any, waiters)
	for range waiters {
		go func() {
			got, err := cache.Get(ctx, tx, "v", compute)
			if err != nil {
				got = err
			}
			results <- got
		}()
	}
	time.Sleep(20 * time.Millisecond)
	cancel()
	time.Sleep(20 * time.Millisecond)
	select {
	case err := <-ownerErr:
		t.Fatal("the claimant returned before the computation ended", err)
	default:
	}

	// Finish the computation so the claimant can return its own error.
	finish()
	if err := <-ownerErr; !errors.Is(err, context.Canceled) {
		t.Fatal("the claimant got", err)
	}

	// The waiters share one computation and open no transaction.
	for range waiters {
		if got := <-results; got != 5 {
			t.Fatal("a waiter got", got)
		}
	}
	if calls.Load() != 1 || opens.opened.Load() != 0 {
		t.Fatal("computed", calls.Load(), "times and opened", opens.opened.Load(), "transactions")
	}
}

// TestRevisionCacheAbandoned cancels every reader of a shared value and checks
// that the computation ends and the next reader claims it again.
func TestRevisionCacheAbandoned(t *testing.T) {
	// Open the snapshot shared by the claimant and its waiters.
	store, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	tx, err := store.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tx.Discard)

	// Record the first computation's context so the test can watch it end.
	started := make(chan context.Context, 1)
	stop := make(chan struct{})
	defer close(stop)
	var calls atomic.Int32
	compute := func(ctx context.Context, _ world.WorldState) (any, error) {
		if calls.Add(1) != 1 {
			return 7, nil
		}
		started <- ctx
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-stop:
			return nil, context.Canceled
		}
	}

	// Claim the computation and take its entry once it is published.
	owner, cancelOwner := context.WithCancel(ctx)
	defer cancelOwner()
	ownerErr := make(chan error, 1)
	go func() {
		_, err := cache.Get(owner, tx, "v", compute)
		ownerErr <- err
	}()
	computation := <-started
	cache.mtx.Lock()
	entry := cache.entries["v"]
	cache.mtx.Unlock()

	// Wait for both readers to join the computation before cancelling them.
	var cancelWaiters [2]context.CancelFunc
	waiterErr := make(chan error, len(cancelWaiters))
	for i := range cancelWaiters {
		waiter, cancel := context.WithCancel(ctx)
		cancelWaiters[i] = cancel
		defer cancel()
		go func() {
			_, err := cache.Get(waiter, tx, "v", compute)
			waiterErr <- err
		}()
	}
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for entry.waiters.Load() != 3 {
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("the waiters did not join the computation")
		}
	}

	// The waiters return their own errors while the claimant still needs the value.
	for _, cancel := range cancelWaiters {
		cancel()
	}
	for range cancelWaiters {
		select {
		case err := <-waiterErr:
			if !errors.Is(err, context.Canceled) {
				t.Fatal("a leaving waiter got", err)
			}
		case <-deadline:
			t.Fatal("a leaving waiter did not return")
		}
	}
	if err := computation.Err(); err != nil {
		t.Fatal("the computation ended while the claimant was still waiting", err)
	}

	// The last departure cancels the computation and lets the claimant return.
	cancelOwner()
	select {
	case <-computation.Done():
	case <-deadline:
		t.Fatal("the computation did not end after every caller left")
	}
	select {
	case err := <-ownerErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("the claimant got", err)
		}
	case <-deadline:
		t.Fatal("the claimant did not return after the computation ended")
	}

	// The next reader claims a fresh computation at the same revision.
	if got, err := cache.Get(ctx, tx, "v", compute); err != nil || got != 7 {
		t.Fatal("the next reader got", got, err)
	}
	if calls.Load() != 2 {
		t.Fatal("computed", calls.Load(), "times")
	}
}

func TestRevisionCacheParts(t *testing.T) {
	// The composite reads b and the part, which reads partKey.
	store, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	partKey := "a"
	parts, composites := 0, 0
	part := func(ctx context.Context, tx world.WorldState) (any, error) {
		parts++
		return tx.HasObject(ctx, partKey)
	}
	composite := func(ctx context.Context, tx world.WorldState) (any, error) {
		composites++
		if _, err := tx.HasObject(ctx, "b"); err != nil {
			return nil, err
		}
		return cache.Get(ctx, tx, "part", part)
	}
	get := func(name string) any {
		t.Helper()
		tx, err := store.engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		compute := part
		if name == "composite" {
			compute = composite
		}
		value, err := cache.Get(ctx, tx, name, compute)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	expect := func(wantParts, wantComposites int) {
		t.Helper()
		get("composite")
		get("part")
		if parts != wantParts || composites != wantComposites {
			t.Fatal("computed the part", parts, "and the composite", composites, "times")
		}
	}

	// The composite records the part it reused.
	expect(1, 1)
	cache.mtx.Lock()
	recorded := len(cache.entries["composite"].parts)
	cache.mtx.Unlock()
	if recorded != 1 {
		t.Fatal("the composite recorded", recorded, "parts")
	}

	// An unrelated change keeps both values. A change to b keeps the part.
	// A change to a drops both values.
	seed(t, engine, "c")
	expect(1, 1)
	seed(t, engine, "b")
	expect(1, 2)
	seed(t, engine, "a")
	expect(2, 3)

	// A part computed again, apart from the composite, is checked itself:
	// the composite's untouched reads no longer cover it.
	cache.Forget("part")
	partKey = "d"
	expect(3, 3)
	seed(t, engine, "d")
	if get("part"); parts != 4 {
		t.Fatal("a change to a part computed apart from its composite kept it")
	}

	// A value reading a part through a facet survives a change to the part
	// that leaves its sub-key alone, and drops when the sub-key changes.
	facetCache := &Cache{engine: engine}
	table := map[string]int{"x": 1, "y": 1}
	partRuns, readerRuns := 0, map[string]int{}
	facetPart := func(ctx context.Context, tx world.WorldState) (any, error) {
		partRuns++
		for _, key := range []string{"f1", "f2", "f3"} {
			if _, err := tx.HasObject(ctx, key); err != nil {
				return nil, err
			}
		}
		return maps.Clone(table), nil
	}
	reader := func(key string) func(context.Context, world.WorldState) (any, error) {
		return func(ctx context.Context, tx world.WorldState) (any, error) {
			readerRuns[key]++
			value, err := facetCache.Get(ctx, tx, "facet-part", facetPart)
			if err != nil {
				return nil, err
			}
			facetCache.Facet(ctx, "facet-part", facetPart, func(previous, next any) bool {
				return previous.(map[string]int)[key] != next.(map[string]int)[key]
			})
			return value.(map[string]int)[key], nil
		}
	}
	readFacets := func() (int, int) {
		t.Helper()
		tx, err := store.engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		x, err := facetCache.Get(ctx, tx, "reader:x", reader("x"))
		if err != nil {
			t.Fatal(err)
		}
		y, err := facetCache.Get(ctx, tx, "reader:y", reader("y"))
		if err != nil {
			t.Fatal(err)
		}
		return x.(int), y.(int)
	}
	if x, y := readFacets(); x != 1 || y != 1 || partRuns != 1 {
		t.Fatal("first facet reads", x, y, partRuns)
	}
	table["x"] = 2
	seed(t, engine, "f1")
	if x, y := readFacets(); x != 2 || y != 1 || readerRuns["x"] != 2 || readerRuns["y"] != 1 || partRuns != 2 {
		t.Fatal("a change to x:", x, y, readerRuns, partRuns)
	}
	seed(t, engine, "f2")
	if x, y := readFacets(); x != 2 || y != 1 || readerRuns["x"] != 2 || readerRuns["y"] != 1 {
		t.Fatal("a change to neither key recomputed a reader", readerRuns)
	}
	table["y"] = 3
	seed(t, engine, "f3")
	if x, y := readFacets(); x != 2 || y != 3 || readerRuns["x"] != 2 || readerRuns["y"] != 2 {
		t.Fatal("a change to y:", x, y, readerRuns)
	}
}

func TestRevisionCacheFacetHolder(t *testing.T) {
	// The facet part reads the keys listed and serves the table. The reader
	// reads x through a facet. The holder reuses the reader.
	store, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	table, keys := map[string]int{"x": 1}, []string{"f1"}
	facetPart := func(ctx context.Context, tx world.WorldState) (any, error) {
		for _, key := range keys {
			if _, err := tx.HasObject(ctx, key); err != nil {
				return nil, err
			}
		}
		return maps.Clone(table), nil
	}
	reader := func(ctx context.Context, tx world.WorldState) (any, error) {
		value, err := cache.Get(ctx, tx, "facet-part", facetPart)
		if err != nil {
			return nil, err
		}
		cache.Facet(ctx, "facet-part", facetPart, func(previous, next any) bool {
			return previous.(map[string]int)["x"] != next.(map[string]int)["x"]
		})
		return value.(map[string]int)["x"], nil
	}
	holder := func(ctx context.Context, tx world.WorldState) (any, error) {
		return cache.Get(ctx, tx, "reader", reader)
	}

	// get reads the value name at the newest revision.
	get := func(name string, compute func(context.Context, world.WorldState) (any, error)) any {
		t.Helper()
		tx, err := store.engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		value, err := cache.Get(ctx, tx, name, compute)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}

	// Build each value apart, so none reads another's keys itself.
	get("facet-part", facetPart)
	get("reader", reader)
	if got := get("holder", holder); got != 1 {
		t.Fatal("first holder value", got)
	}

	// The part computed again now reads g, leaving x alone: the reader and
	// the holder stay, pointing at the newer part.
	keys = append(keys, "g")
	seed(t, engine, "f1")
	if got := get("holder", holder); got != 1 {
		t.Fatal("holder after f1", got)
	}

	// A write to g changes x: the holder drops with the reader.
	table["x"] = 5
	seed(t, engine, "g")
	if got := get("holder", holder); got != 5 {
		t.Fatal("a change to the newer part's read kept the holder", got)
	}
}

func TestRevisionCachePartsOtherWorld(t *testing.T) {
	// The composite reuses a value of a second cache.
	store, engine := readsStore(t)
	other, otherEngine := readsStore(t)
	ctx := t.Context()
	cache, otherCache := &Cache{engine: engine}, &Cache{engine: otherEngine}
	otherTx, err := other.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer otherTx.Discard()
	tx, err := store.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if _, err := cache.Get(ctx, tx, "composite", func(ctx context.Context, _ world.WorldState) (any, error) {
		return otherCache.Get(ctx, otherTx, "part", func(ctx context.Context, tx world.WorldState) (any, error) {
			return tx.HasObject(ctx, "a")
		})
	}); err != nil {
		t.Fatal(err)
	}

	// The second cache's value is not a part of the first's.
	cache.mtx.Lock()
	defer cache.mtx.Unlock()
	if parts := cache.entries["composite"].parts; len(parts) != 0 {
		t.Fatal("the composite recorded another World's value as a part")
	}
}

// countingEngine counts the transactions opened on its Engine.
type countingEngine struct {
	world.Engine
	opened atomic.Int64
	// held, when set, holds each change watch until it closes, as a slow
	// diff does.
	held atomic.Pointer[chan struct{}]
}

// NewTransaction counts the transaction and opens it on the Engine.
func (e *countingEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	e.opened.Add(1)

	return e.Engine.NewTransaction(ctx, write)
}

// WatchChanges forwards the Engine's change feed, which embedding the Engine
// interface alone would hide, once held lets it through.
func (e *countingEngine) WatchChanges(ctx context.Context, afterSeqno uint64, touches world.ChangeFilter, cb func(uint64, *world.ChangeSet) error) error {
	if held := e.held.Load(); held != nil {
		select {
		case <-*held:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return world.WatchTouchingChanges(ctx, e.Engine, afterSeqno, touches, cb)
}

func TestValuesAndViewsHoldTheirBlocks(t *testing.T) {
	// Start a World with one object and a cache over it, with holds on.
	block.EnableRefHolds()
	_, engine := readsStore(t)
	seed(t, engine, "a")
	ctx := t.Context()
	cache := &Cache{engine: engine}
	hasA := func(ctx context.Context, tx world.WorldState) (any, error) {
		return tx.HasObject(ctx, "a")
	}

	// A view evaluation holds the blocks it reads, and the cached value it
	// reuses holds its own, until the evaluation is replaced or the view
	// ends.
	stop := errors.New("stop")
	var viewHold *block.RefHold
	err := world.WatchView(ctx, engine, func(ctx context.Context, ws world.WorldState) error {
		viewHold = block.RefHoldFromContext(ctx)
		if _, err := cache.Get(ctx, ws, "has-a", hasA); err != nil {
			return err
		}
		if _, err := ws.HasObject(ctx, "a"); err != nil {
			return err
		}
		if viewHold.Len() == 0 {
			t.Error("view evaluation held none of the blocks it read")
		}
		if cache.entries["has-a"].blocks.Len() == 0 {
			t.Error("cached value held none of the blocks it read")
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if viewHold.Len() != 0 {
		t.Fatal("ended view still holds its blocks")
	}
}

// behindSnapshots opens n read snapshots at one revision, then moves the World
// and the cache past it, keeping a value of name at the newest revision: a
// read of name in those snapshots while computing another value is computed
// behind the cache.
func behindSnapshots(t *testing.T, name string, n int) (*Cache, world.Engine, []world.Tx) {
	t.Helper()
	store, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	read := func() world.Tx {
		tx, err := store.engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(tx.Discard)
		return tx
	}
	old := make([]world.Tx, n)
	for i := range old {
		old[i] = read()
	}
	seed(t, engine, "behind-"+name)
	if _, err := cache.Get(ctx, read(), name, func(context.Context, world.WorldState) (any, error) { return -1, nil }); err != nil {
		t.Fatal(err)
	}
	return cache, engine, old
}

// computingCtx marks ctx as computing another value of the cache, as a part
// read inside an outer value's computation is.
func computingCtx(ctx context.Context) context.Context {
	return context.WithValue(ctx, computingKey{}, true)
}

// TestRevisionCacheBehindShared has many callers read one part at one passed
// snapshot at once: they share one computation and its value.
func TestRevisionCacheBehindShared(t *testing.T) {
	const n = 16
	cache, _, old := behindSnapshots(t, "part", n)
	ctx := computingCtx(t.Context())
	var calls atomic.Int32
	release := make(chan struct{})
	compute := func(ctx context.Context, tx world.WorldState) (any, error) {
		calls.Add(1)
		<-release
		if _, err := tx.HasObject(ctx, "a"); err != nil {
			return nil, err
		}
		return &calls, nil
	}
	results := make(chan any, n)
	for i := range n {
		go func() {
			got, err := cache.Get(ctx, old[i], "part", compute)
			if err != nil {
				got = err
			}
			results <- got
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	for range n {
		if got := <-results; got != &calls {
			t.Fatal("a caller got", got)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("the part was computed", calls.Load(), "times")
	}
	if len(cache.behind) != 0 {
		t.Fatal("claims leaked:", len(cache.behind))
	}
}

// TestRevisionCacheBehindAbandoned checks that a shared part behind the cache
// keeps computing while any caller still waits for it.
func TestRevisionCacheBehindAbandoned(t *testing.T) {
	// Hold the first computation at a revision the cache passed.
	const waiters = 8
	cache, _, old := behindSnapshots(t, "part", waiters+1)
	ctx := computingCtx(t.Context())
	started := make(chan struct{})
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	var calls atomic.Int32
	compute := func(ctx context.Context, _ world.WorldState) (any, error) {
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
				return 5, nil
			case <-ctx.Done():
				t.Error("the computation ended with its claimant")
				return nil, ctx.Err()
			}
		}
		return 5, nil
	}

	// Claim the computation with a context the test can cancel.
	owner, cancel := context.WithCancel(ctx)
	defer cancel()
	ownerErr := make(chan error, 1)
	go func() {
		_, err := cache.Get(owner, old[0], "part", compute)
		ownerErr <- err
	}()
	<-started

	// Keep waiters on the same computation when its claimant leaves.
	results := make(chan any, waiters)
	for i := range waiters {
		go func() {
			got, err := cache.Get(ctx, old[i+1], "part", compute)
			if err != nil {
				got = err
			}
			results <- got
		}()
	}
	time.Sleep(20 * time.Millisecond)
	cancel()
	time.Sleep(20 * time.Millisecond)
	select {
	case err := <-ownerErr:
		t.Fatal("the claimant returned before the computation ended", err)
	default:
	}

	// Finish once for all readers and let the claimant return its own error.
	finish()
	if err := <-ownerErr; !errors.Is(err, context.Canceled) {
		t.Fatal("the claimant got", err)
	}
	for range waiters {
		if got := <-results; got != 5 {
			t.Fatal("a waiter got", got)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("computed", calls.Load(), "times")
	}

	// A waiter that leaves returns its own error while the computation it
	// waited on still runs.
	hold, holding := make(chan struct{}), make(chan struct{})
	finishHold := sync.OnceFunc(func() { close(hold) })
	defer finishHold()
	claimed := make(chan error, 1)
	go func() {
		_, err := cache.Get(ctx, old[0], "part", func(context.Context, world.WorldState) (any, error) {
			close(holding)
			<-hold
			return 0, nil
		})
		claimed <- err
	}()
	<-holding
	leaving, leave := context.WithCancel(ctx)
	defer leave()
	left := make(chan error, 1)
	go func() {
		_, err := cache.Get(leaving, old[1], "part", func(context.Context, world.WorldState) (any, error) {
			t.Error("a waiter computed the claimed value")
			return 0, nil
		})
		left <- err
	}()
	time.Sleep(20 * time.Millisecond)
	leave()
	select {
	case err := <-left:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("the leaving waiter got", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the leaving waiter did not return")
	}
	finishHold()
	if err := <-claimed; err != nil {
		t.Fatal(err)
	}
}

// TestRevisionCacheBehindError fails the shared computation of a part: each
// waiter retries it alone, as Get does, so a caller sees only its own
// compute's failure, at most one compute per caller, and none of it is kept.
func TestRevisionCacheBehindError(t *testing.T) {
	const n = 16
	cache, _, old := behindSnapshots(t, "part", n+1)
	ctx := computingCtx(t.Context())
	var calls atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	release := make(chan struct{})
	compute := func(context.Context, world.WorldState) (any, error) {
		call := calls.Add(1)
		if call == 1 {
			<-release
		}
		if fail.Load() {
			return nil, errors.New("boom " + strconv.Itoa(int(call)))
		}
		return 7, nil
	}
	errs := make(chan error, n)
	for i := range n {
		go func() {
			_, err := cache.Get(ctx, old[i], "part", compute)
			errs <- err
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)

	// Every caller fails with an error no other caller got: its own.
	seen := make(map[string]bool, n)
	for range n {
		err := <-errs
		if err == nil || seen[err.Error()] {
			t.Fatal("a caller got", err)
		}
		seen[err.Error()] = true
	}
	if got := calls.Load(); got > n {
		t.Fatal("the failing part was computed", got, "times for", n, "callers")
	}
	if len(cache.behind) != 0 {
		t.Fatal("claims leaked:", len(cache.behind))
	}

	// The failure is not kept: a later call computes again.
	fail.Store(false)
	before := calls.Load()
	if got, err := cache.Get(ctx, old[n], "part", compute); err != nil || got != 7 || calls.Load() != before+1 {
		t.Fatal("the failure was kept", got, err, calls.Load())
	}
}

// TestRevisionCacheBehindSnapshots reads one part at two passed snapshots at
// once: each computes its own.
func TestRevisionCacheBehindSnapshots(t *testing.T) {
	store, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	read := func() world.Tx {
		tx, err := store.engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(tx.Discard)
		return tx
	}
	first := read()
	seed(t, engine, "x")
	second := read()
	seed(t, engine, "y")
	if _, err := cache.Get(ctx, read(), "part", func(context.Context, world.WorldState) (any, error) { return -1, nil }); err != nil {
		t.Fatal(err)
	}

	// Each computation waits for the other to start: sharing would never
	// see both.
	var calls atomic.Int32
	both := make(chan struct{})
	compute := func(_ context.Context, tx world.WorldState) (any, error) {
		if calls.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(5 * time.Second):
			return nil, errors.New("the snapshots shared one computation")
		}
		return tx.GetSeqno(ctx)
	}
	cctx := computingCtx(ctx)
	results := make(chan any, 2)
	for _, tx := range []world.Tx{first, second} {
		go func() {
			got, err := cache.Get(cctx, tx, "part", compute)
			if err != nil {
				got = err
			}
			results <- got
		}()
	}
	a, b := <-results, <-results
	if _, ok := a.(error); ok {
		t.Fatal(a)
	}
	if _, ok := b.(error); ok {
		t.Fatal(b)
	}
	if a == b || calls.Load() != 2 {
		t.Fatal("the snapshots shared", a, b, calls.Load())
	}
}

// TestRevisionCacheBehindRecursive reads a part behind the cache from within
// its own computation: it computes alone instead of waiting on itself.
func TestRevisionCacheBehindRecursive(t *testing.T) {
	cache, _, old := behindSnapshots(t, "part", 1)
	ctx := computingCtx(t.Context())
	var calls atomic.Int32
	var compute func(context.Context, world.WorldState) (any, error)
	compute = func(ctx context.Context, tx world.WorldState) (any, error) {
		if calls.Add(1) == 1 {
			return cache.Get(ctx, tx, "part", compute)
		}
		return 3, nil
	}
	done := make(chan any, 1)
	go func() {
		got, err := cache.Get(ctx, old[0], "part", compute)
		if err != nil {
			got = err
		}
		done <- got
	}()
	select {
	case got := <-done:
		if got != 3 || calls.Load() != 2 {
			t.Fatal("the recursive part got", got, calls.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a part read from its own computation waited on itself")
	}
}

// TestViewWaitsOnFacetedValue runs two views over one recorded change stream:
// one reads a player's value, which reads a shared summary by facet, and one
// reads the summary itself. Changes to other players' entries rerun only the
// second. A change to the player's entry reruns both, with the same answer.
func TestViewWaitsOnFacetedValue(t *testing.T) {
	// Start storage for a World whose caller publishes exact change summaries.
	// An Authority may publish before admission confirms a summary, requiring
	// Unknown coverage that correctly retires every cached value.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tb, err := db_testbed.NewTestbed(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Create the recorded World root and retain its cursor through engine close.
	base, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(base.Release)
	btx, bcs := base.BuildTransaction(nil)
	bcs.SetBlock(world_block.NewWorld(world_block.NewestWorldFormat, false), true)
	root, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	base.SetRootRef(root)

	// Publish directly so facet filtering is tested with exact transition data.
	engine, err := world_block.NewEngine(ctx, tb.Logger, base, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	cache := &Cache{engine: engine}
	after, err := engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cache.Follow(after)
	defer cache.Unfollow()
	go func() {
		_ = world.WatchChanges(ctx, engine, after, func(seqno uint64, _ *world.ChangeSet) error {
			cache.Follow(seqno)
			return nil
		})
	}()

	// The summary reads the key of every membership change, and serves the
	// table of lobbies by player. The player's value reads its own entry by
	// facet.
	var mtx sync.Mutex
	table := map[string]int{"a": 0, "b": 0}
	keys := []string{"member-b-0", "member-b-1", "member-b-2", "member-a-0"}
	summary := func(ctx context.Context, tx world.WorldState) (any, error) {
		mtx.Lock()
		value := maps.Clone(table)
		mtx.Unlock()
		for _, key := range keys {
			if _, err := tx.HasObject(ctx, key); err != nil {
				return nil, err
			}
		}
		return value, nil
	}
	player := func(ctx context.Context, tx world.WorldState) (any, error) {
		value, err := cache.Get(ctx, tx, "summary", summary)
		if err != nil {
			return nil, err
		}
		cache.Facet(ctx, "summary", summary, func(previous, next any) bool {
			return previous.(map[string]int)["a"] != next.(map[string]int)["a"]
		})
		return value.(map[string]int)["a"], nil
	}

	// Each view reports the revision and answer of every evaluation.
	type run struct {
		seqno uint64
		lobby int
	}
	watch := func(read func(ctx context.Context, ws world.WorldState) (int, error)) <-chan run {
		runs := make(chan run, 16)
		go func() {
			_ = world.WatchView(ctx, engine, func(ctx context.Context, ws world.WorldState) error {
				seqno, err := ws.GetSeqno(ctx)
				if err != nil {
					return err
				}
				lobby, err := read(ctx, ws)
				if err != nil {
					return err
				}
				runs <- run{seqno, lobby}
				return nil
			})
		}()
		return runs
	}
	faceted := watch(func(ctx context.Context, ws world.WorldState) (int, error) {
		value, err := cache.Get(ctx, ws, "player:a", player)
		if err != nil {
			return 0, err
		}
		return value.(int), nil
	})
	full := watch(func(ctx context.Context, ws world.WorldState) (int, error) {
		value, err := cache.Get(ctx, ws, "summary", summary)
		if err != nil {
			return 0, err
		}
		return value.(map[string]int)["a"], nil
	})
	next := func(runs <-chan run, what string) run {
		t.Helper()
		select {
		case r := <-runs:
			return r
		case <-time.After(10 * time.Second):
			t.Fatal("no evaluation of the", what, "view")
			return run{}
		}
	}
	next(faceted, "faceted")
	next(full, "full")

	// change moves player's lobby and commits a key the summary reads, then
	// waits for the full view and the cache to pass the commit.
	change := func(player string, i int) uint64 {
		t.Helper()
		mtx.Lock()
		table[player]++
		mtx.Unlock()
		seed(t, engine, "member-"+player+"-"+strconv.Itoa(i))
		seqno, err := engine.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for r := next(full, "full"); r.seqno < seqno; r = next(full, "full") {
		}
		if _, err := cache.Head(ctx, seqno); err != nil {
			t.Fatal(err)
		}
		return seqno
	}

	// Other players' changes leave the faceted view waiting, its value kept.
	cache.mtx.Lock()
	kept := cache.entries["player:a"]
	cache.mtx.Unlock()
	for i := range 3 {
		change("b", i)
	}
	cache.mtx.Lock()
	still := cache.entries["player:a"] == kept && kept.retired != nil && kept.retired.Err() == nil
	cache.mtx.Unlock()
	if !still {
		t.Fatal("a change to another player's entry retired the faceted value")
	}

	// The player's own change reruns it once, with the full view's answer.
	seqno := change("a", 0)
	r := next(faceted, "faceted")
	if r.seqno < seqno || r.lobby != 1 {
		t.Fatal("faceted view after the player's change", r)
	}
	select {
	case r := <-faceted:
		t.Fatal("faceted view ran again", r)
	default:
	}
}

// TestWaiterLendsItsColdReadSlot gives one admission slot to view B, which
// then waits on a shared value that view A, holding no slot, is computing.
// A's computation needs a cold read, so it waits at the gate: B must lend its
// slot back while it waits, or neither ever finishes.
func TestWaiterLendsItsColdReadSlot(t *testing.T) {
	// One slot, held by B's first cold read.
	store, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	tx, err := store.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tx.Discard)
	admission := viewstream.NewAdmission(1, 1, 0, 0, nil)
	ticketA, ticketB := admission.Ticket(), admission.Ticket()
	defer ticketA.Close()
	defer ticketB.Close()
	if err := ticketB.EnterCold(ctx); err != nil {
		t.Fatal(err)
	}

	// A claims the value, then waits at the gate inside its computation.
	started := make(chan struct{})
	ctxA := block.WithColdReadGate(ctx, ticketA)
	aDone := make(chan error, 1)
	go func() {
		_, err := cache.Get(ctxA, tx, "shared", func(ctx context.Context, _ world.WorldState) (any, error) {
			close(started)
			if err := ticketA.EnterCold(ctx); err != nil {
				return nil, err
			}
			return 7, nil
		})
		aDone <- err
	}()
	<-started

	// B waits on A's computation and gets its value.
	waitCtx, cancel := context.WithTimeout(block.WithColdReadGate(ctx, ticketB), 5*time.Second)
	defer cancel()
	got, err := cache.Get(waitCtx, tx, "shared", func(context.Context, world.WorldState) (any, error) {
		return nil, errors.New("the waiter computed")
	})
	if err != nil || got != 7 {
		t.Fatalf("B got %v, %v: it held its slot while waiting on A", got, err)
	}
	if err := <-aDone; err != nil {
		t.Fatal(err)
	}
}

// TestKeptValueReleasesCallerContext proves a value the cache keeps holds no
// context of the caller that computed it. A part computed inside another
// value's computation would otherwise keep that computation's context, with
// every part it collected, for as long as the part stays cached: each kept
// part pinned one generation of a large value read beside it.
func TestKeptValueReleasesCallerContext(t *testing.T) {
	// Compute a composite, and the part it reads, under a context that
	// carries a value only the caller holds.
	store, engine := readsStore(t)
	cache := &Cache{engine: engine}
	seed(t, engine, "a")
	released := make(chan struct{})
	computeUnder := func() {
		type callerKey struct{}
		held := new([1 << 16]byte)
		runtime.AddCleanup(held, func(ch chan struct{}) { close(ch) }, released)
		ctx := context.WithValue(t.Context(), callerKey{}, held)
		tx, err := store.engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		part := func(ctx context.Context, tx world.WorldState) (any, error) {
			return tx.HasObject(ctx, "a")
		}
		composite := func(ctx context.Context, tx world.WorldState) (any, error) {
			return cache.Get(ctx, tx, "part", part)
		}
		if _, err := cache.Get(ctx, tx, "composite", composite); err != nil {
			t.Fatal(err)
		}
	}
	computeUnder()

	// Drop the composite. The part stays kept, and the caller's value goes.
	cache.Forget("composite")
	for range 20 {
		runtime.GC()
		select {
		case <-released:
			cache.mtx.Lock()
			kept := cache.entries["part"] != nil
			cache.mtx.Unlock()
			if !kept {
				t.Fatal("the part was not kept")
			}
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatal("a kept part holds the context of the caller that computed it")
}

// TestKeptValueReleaseAndCancellationEdgeCases verifies that caller context
// release preserves cancellation across one departing waiter, last departure,
// computation failure, late waiters and subsequent claims.
func TestKeptValueReleaseAndCancellationEdgeCases(t *testing.T) {
	// Open a snapshot shared across the lifecycle subcases.
	store, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	seed(t, engine, "a")
	tx, err := store.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tx.Discard)

	// Verify one departing waiter leaves the computation running and the
	// finished entry releases the claimant's context.
	releasedSuccess := make(chan struct{})
	func() {
		type callerKey struct{}
		held := new([1 << 14]byte)
		runtime.AddCleanup(held, func(ch chan struct{}) { close(ch) }, releasedSuccess)
		claimCtx := context.WithValue(ctx, callerKey{}, held)
		started := make(chan struct{})
		proceed := make(chan struct{})
		claimDone := make(chan error, 1)
		go func() {
			_, err := cache.Get(claimCtx, tx, "dep-waiter", func(ctx context.Context, _ world.WorldState) (any, error) {
				close(started)
				select {
				case <-proceed:
					return "ok", nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
			claimDone <- err
		}()
		<-started

		waiterCtx, cancelWaiter := context.WithCancel(ctx)
		waiterDone := make(chan error, 1)
		go func() {
			_, err := cache.Get(waiterCtx, tx, "dep-waiter", func(context.Context, world.WorldState) (any, error) {
				return nil, errors.New("waiter should not compute")
			})
			waiterDone <- err
		}()

		cache.mtx.Lock()
		entry := cache.entries["dep-waiter"]
		cache.mtx.Unlock()
		deadline := time.After(5 * time.Second)
		for entry.waiters.Load() < 2 {
			select {
			case <-deadline:
				t.Fatal("waiter did not join dep-waiter")
			case <-time.After(time.Millisecond):
			}
		}

		cancelWaiter()
		if err := <-waiterDone; !errors.Is(err, context.Canceled) {
			t.Fatalf("departing waiter got %v, want context.Canceled", err)
		}
		close(proceed)
		if err := <-claimDone; err != nil {
			t.Fatalf("claimant failed after waiter left: %v", err)
		}
	}()
	for range 20 {
		runtime.GC()
		select {
		case <-releasedSuccess:
			goto failureCase
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatal("dep-waiter retained claimant context after completion")

failureCase:
	// Verify a non-cancellation failure releases the claimant's context and
	// allows a subsequent read to succeed.
	releasedFail := make(chan struct{})
	wantErr := errors.New("boom")
	func() {
		type callerKey struct{}
		held := new([1 << 14]byte)
		runtime.AddCleanup(held, func(ch chan struct{}) { close(ch) }, releasedFail)
		failCtx := context.WithValue(ctx, callerKey{}, held)
		_, err := cache.Get(failCtx, tx, "fail-then-ok", func(context.Context, world.WorldState) (any, error) {
			return nil, wantErr
		})
		if !errors.Is(err, wantErr) {
			t.Fatalf("failed Get returned %v, want %v", err, wantErr)
		}
	}()
	for range 20 {
		runtime.GC()
		select {
		case <-releasedFail:
			goto retryAfterFail
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatal("failed computation retained claimant context")

retryAfterFail:
	// Verify a subsequent read after failure succeeds and caches the value.
	got, err := cache.Get(ctx, tx, "fail-then-ok", func(context.Context, world.WorldState) (any, error) {
		return "recovered", nil
	})
	if err != nil || got != "recovered" {
		t.Fatalf("subsequent read after failure got %v, %v", got, err)
	}

	// Verify a late waiter racing with completion sees no panic or race.
	for range 32 {
		key := fmt.Sprintf("late-waiter-%d", time.Now().UnixNano())
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = cache.Get(ctx, tx, key, func(context.Context, world.WorldState) (any, error) {
				return 42, nil
			})
		}()
		go func() {
			defer wg.Done()
			_, _ = cache.Get(ctx, tx, key, func(context.Context, world.WorldState) (any, error) {
				return 42, nil
			})
		}()
		wg.Wait()
	}
}

// TestViewCacheWatchesReleaseOldSnapshots exercises 1,000 and 2,000 watchers
// over repeated writes, verifies that holding one old snapshot keeps it alive
// while releasing it allows collection without flushing the cache, and leaves
// only the current generation resident.
func TestViewCacheWatchesReleaseOldSnapshots(t *testing.T) {
	for _, watchCount := range []int{1000, 2000} {
		t.Run(fmt.Sprintf("watches=%d", watchCount), func(t *testing.T) {
			// Seed a World with a shared board object.
			_, engine := readsStore(t)
			ctx := t.Context()
			cache := &Cache{engine: engine}
			seed(t, engine, "board")
			touchBoard := func() {
				tx, err := engine.NewTransaction(ctx, true)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Discard()
				if _, err := tx.DeleteObject(ctx, "board"); err != nil {
					t.Fatal(err)
				}
				obj, err := tx.CreateObject(ctx, "board", nil)
				if err != nil {
					t.Fatal(err)
				}
				world.ReleaseObjectState(obj)
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}

			// Track live board generations via cleanups.
			type boardSnapshot struct {
				seqno uint64
			}
			var live atomic.Int64
			boardCompute := func(ctx context.Context, tx world.WorldState) (any, error) {
				if _, err := tx.HasObject(ctx, "board"); err != nil {
					return nil, err
				}
				seqno, err := tx.GetSeqno(ctx)
				if err != nil {
					return nil, err
				}
				snap := &boardSnapshot{seqno: seqno}
				live.Add(1)
				runtime.AddCleanup(snap, func(counter *atomic.Int64) { counter.Add(-1) }, &live)
				return snap, nil
			}

			// Warm all watchers at the initial revision and pin one old snapshot.
			var held *boardSnapshot
			runWatches := func(rev int) {
				tx, err := engine.NewTransaction(ctx, false)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Discard()
				wantSeqno, err := tx.GetSeqno(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for w := range watchCount {
					name := fmt.Sprintf("watch:%d", w)
					val, err := cache.Get(ctx, tx, name, func(ctx context.Context, tx world.WorldState) (any, error) {
						b, err := cache.Get(ctx, tx, "board", boardCompute)
						if err != nil {
							return nil, err
						}
						cache.Facet(ctx, "board", boardCompute, func(prev, next any) bool {
							return prev.(*boardSnapshot).seqno != next.(*boardSnapshot).seqno
						})
						// Read a new per-revision part inside the composite so
						// pre-fix abandon contexts would pin the old board.
						partKey := fmt.Sprintf("player:%d:%d", rev, w%8)
						if _, err := cache.Get(ctx, tx, partKey, func(context.Context, world.WorldState) (any, error) {
							return partKey, nil
						}); err != nil {
							return nil, err
						}
						return b, nil
					})
					if err != nil {
						t.Fatal(err)
					}
					snap := val.(*boardSnapshot)
					if snap.seqno != wantSeqno {
						t.Fatalf("watch %d rev %d got seqno %d, want %d", w, rev, snap.seqno, wantSeqno)
					}
					if rev == 0 && w == 0 {
						held = snap
					}
				}
			}
			runWatches(0)

			// Advance the board across 12 writes while holding the rev-0 snapshot.
			for rev := 1; rev <= 12; rev++ {
				touchBoard()
				runWatches(rev)
			}

			// While held is pinned, at most two generations stay live (held + current).
			for range 20 {
				runtime.GC()
				if live.Load() <= 2 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if got := live.Load(); got > 2 {
				t.Fatalf("with one held snapshot, %d generations remained live (want <= 2)", got)
			}
			runtime.KeepAlive(held)

			// Release the held snapshot without flushing the cache and verify one
			// generation remains.
			held = nil
			for range 20 {
				runtime.GC()
				if live.Load() == 1 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if got := live.Load(); got != 1 {
				t.Fatalf("after releasing held snapshot, %d generations remained live (want 1)", got)
			}
			runtime.KeepAlive(cache)
		})
	}
}

// TestBehindValueReleasesCallerContext verifies that a value computed behind
// the cache's current revision and kept at head releases the caller's context.
func TestBehindValueReleasesCallerContext(t *testing.T) {
	// Open a snapshot at the initial revision before advancing the head.
	store, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	seed(t, engine, "a")
	behindTx, err := store.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer behindTx.Discard()

	// Advance the cache on an unrelated object so the behind entry stays valid.
	seed(t, engine, "unrelated")
	headSeqno, err := engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Advance(ctx, headSeqno); err != nil {
		t.Fatal(err)
	}

	// Compute a value through computeBehind under a context carrying a caller
	// allocation.
	released := make(chan struct{})
	func() {
		// Attach a tracked allocation to the behind caller context.
		type callerKey struct{}
		held := new([1 << 16]byte)
		runtime.AddCleanup(held, func(ch chan struct{}) { close(ch) }, released)
		callCtx := context.WithValue(ctx, callerKey{}, held)
		got, err := cache.Get(callCtx, behindTx, "behind-part", func(ctx context.Context, tx world.WorldState) (any, error) {
			return tx.HasObject(ctx, "a")
		})
		if err != nil || got != true {
			t.Fatalf("behind Get returned %v, %v", got, err)
		}
	}()

	// Verify GC collects the caller allocation while the cache keeps the entry.

	for range 20 {
		runtime.GC()
		select {
		case <-released:
			cache.mtx.Lock()
			kept := cache.entries["behind-part"] != nil
			cache.mtx.Unlock()
			if !kept {
				t.Fatal("the behind-computed value was not kept")
			}
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatal("a kept value computed behind the cache holds its caller's context")
}
