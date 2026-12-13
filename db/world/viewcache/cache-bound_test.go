package viewcache

import (
	"context"
	"math"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
)

// dropCounter is an Observer counting drops by cause.
type dropCounter struct {
	mtx   sync.Mutex
	drops map[string]int
}

func (d *dropCounter) Computed(string, string, time.Duration)        {}
func (d *dropCounter) HeadRead(uint64, string)                       {}
func (d *dropCounter) Advanced(uint64, time.Duration, time.Duration) {}
func (d *dropCounter) Dropped(_, cause string) {
	d.mtx.Lock()
	defer d.mtx.Unlock()
	if d.drops == nil {
		d.drops = make(map[string]int)
	}
	d.drops[cause]++
}

func (d *dropCounter) count(cause string) int {
	d.mtx.Lock()
	defer d.mtx.Unlock()
	return d.drops[cause]
}

// checkBudget checks the invariants CacheBound.tla states: exactly the kept
// finished values are charged, the charge is their bytes and the previous
// values', each holder count matches the charged values holding the entry,
// the lists hold exactly the charged values no charged value holds, the
// protected list exactly those a view waits on, and outside a critical
// section the charge is within the budget unless nothing is listed.
func checkBudget(t *testing.T, c *Cache) {
	t.Helper()
	c.mtx.Lock()
	defer c.mtx.Unlock()

	// The kept finished values and the entries they hold.
	kept := make(map[*revisionEntry]bool)
	holders := make(map[*revisionEntry]int32)
	var bytes int64
	for _, e := range c.entries {
		if e.finished {
			kept[e] = true
			bytes += e.budget.bytes
			for part := range e.heldParts() {
				holders[part]++
			}
		}
	}
	var previous int64
	for _, pv := range c.previous {
		if pv.entry != nil {
			previous += pv.entry.budget.bytes
		}
	}
	bytes += previous

	// The lists, walked both ways.
	listed := make(map[*revisionEntry]*evictionList)
	for _, l := range []*evictionList{&c.plain, &c.protected} {
		var prev *revisionEntry
		for e := l.head; e != nil; e = e.budget.next {
			if e.budget.list != l || e.budget.prev != prev {
				t.Fatal("broken eviction list links at", e.name)
			}
			listed[e] = l
			prev = e
		}
		if l.tail != prev {
			t.Fatal("eviction list tail is not its last entry")
		}
	}

	if c.budget == 0 {
		if c.charged != 0 || c.chargedValues != 0 || len(listed) != 0 {
			t.Fatal("the unbounded cache charged", c.charged, "bytes")
		}
		return
	}
	if c.chargedPrevious != previous {
		t.Fatal("charged", c.chargedPrevious, "bytes to previous values, want", previous)
	}
	if c.charged != bytes || c.chargedValues != len(kept) {
		t.Fatal("charged", c.charged, "bytes and", c.chargedValues, "values, want", bytes, "and", len(kept))
	}
	for e := range kept {
		if !e.budget.charged {
			t.Fatal("kept value", e.name, "is not charged")
		}
	}
	for e, n := range holders {
		if e.budget.holders != n {
			t.Fatal("entry", e.name, "counts", e.budget.holders, "holders, want", n)
		}
	}
	for e := range kept {
		l, on := listed[e]
		if want := holders[e] == 0; on != want {
			t.Fatal("value", e.name, "listed", on, "with", holders[e], "holders")
		}
		if on && (l == &c.protected) != (e.retired != nil) {
			t.Fatal("value", e.name, "on the wrong list")
		}
	}
	for e := range listed {
		if !kept[e] {
			t.Fatal("listed value", e.name, "is not kept")
		}
	}
	if c.charged > c.budget && len(listed) != 0 {
		t.Fatal("charged", c.charged, "bytes over a budget of", c.budget)
	}
}

// budgetHarness reads named values from a real World through one cache.
type budgetHarness struct {
	t      *testing.T
	cache  *Cache
	engine world.Engine
	calls  map[string]int
}

func newBudgetHarness(t *testing.T, opts ...Option) (*budgetHarness, *dropCounter) {
	_, engine := readsStore(t)
	drops := &dropCounter{}
	return &budgetHarness{t: t, cache: New(engine, drops, opts...), engine: engine, calls: make(map[string]int)}, drops
}

