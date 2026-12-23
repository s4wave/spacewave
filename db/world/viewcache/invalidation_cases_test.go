package viewcache

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
)

// invalidationCase is one shape of readers a catch-up passes over.
type invalidationCase struct {
	// name labels the case.
	name string
	// parts counts the facet parts no write touches, and readers the
	// readers of each.
	parts, readers int
	// shared counts the readers of the written part whose facet reports no
	// difference. Four more readers of it report one.
	shared int
}

// invalidationCost is what one catch-up cost, as the median of its rounds.
type invalidationCost struct {
	p50, p99    time.Duration
	lockWait    time.Duration
	mallocs     uint64
	candidates  int
	comparisons int64
}

// TestInvalidationCostFollowsAffectedReaders measures a catch-up over one
// write to a facet part that four readers see change, while the readers it
// leaves alone double in three ways: more readers of one untouched part, more
// untouched parts, and more readers of the written part whose facet reports no
// difference. It checks the wake set in each, and that the index candidates
// and allocations grow with none of them.
func TestInvalidationCostFollowsAffectedReaders(t *testing.T) {
	const affected = 4
	cases := map[string]func(n int) invalidationCase{
		"unrelated-readers": func(n int) invalidationCase { return invalidationCase{parts: 1, readers: n} },
		"unrelated-parts":   func(n int) invalidationCase { return invalidationCase{parts: n, readers: 1} },
		"shared-part":       func(n int) invalidationCase { return invalidationCase{shared: n} },
	}
	for _, name := range []string{"unrelated-readers", "unrelated-parts", "shared-part"} {
		var costs []invalidationCost
		sizes := []int{1000, 2000, 4000}
		for _, n := range sizes {
			tc := cases[name](n)
			tc.name = fmt.Sprintf("%s/%d", name, n)
			t.Run(tc.name, func(t *testing.T) {
				cost := measureInvalidation(t, tc, affected)
				costs = append(costs, cost)
				t.Logf("%s advance_p50=%v advance_p99=%v lock_wait_max=%v mallocs=%d candidates=%d comparisons=%d",
					tc.name, cost.p50, cost.p99, cost.lockWait, cost.mallocs, cost.candidates, cost.comparisons)
			})
		}
		if len(costs) != len(sizes) {
			continue
		}

		// The counted work must not follow the readers left alone. A reader
		// of the written part answers one comparison, since only its facet
		// can say whether the part changed for it, and costs nothing else.
		first, last := costs[0], costs[len(costs)-1]
		compared := int64(affected)
		if name == "shared-part" {
			compared += int64(sizes[len(sizes)-1])
		}
		if last.candidates > first.candidates || last.comparisons > compared {
			t.Errorf("%s: candidates %d to %d and comparisons %d to %d, over %d, grew with unaffected readers",
				name, first.candidates, last.candidates, first.comparisons, last.comparisons, compared)
		}
		if last.mallocs > 2*first.mallocs+64 {
			t.Errorf("%s: allocations %d to %d grew with unaffected readers", name, first.mallocs, last.mallocs)
		}
	}
}

// measureInvalidation builds tc's readers and returns the cost of a catch-up
// over one write to the active part.
func measureInvalidation(t *testing.T, tc invalidationCase, affected int) invalidationCost {
	// Seed the written key and one key per untouched part in one commit.
	_, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	seedKeys := make([]string, 0, tc.parts+1)
	seedKeys = append(seedKeys, "active")
	for p := range tc.parts {
		seedKeys = append(seedKeys, fmt.Sprintf("quiet:%d", p))
	}
	seedBatch(t, engine, seedKeys)
	partOf := func(key string) func(context.Context, world.WorldState) (any, error) {
		return func(ctx context.Context, tx world.WorldState) (any, error) {
			if _, err := tx.HasObject(ctx, key); err != nil {
				return nil, err
			}
			return tx.GetSeqno(ctx)
		}
	}

	// read keeps a reader of the named part whose facet answers differs.
	var comparisons atomic.Int64
	read := func(tx world.WorldState, reader, part, key string, differs bool) {
		t.Helper()
		compute := partOf(key)
		if _, err := cache.Get(ctx, tx, reader, func(ctx context.Context, tx world.WorldState) (any, error) {
			v, err := cache.Get(ctx, tx, part, compute)
			if err != nil {
				return nil, err
			}
			cache.Facet(ctx, part, compute, func(_, _ any) bool {
				comparisons.Add(1)
				return differs
			})
			return v, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	readAll := func(prefix string, n int, part, key string, differs bool) {
		t.Helper()
		tx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		for r := range n {
			read(tx, fmt.Sprintf("%s:%d", prefix, r), part, key, differs)
		}
	}
	for p := range tc.parts {
		readAll(fmt.Sprintf("quiet:%d", p), tc.readers, fmt.Sprintf("part:quiet:%d", p), fmt.Sprintf("quiet:%d", p), true)
	}
	readAll("same", tc.shared, "part:active", "active", false)
	readAll("differs", affected, "part:active", "active", true)
	kept := func(prefix string, n int) int {
		cache.mtx.Lock()
		defer cache.mtx.Unlock()
		count := 0
		for r := range n {
			if cache.entries[fmt.Sprintf("%s:%d", prefix, r)] != nil {
				count++
			}
		}
		return count
	}

	// Write the active part's key and catch up, 30 times, without a
	// concurrent lock-wait probe competing for scheduling during MemStats.
	const rounds = 30
	durs := make([]time.Duration, 0, rounds)
	mallocs := make([]uint64, 0, rounds)
	counts := make([]int64, 0, rounds)
	candidates := 0
	for range rounds {
		seqno := rewrite(t, engine, "active")
		cache.mtx.Lock()
		accepted, tested := cache.index.Candidates(&world.ChangeSet{Keys: []string{"active"}})
		cache.mtx.Unlock()
		candidates = len(accepted) + len(tested)
		comparisons.Store(0)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		started := time.Now()
		if err := cache.Advance(ctx, seqno); err != nil {
			t.Fatal(err)
		}
		durs = append(durs, time.Since(started))
		runtime.ReadMemStats(&after)
		mallocs = append(mallocs, after.Mallocs-before.Mallocs)
		counts = append(counts, comparisons.Load())

		// Only the readers whose facet differs wake.
		if got := kept("differs", affected); got != 0 {
			t.Fatalf("%d readers whose facet differs were kept", got)
		}
		if got := kept("same", tc.shared); got != tc.shared {
			t.Fatalf("kept %d of %d readers whose facet held", got, tc.shared)
		}
		for p := range min(tc.parts, 8) {
			if got := kept(fmt.Sprintf("quiet:%d", p), tc.readers); got != tc.readers {
				t.Fatalf("kept %d of %d readers of untouched part %d", got, tc.readers, p)
			}
		}
		readAll("differs", affected, "part:active", "active", true)
	}

	// Time a reader of the cache's lock beside one catch-up after allocations
	// have been measured.
	var waited atomic.Int64
	stop := make(chan struct{})
	probed := make(chan struct{})
	go func() {
		defer close(probed)
		for {
			select {
			case <-stop:
				return
			default:
			}
			started := time.Now()
			cache.mtx.Lock()
			cache.mtx.Unlock() //nolint:staticcheck // the probe only times the wait.
			if wait := time.Since(started); int64(wait) > waited.Load() {
				waited.Store(int64(wait))
			}
			runtime.Gosched()
		}
	}()
	seqno := rewrite(t, engine, "active")
	if err := cache.Advance(ctx, seqno); err != nil {
		t.Fatal(err)
	}
	close(stop)
	<-probed

	// A reader kept across the writes reads the part's newest value.
	if tc.shared != 0 {
		tx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		want, err := tx.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got, err := cache.Get(ctx, tx, "part:active", func(context.Context, world.WorldState) (any, error) {
			return nil, fmt.Errorf("the refreshed part should be cached")
		})
		if err != nil || got.(uint64) != want {
			t.Fatalf("refreshed part = %v (%v), want %d", got, err, want)
		}
	}

	// Forgetting every reader empties the reverse maps.
	forget := func(prefix string, n int) {
		for r := range n {
			cache.Forget(fmt.Sprintf("%s:%d", prefix, r))
		}
	}
	for p := range tc.parts {
		forget(fmt.Sprintf("quiet:%d", p), tc.readers)
	}
	forget("same", tc.shared)
	forget("differs", affected)
	cache.mtx.Lock()
	facetHolders, partHolders := len(cache.facetHolders), len(cache.partHolders)
	cache.mtx.Unlock()
	if facetHolders != 0 || partHolders != 0 {
		t.Fatalf("after forgetting every reader, facetHolders=%d partHolders=%d", facetHolders, partHolders)
	}

	slices.Sort(durs)
	slices.Sort(mallocs)
	slices.Sort(counts)
	return invalidationCost{
		p50: durs[rounds/2], p99: durs[rounds-1], lockWait: time.Duration(waited.Load()),
		mallocs: mallocs[rounds/2], candidates: candidates, comparisons: counts[rounds/2],
	}
}

// seedBatch creates every key in keys in a single transaction.
func seedBatch(t *testing.T, engine world.Engine, keys []string) {
	// Commit all seed objects together so large-part fixtures stay fast.
	t.Helper()
	ctx := t.Context()
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for _, key := range keys {
		obj, err := tx.CreateObject(ctx, key, nil)
		if err != nil {
			t.Fatal(err)
		}
		world.ReleaseObjectState(obj)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// rewrite replaces the object at key and returns the World's revision.
func rewrite(t *testing.T, engine world.Engine, key string) uint64 {
	t.Helper()
	ctx := t.Context()
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if _, err := tx.DeleteObject(ctx, key); err != nil {
		t.Fatal(err)
	}
	obj, err := tx.CreateObject(ctx, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	world.ReleaseObjectState(obj)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	seqno, err := engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return seqno
}

// TestFacetHoldersDropWithParts checks the values the index holds by their own
// reads alone: each must drop when a part it was built from leaves the cache
// or fails to compute again, and one built from a part the cache no longer
// keeps must drop on any change to that part.
func TestFacetHoldersDropWithParts(t *testing.T) {
	// The part reads key and serves table. The reader reads x of it by
	// facet, and the holder reuses the reader.
	store, engine := readsStore(t)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	table := map[string]int{"x": 1, "y": 1}
	var fail, forget bool
	part := func(ctx context.Context, tx world.WorldState) (any, error) {
		if fail {
			return nil, fmt.Errorf("the part cannot compute")
		}
		if _, err := tx.HasObject(ctx, "key"); err != nil {
			return nil, err
		}
		return map[string]int{"x": table["x"], "y": table["y"]}, nil
	}
	reader := func(ctx context.Context, tx world.WorldState) (any, error) {
		value, err := cache.Get(ctx, tx, "part", part)
		if err != nil {
			return nil, err
		}
		cache.Facet(ctx, "part", part, func(previous, next any) bool {
			return previous.(map[string]int)["x"] != next.(map[string]int)["x"]
		})
		if forget {
			cache.Forget("part")
		}
		return value.(map[string]int)["x"], nil
	}
	holder := func(ctx context.Context, tx world.WorldState) (any, error) {
		return cache.Get(ctx, tx, "reader", reader)
	}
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
	keeps := func(name string) bool {
		cache.mtx.Lock()
		defer cache.mtx.Unlock()
		return cache.entries[name] != nil
	}
	seed(t, engine, "key")
	if got := get("holder", holder); got != 1 {
		t.Fatal("first holder value", got)
	}

	// A change that leaves x alone keeps both values at the newer part.
	table["y"] = 2
	rewrite(t, engine, "key")
	if got := get("holder", holder); got != 1 || !keeps("reader") {
		t.Fatal("a change to another facet dropped the reader", got)
	}

	// Forgetting the part takes both values: nothing would point them at a
	// part computed later.
	cache.Forget("part")
	if keeps("reader") || keeps("holder") {
		t.Fatal("the values outlived the part they were built from")
	}
	table["x"] = 3
	rewrite(t, engine, "key")
	if got := get("holder", holder); got != 3 {
		t.Fatal("holder after the part was forgotten", got)
	}

	// Forgetting the reader takes the holder with it.
	cache.Forget("reader")
	if keeps("holder") {
		t.Fatal("the holder outlived the reader it was built from")
	}
	if got := get("holder", holder); got != 3 {
		t.Fatal("holder after the reader was forgotten", got)
	}

	// A part that cannot compute again drops both values.
	fail = true
	table["x"] = 4
	rewrite(t, engine, "key")
	tx, err := store.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	seqno, err := tx.GetSeqno(ctx)
	tx.Discard()
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Advance(ctx, seqno); err != nil {
		t.Fatal(err)
	}
	if keeps("reader") || keeps("holder") {
		t.Fatal("the values outlived a part that failed to compute again")
	}
	fail = false
	if got := get("holder", holder); got != 4 {
		t.Fatal("holder after the part failed", got)
	}

	// A reader indexed after the cache stopped keeping its part is loose:
	// a change that leaves x alone still drops it and the holder, since no
	// catch-up points it at the newer part.
	cache.Forget("part")
	forget = true
	if got := get("holder", holder); got != 4 {
		t.Fatal("holder built from a forgotten part", got)
	}
	forget = false
	cache.mtx.Lock()
	loose := cache.entries["reader"] != nil && cache.entries["reader"].loose
	cache.mtx.Unlock()
	if !loose {
		t.Fatal("a reader of a part the cache does not keep was not loose")
	}
	table["y"] = 5
	rewrite(t, engine, "key")
	if err := cache.Advance(ctx, rewrite(t, engine, "key")); err != nil {
		t.Fatal(err)
	}
	if keeps("reader") || keeps("holder") {
		t.Fatal("a loose reader outlived a change to its part")
	}
	table["x"] = 6
	rewrite(t, engine, "key")
	if got := get("holder", holder); got != 6 {
		t.Fatal("holder after the loose reader dropped", got)
	}

	// Forgetting every value empties the reverse maps.
	for _, name := range []string{"holder", "reader", "part"} {
		cache.Forget(name)
	}
	cache.mtx.Lock()
	defer cache.mtx.Unlock()
	if len(cache.facetHolders) != 0 || len(cache.partHolders) != 0 || cache.index.Len() != 0 {
		t.Fatalf("facetHolders=%d partHolders=%d indexed=%d after forgetting every value", len(cache.facetHolders), len(cache.partHolders), cache.index.Len())
	}
}