// blob returns a computation of a fresh n byte value reading key.
func (h *budgetHarness) blob(name, key string, n int) func(context.Context, world.WorldState) (any, error) {
	return func(ctx context.Context, tx world.WorldState) (any, error) {
		h.calls[name]++
		if _, err := tx.HasObject(ctx, key); err != nil {
			return nil, err
		}
		return make([]byte, n), nil
	}
}

// get reads name at the newest revision and checks the budget after.
func (h *budgetHarness) get(name string, compute func(context.Context, world.WorldState) (any, error)) any {
	h.t.Helper()
	tx, err := h.engine.NewTransaction(h.t.Context(), false)
	if err != nil {
		h.t.Fatal(err)
	}
	defer tx.Discard()
	value, err := h.cache.Get(h.t.Context(), tx, name, compute)
	if err != nil {
		h.t.Fatal(err)
	}
	checkBudget(h.t, h.cache)
	return value
}

func TestByteBudgetOff(t *testing.T) {
	// Without a budget nothing is measured, charged or evicted.
	h, drops := newBudgetHarness(t)
	for i := range 8 {
		name := "v" + strconv.Itoa(i)
		h.get(name, h.blob(name, "a", 1<<16))
	}
	if charge := h.cache.Charged(); charge != (Charge{}) {
		t.Fatal("the unbounded cache charged", charge)
	}
	if n := drops.count("evicted"); n != 0 {
		t.Fatal("the unbounded cache evicted", n, "values")
	}
	if len(h.cache.entries) != 8 {
		t.Fatal("the unbounded cache kept", len(h.cache.entries), "values")
	}
}

func TestByteBudgetMeasureOnly(t *testing.T) {
	// The largest budget measures every value without evicting one.
	h, drops := newBudgetHarness(t, WithByteBudget(math.MaxInt64))
	for i := range 8 {
		name := "v" + strconv.Itoa(i)
		h.get(name, h.blob(name, "a", 1<<16))
	}
	charge := h.cache.Charged()
	bytes, values := charge.Bytes, charge.Values
	if values != 8 || bytes < 8<<16 || bytes > 8<<17 {
		t.Fatal("measured", bytes, "bytes over", values, "values of 64 KiB each")
	}
	if n := drops.count("evicted"); n != 0 {
		t.Fatal("measuring evicted", n, "values")
	}
}

func TestByteBudgetEvictsLeastRecent(t *testing.T) {
	// Three values of 64 KiB under a budget fitting two and a half.
	const size = 1 << 16
	h, drops := newBudgetHarness(t, WithByteBudget(size*5/2))
	a, b, c := h.blob("a", "x", size), h.blob("b", "x", size), h.blob("c", "x", size)
	h.get("a", a)
	h.get("b", b)

	// Reading a again makes b the least recent, so c evicts b.
	h.get("a", a)
	h.get("c", c)
	if n := drops.count("evicted"); n != 1 {
		t.Fatal("evicted", n, "values, want 1")
	}
	h.get("a", a)
	h.get("b", b)
	if h.calls["a"] != 1 || h.calls["b"] != 2 {
		t.Fatal("computed a", h.calls["a"], "times and b", h.calls["b"], "times")
	}
}

func TestByteBudgetKeepsHeldParts(t *testing.T) {
	// A composite of 1 KiB reads a part of 64 KiB, beside other values of 32
	// KiB, under a budget of 128 KiB.
	h, _ := newBudgetHarness(t, WithByteBudget(128<<10))
	part := h.blob("part", "p", 64<<10)
	composite := func(ctx context.Context, tx world.WorldState) (any, error) {
		h.calls["composite"]++
		if _, err := h.cache.Get(ctx, tx, "part", part); err != nil {
			return nil, err
		}
		return make([]byte, 1<<10), nil
	}

	// While the composite is kept its part is never evicted, and every value
	// still reads right.
	for i := range 6 {
		h.get("composite", composite)
		name := "other" + strconv.Itoa(i)
		h.get(name, h.blob(name, "o", 32<<10))
		h.cache.mtx.Lock()
		kept, keptPart := h.cache.entries["composite"], h.cache.entries["part"]
		h.cache.mtx.Unlock()
		if kept != nil && (keptPart == nil || kept.parts[0] != keptPart) {
			t.Fatal("evicted the part the kept composite holds")
		}
	}
}

func TestByteBudgetFacetHolder(t *testing.T) {
	// TestRevisionCacheFacetHolder's values, with every value measured,
	// keep the budget's counts across a facet part a catch-up replaces.
	for _, budget := range []int64{math.MaxInt64, 4 << 10} {
		h, _ := newBudgetHarness(t, WithByteBudget(budget))
		cache := h.cache
		table, keys := map[string]int{"x": 1}, []string{"f1"}
		facetPart := func(ctx context.Context, tx world.WorldState) (any, error) {
			for _, key := range keys {
				if _, err := tx.HasObject(ctx, key); err != nil {
					return nil, err
				}
			}
			clone := make(map[string]int, len(table))
			for k, v := range table {
				clone[k] = v
			}
			return clone, nil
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

		h.get("facet-part", facetPart)
		h.get("reader", reader)
		if got := h.get("holder", holder); got != 1 {
			t.Fatal("first holder value", got)
		}
		keys = append(keys, "g")
		seed(t, h.engine, "f1")
		if got := h.get("holder", holder); got != 1 {
			t.Fatal("holder after f1", got)
		}
		table["x"] = 5
		seed(t, h.engine, "g")
		if got := h.get("holder", holder); got != 5 {
			t.Fatal("a change to the newer part's read kept the holder", got)
		}
	}
}

// keepFinished keeps a finished value of bytes under name, holding parts,
// as Get does once a computation ends, and evicts while over the budget.
func keepFinished(c *Cache, name string, bytes int64, parts ...*revisionEntry) *revisionEntry {
	e := newRevisionEntry(name, c.seqno.Load(), nil)
	e.parts = parts
	e.budget.bytes = bytes
	e.finished = true
	e.signalDone()
	c.mtx.Lock()
	c.keepLocked(e)
	c.evictLocked()
	c.mtx.Unlock()
	return e
}

func TestByteBudgetProtectsRetired(t *testing.T) {
	// a is the oldest, but a view waits on its retirement, so b goes first.
	c := New(nil, nil, WithByteBudget(250))
	a := keepFinished(c, "a", 100)
	c.mtx.Lock()
	retired := a.retirementLocked()
	c.protectLocked(a)
	c.mtx.Unlock()
	checkBudget(t, c)
	keepFinished(c, "b", 100)
	keepFinished(c, "c", 100)
	checkBudget(t, c)
	if c.entries["a"] != a || c.entries["b"] != nil {
		t.Fatal("evicted a value a view waits on ahead of a plain one")
	}

	// Once a view waits on c too, no plain value is left, so lowering the
	// budget evicts the least recent protected value, a, and wakes its view.
	c.mtx.Lock()
	c.entries["c"].retirementLocked()
	c.protectLocked(c.entries["c"])
	c.budget = 150
	c.evictLocked()
	c.mtx.Unlock()
	checkBudget(t, c)
	if c.entries["a"] != nil || c.entries["c"] == nil || retired.Err() == nil {
		t.Fatal("evicting a protected value did not take the oldest and wake its view")
	}
}

func TestByteBudgetEvictMismatch(t *testing.T) {
	// A listed value no longer under its name in entries, which no cache path
	// produces, is released alone: the entry under its name stays, and the
	// eviction loop ends.
	drops := &dropCounter{}
	c := New(nil, drops, WithByteBudget(150))
	stray := keepFinished(c, "a", 100)
	c.mtx.Lock()
	computing := newRevisionEntry("a", 0, nil)
	c.entries["a"] = computing
	c.mtx.Unlock()
	keepFinished(c, "b", 100)
	if c.entries["a"] != computing || stray.budget.charged || stray.budget.list != nil {
		t.Fatal("a mismatched victim removed the entry under its name")
	}
	if drops.count("evict-mismatch") != 1 || drops.count("evicted") != 0 {
		t.Fatal("mismatch drops", drops.count("evict-mismatch"), "evictions", drops.count("evicted"))
	}
	if charge := c.Charged(); charge.Bytes != 100 || charge.Values != 1 {
		t.Fatal("charged", charge, "after the mismatch")
	}
}

func TestByteBudgetReleasesParts(t *testing.T) {
	// A part is listed only once its last holder leaves.
	c := New(nil, nil, WithByteBudget(math.MaxInt64))
	part := keepFinished(c, "part", 10)
	one := keepFinished(c, "one", 10, part)
	keepFinished(c, "two", 10, part)
	checkBudget(t, c)
	if part.budget.list != nil || part.budget.holders != 2 {
		t.Fatal("a held part is listed")
	}
	c.Forget("one")
	checkBudget(t, c)
	if part.budget.list != nil || one.budget.charged {
		t.Fatal("a part with a holder left is listed")
	}
	c.Forget("two")
	checkBudget(t, c)
	if part.budget.list != &c.plain {
		t.Fatal("a part with no holder left is not listed")
	}
}

func TestByteBudgetScaling(t *testing.T) {
	// A hit and an insertion that evicts cost the same allocations at n and
	// 10n kept values.
	allocs := func(n int) (hit, insert float64) {
		c := New(nil, nil, WithByteBudget(int64(n)*100))
		for i := range n {
			keepFinished(c, "v"+strconv.Itoa(i), 100)
		}
		hit = testing.AllocsPerRun(100, func() {
			c.mtx.Lock()
			c.touchLocked(c.entries["v0"])
			c.mtx.Unlock()
		})
		entries := make([]*revisionEntry, 101)
		for i := range entries {
			entries[i] = newRevisionEntry("new"+strconv.Itoa(i), 0, nil)
			entries[i].budget.bytes = 100
			entries[i].finished = true
		}
		i := 0
		insert = testing.AllocsPerRun(100, func() {
			c.mtx.Lock()
			c.keepLocked(entries[i])
			c.evictLocked()
			c.mtx.Unlock()
			i++
		})
		checkBudget(t, c)
		return hit, insert
	}
	hitN, insertN := allocs(100)
	hit10N, insert10N := allocs(1000)
	if hitN != 0 || hit10N != 0 {
		t.Fatal("a hit allocated", hitN, "and", hit10N, "times")
	}
	if insert10N > insertN {
		t.Fatal("an insertion allocated", insertN, "times at n and", insert10N, "at 10n")
	}
}

type sizedValue struct{}

func (sizedValue) CacheBytes() int64 { return 12345 }

func TestValueBytes(t *testing.T) {
	// A Sizer reports its own size.
	if n := valueBytes(sizedValue{}); n != 12345 {
		t.Fatal("Sizer reported", n)
	}

	// Subslices of one backing array count the array once, from the lowest
	// start.
	block := make([]byte, 1<<16)
	type record struct{ a, b, c []byte }
	one := valueBytes(&record{a: block[100:200]})
	three := valueBytes(&record{a: block[100:200], b: block[300:400], c: block[5000:6000]})
	if one != three || one < 1<<16-100 || one > 1<<16 {
		t.Fatal("subslices of one block counted", one, "and", three)
	}

	// A shared pointer counts once.
	shared := &[1024]byte{}
	type pair struct{ a, b *[1024]byte }
	if once, twice := valueBytes(&pair{a: shared}), valueBytes(&pair{a: shared, b: shared}); once != twice {
		t.Fatal("a shared pointer counted", once, "and", twice)
	}

	// Maps and strings count their contents.
	m := map[string][]byte{"k": make([]byte, 4096)}
	if n := valueBytes(m); n < 4096 {
		t.Fatal("a map of 4 KiB counted", n)
	}
	if n := valueBytes(string(make([]byte, 4096))); n < 4096 {
		t.Fatal("a 4 KiB string counted", n)
	}

	// Shared process state is not walked.
	type withContext struct {
		ctx context.Context
		mtx *sync.Mutex
	}
	if n := valueBytes(withContext{ctx: context.Background(), mtx: &sync.Mutex{}}); n > 64 {
		t.Fatal("walked shared process state", n)
	}
}

func TestByteBudgetPreviousBytes(t *testing.T) {
	// A previous value counts in the charge and in its own part of it, and
	// replacing or forgetting it releases both.
	c := New(nil, nil, WithByteBudget(math.MaxInt64))
	keepFinished(c, "a", 100)
	old := newRevisionEntry("a", 0, nil)
	old.budget.bytes = 40
	c.mtx.Lock()
	c.setPreviousLocked("a", previousValue{entry: old})
	c.mtx.Unlock()
	checkBudget(t, c)
	if charge := c.Charged(); charge != (Charge{Bytes: 140, Values: 1, PreviousBytes: 40}) {
		t.Fatal("charged", charge, "with a previous value")
	}
	c.Forget("a")
	checkBudget(t, c)
	if charge := c.Charged(); charge != (Charge{}) {
		t.Fatal("charged", charge, "after forgetting the name")
	}
}
