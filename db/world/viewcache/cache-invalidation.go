package viewcache

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/s4wave/spacewave/db/world"
)

// previousValue is the last built value of a name readers want through
// Recent, with the newest revision it is known to hold at: a value a catch-up
// dropped, through the revision the cache stood at when that catch-up started,
// or a build a change passed while it computed, through the revision it was
// built at. It holds at every revision from entry.at through through. A nil
// entry marks a name Recent was asked for before any value was built, through
// the revision it was asked at.
type previousValue struct {
	entry   *revisionEntry
	through uint64
}

// cacheAdvance is the changes one catch-up passed.
type cacheAdvance struct {
	// from and through bound the revisions the changes cover: after from,
	// through through.
	from, through uint64
	// changes holds the merged changes.
	changes *world.ChangeSet
}

// cacheHistoryLimit bounds the catch-ups the cache keeps changes for. A value
// that took longer to compute than they cover is not kept for later readers.
const cacheHistoryLimit = 512

// Advance brings the cache to seqno or later, dropping each value a change
// since the cached revision may have altered.
func (c *Cache) Advance(ctx context.Context, seqno uint64) error {
	// Skip the cache mutex on warm reads already at or behind the current revision.
	if seqno <= c.seqno.Load() {
		return nil
	}

	for {
		// Wait for a running catch-up, or start one.
		c.mtx.Lock()
		if seqno <= c.seqno.Load() {
			c.mtx.Unlock()
			return nil
		}
		if len(c.entries) == 0 {
			// The jump reads no changes, so no older value can be checked
			// across it. It stops at the oldest revision a key index patches
			// from, and the changes after it are read below.
			to := c.keyFloorLocked(seqno)
			if to > c.seqno.Load() {
				c.seqno.Store(to)
				c.history = nil
				c.movedLocked()
			}
			if to >= seqno {
				c.mtx.Unlock()
				return nil
			}
		}
		if wait := c.advancing; wait != nil {
			c.mtx.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		advancing := make(chan struct{})
		c.advancing = advancing
		from := c.seqno.Load()
		c.mtx.Unlock()

		// Read every change from the cached revision through seqno at once,
		// and compute again the facet parts they touched, timing each.
		started := time.Now()
		through, changes, err := c.changesThrough(ctx, from, seqno)
		read := time.Since(started)
		var next map[*revisionEntry]*revisionEntry
		if err == nil {
			next = c.refreshFacets(ctx, changes, through)
			c.observeAdvance(through-from, read, time.Since(started)-read)
		}

		// Keep the values the changes left alone. A value still
		// computing keeps the changes to check once it ends.
		c.mtx.Lock()
		c.advancing = nil
		close(advancing)
		if err == nil {
			c.dropTouchedLocked(changes, next, from)
			c.evictLocked()
			if through > c.seqno.Load() {
				c.history = append(c.history, cacheAdvance{from: from, through: through, changes: changes})
				if len(c.history) > cacheHistoryLimit {
					c.history = slices.Delete(c.history, 0, len(c.history)-cacheHistoryLimit)
					c.prunePreviousLocked(c.history[0].from)
				}
			}
			if through > c.seqno.Load() {
				c.seqno.Store(through)
				c.movedLocked()
				for _, index := range c.keys {
					index.kick()
				}
			}
		}
		c.mtx.Unlock()
		if err != nil {
			return err
		}
	}
}

// observeAdvance reports one catch-up's revisions and phase times to the
// observer, if any.
func (c *Cache) observeAdvance(revisions uint64, read, refresh time.Duration) {
	if c.observer != nil {
		c.observer.Advanced(revisions, read, refresh)
	}
}

// keyFloorLocked returns seqno, or the oldest label below it of a key index's
// published set, which patches from the changes after its label. An index
// still on its first build sets no floor: its pass rebuilds when the cache
// moved past its build without the changes.
func (c *Cache) keyFloorLocked(seqno uint64) uint64 {
	for _, index := range c.keys {
		if set := index.set.Load(); set != nil && set.at < seqno {
			seqno = set.at
		}
	}
	return seqno
}

// refreshFacets computes again each facet part the changes touched, which
// some kept value reads by facet, and returns the new values by the ones they
// replace. A part that fails to compute is left out, so its readers drop as
// for a plain part. It holds no lock while computing.
func (c *Cache) refreshFacets(ctx context.Context, changes *world.ChangeSet, through uint64) map[*revisionEntry]*revisionEntry {
	// Find the touched facet parts the cache still keeps among the values
	// the index selects, so the search costs what the changes select, not
	// every facet part or holder kept.
	type refresh struct {
		part    *revisionEntry
		compute func(context.Context, world.WorldState) (any, error)
	}
	var wanted []refresh
	c.mtx.Lock()
	if c.index != nil {
		accepted, tested := c.index.Candidates(changes)
		for _, group := range [2][]*revisionEntry{accepted, tested} {
			for _, part := range group {
				holders := c.facetHolders[part]
				if len(holders) == 0 || c.entries[part.name] != part || !part.touched(changes, nil) {
					continue
				}
				for _, compute := range holders {
					wanted = append(wanted, refresh{part, compute})
					break
				}
			}
		}
	}
	c.mtx.Unlock()

	// Compute them again.
	var next map[*revisionEntry]*revisionEntry
	for _, w := range wanted {
		replaced, err := c.recompute(ctx, w.part.name, through, w.compute)
		if err != nil {
			continue
		}
		if next == nil {
			next = make(map[*revisionEntry]*revisionEntry)
		}
		next[w.part] = replaced
	}
	return next
}

// recompute computes the named value at the World's newest revision, labeled
// with the revision through, and returns it as a finished entry the cache does
// not hold yet.
func (c *Cache) recompute(ctx context.Context, name string, through uint64, compute func(context.Context, world.WorldState) (any, error)) (*revisionEntry, error) {
	// Open a fresh snapshot for the facet computation.
	tx, err := c.engine.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Compute and track this value apart from the retained entry.
	entry := newRevisionEntry(name, through, nil)
	var parts *entryParts
	if err := entry.evaluate(ctx, tx, func(child context.Context, tracked world.WorldState) (any, error) {
		// Collect shared dependencies apart from the entry's direct reads.
		child, parts = c.withParts(context.WithValue(child, computingKey{}, true))
		return c.observe(name, "shared", func() (any, error) {
			return compute(child, tracked)
		})
	}); err != nil {
		return nil, err
	}
	c.measure(entry)

	// Finish the entry before exposing its value to dependent projections.
	entry.collectParts(parts.collected)
	entry.finishComputation()
	entry.signalDone()
	return entry, nil
}

// dropTouchedLocked drops each finished value whose reads changes, the changes
// after revision from, touched, checking only the values the index selects: a
// value the index leaves out read nothing the changes record. It puts in the
// cache the facet parts computed again, in place of the ones they replace,
// asks each value reading one by facet whether its facet changed, and points
// the ones it left alone at the new part. A dropped value takes the values
// built from it. The caller holds mtx.
//
// Beside the index lookup, it costs one comparison and one pointer write per
// value reading a replaced part by facet, with no allocation and no index
// write, and one removal per value dropped.
func (c *Cache) dropTouchedLocked(changes *world.ChangeSet, next map[*revisionEntry]*revisionEntry, from uint64) {
	// Find the values the changes may touch, before the facet parts computed
	// again join the index: they hold at the new revision already.
	if c.index == nil {
		return
	}
	accepted, tested := c.index.Candidates(changes)

	// Forget a part computed again whose old value the cache stopped keeping.
	for old := range next {
		if c.entries[old.name] != old {
			delete(next, old)
		}
	}

	// Drop each value the changes touched. The index accepted a value
	// because a changed key selects one of the read sets the index checks,
	// through a map lookup per changed key, and a change to a key a set
	// records always touches the set, so an accepted value is dropped
	// without scanning the changes again, unless it reaches a part read by
	// facet, which may leave it alone. A value the index selects only by a
	// quad field, or every value for changes that cannot say what changed,
	// is tested. A part computed again is replaced below instead.
	for _, entry := range accepted {
		if _, replacing := next[entry]; replacing || c.entries[entry.name] != entry {
			continue
		}
		if _, free := entry.checkedSet(); !free && !entry.touchedLocked(changes, next) {
			continue
		}
		c.dropChangedLocked(entry, changes, from, next)
	}
	for _, entry := range tested {
		if _, replacing := next[entry]; replacing || c.entries[entry.name] != entry || !entry.touchedLocked(changes, next) {
			continue
		}
		c.dropChangedLocked(entry, changes, from, next)
	}

	// Ask each value reading a replaced part by facet whether its facet
	// changed. The ones it left alone follow the new part, and their holder
	// map moves to it whole. A value reading the old part plainly holds its
	// old value, so it drops.
	for old, replaced := range next {
		holders := c.facetHolders[old]
		for holder := range holders {
			facet := holder.facetOf(old)
			if _, replacing := next[holder]; !replacing && (facet == nil || holder.loose || facet.changed(old.value, replaced.value)) {
				c.dropChangedLocked(holder, changes, from, next)
				continue
			}
			if facet != nil {
				facet.part = replaced
				c.repointLocked(holder, old, replaced)
			}
		}
		for holder := range c.partHolders[old] {
			if _, replacing := next[holder]; !replacing {
				c.dropChangedLocked(holder, changes, from, next)
			}
		}
		delete(c.partHolders, old)
		delete(c.facetHolders, old)
		if len(holders) != 0 {
			c.facetHolders[replaced] = holders
		}
	}

	// Put the facet parts computed again in place of the ones they replace.
	for _, replaced := range next {
		c.keepLocked(replaced)
	}
}

// dropChangedLocked drops entry, which a change after revision from touched,
// and the values built from it. One a reader asked for through recent stays
// as its name's previous value, held through from. replacing holds the facet
// parts the catch-up replaces, which stay. The caller holds mtx.
func (c *Cache) dropChangedLocked(entry *revisionEntry, changes *world.ChangeSet, from uint64, replacing map[*revisionEntry]*revisionEntry) {
	cause := "changed"
	if changes.Unknown {
		cause = "unknown"
	}
	c.dropLocked(entry, cause, from)
	c.dropDependentsLocked(entry, cause, from, replacing)
}

// dropLocked stops keeping entry alone for cause. One a reader asked for
// through recent stays as its name's previous value, held through the revision
// through. The caller holds mtx and drops the values built from entry.
func (c *Cache) dropLocked(entry *revisionEntry, cause string, through uint64) {
	// Retain a previously observed result until its replacement is ready.
	c.unindexLocked(entry)
	entry.retireLocked()
	delete(c.entries, entry.name)
	if entry.recent && entry.err == nil && !entry.stale {
		c.setPreviousLocked(entry.name, previousValue{entry: entry.detached(), through: through})
	}
	c.countDrop(entry.name, cause)
}

// dropDependentsLocked drops, for cause, every kept value the reverse maps
// record as built from root, which the cache stopped keeping, and the values
// built from those. The index holds such a value by its own reads only, so
// nothing else would drop it when a later change touches what root read. The
// values in replacing stay: a catch-up puts a new value in their place. It
// costs two map lookups for a root nothing is built from, and one removal per
// value dropped. The caller holds mtx.
func (c *Cache) dropDependentsLocked(root *revisionEntry, cause string, through uint64, replacing map[*revisionEntry]*revisionEntry) {
	// Drop each dependent once, then visit its own.
	queue := c.dependentsLocked(nil, root)
	for len(queue) != 0 {
		entry := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if _, stays := replacing[entry]; stays || c.entries[entry.name] != entry {
			continue
		}
		queue = c.dependentsLocked(queue, entry)
		c.dropLocked(entry, cause, through)
	}
}

// dependentsLocked appends to out the kept values reading dep by facet, or
// plainly when dep reaches a facet part. The caller holds mtx.
func (c *Cache) dependentsLocked(out []*revisionEntry, dep *revisionEntry) []*revisionEntry {
	for holder := range c.facetHolders[dep] {
		out = append(out, holder)
	}
	for holder := range c.partHolders[dep] {
		out = append(out, holder)
	}
	return out
}

// keepBuiltLocked keeps entry, a value a change passed while it computed, as
// its name's previous value when readers want the name through Recent and it
// is newer than the value kept: it holds at entry.at, so those readers take
// it there while a refresh builds the next, instead of the build being thrown
// away and every reader waiting on another. The caller holds mtx.
func (c *Cache) keepBuiltLocked(entry *revisionEntry) {
	previous, wanted := c.previous[entry.name]
	if !wanted || (previous.entry != nil && previous.through >= entry.at) {
		return
	}
	c.setPreviousLocked(entry.name, previousValue{entry: entry.detached(), through: entry.at})
	c.movedLocked()
}

// prunePreviousLocked forgets the previous values held only through a
// revision before oldest, the oldest the history reaches, so a name no reader
// asks for again does not keep its value. The caller holds mtx.
func (c *Cache) prunePreviousLocked(oldest uint64) {
	for name, previous := range c.previous {
		if previous.through < oldest {
			c.deletePreviousLocked(name)
		}
	}
}

// keepLocked keeps entry under its name in place of any other value, whose
// dependents drop unless the caller moved them to entry first. A finished one
// is indexed. The caller holds mtx.
func (c *Cache) keepLocked(entry *revisionEntry) {
	// Replace the value kept under the name.
	if c.entries == nil {
		c.entries = make(map[string]*revisionEntry)
	}
	if old := c.entries[entry.name]; old != nil {
		c.unindexLocked(old)
		if old != entry {
			old.retireLocked()
			c.dropDependentsLocked(old, "dependency", c.seqno.Load(), nil)
		}
	}
	c.entries[entry.name] = entry

	// Index a finished value. get indexes its own once it finishes.
	if entry.finished {
		c.indexLocked(entry)
	}
}

// removeLocked removes the value kept under name and the values built from
// it. The caller holds mtx.
func (c *Cache) removeLocked(name string) {
	if entry := c.entries[name]; entry != nil {
		c.unindexLocked(entry)
		entry.retireLocked()
		delete(c.entries, name)
		c.dropDependentsLocked(entry, "dependency", c.seqno.Load(), nil)
	}
}

// indexLocked indexes entry, a finished value the cache keeps, replacing an
// earlier entry. The caller holds mtx.
//
// Invariant: a kept value is dropped once a change may alter it. A value
// reaching no facet part is indexed by its one checked set. Any other is
// indexed by its own reads and the checked sets of the parts it reads that
// reach no facet part. Its other parts reach it through the reverse maps:
// a facet part the catch-up replaces asks it whether its facet changed, and a
// part the cache stops keeping any other way takes it along. That holds only
// while the cache keeps those parts, so a value built from one it does not
// keep is loose: indexed by every set it reaches, and dropped on any change to
// them, facets included.
func (c *Cache) indexLocked(entry *revisionEntry) {
	// Create the index with its first value.
	if c.index == nil {
		c.index = world.NewChangeIndex[*revisionEntry]()
		c.facetHolders = make(map[*revisionEntry]map[*revisionEntry]func(context.Context, world.WorldState) (any, error))
		c.partHolders = make(map[*revisionEntry]map[*revisionEntry]struct{})
	}

	// Index the value, and record reverse dependencies for facet parts and
	// entries reaching a facet.
	c.index.Add(entry, world.NewReadSetsInterest(entry.indexSetsLocked(c.keptLocked)...))
	c.chargeLocked(entry)
	c.indexDepsLocked(entry)
	if previous, ok := c.previous[entry.name]; ok {
		// The new value replaces the kept one, which watchers saw, or the
		// mark that readers want the name, which they did not.
		c.deletePreviousLocked(entry.name)
		if previous.entry != nil {
			c.movedLocked()
		}
	}
}

// keptLocked reports whether the cache keeps entry finished, so the index
// holds it. The caller holds mtx.
func (c *Cache) keptLocked(entry *revisionEntry) bool {
	return entry.finished && c.entries[entry.name] == entry
}

// indexDepsLocked registers entry in the reverse facet and part holder maps.
// The caller holds mtx.
func (c *Cache) indexDepsLocked(entry *revisionEntry) {
	// Register entry under each part it reads by facet.
	for part, compute := range entry.facetComputations() {
		holders := c.facetHolders[part]
		if holders == nil {
			holders = make(map[*revisionEntry]func(context.Context, world.WorldState) (any, error))
			c.facetHolders[part] = holders
		}
		holders[entry] = compute
	}

	// Register entry under each plain part reaching a facet part, whose
	// sets the index does not hold entry by.
	for part := range entry.partDependencies() {
		if _, free := part.checkedSet(); free {
			continue
		}
		holders := c.partHolders[part]
		if holders == nil {
			holders = make(map[*revisionEntry]struct{})
			c.partHolders[part] = holders
		}
		holders[entry] = struct{}{}
	}
}

// unindexDepsLocked removes entry from the reverse facet and part holder maps.
// The caller holds mtx.
func (c *Cache) unindexDepsLocked(entry *revisionEntry) {
	// Remove entry from each facet part's holders.
	for part := range entry.facetComputations() {
		if holders := c.facetHolders[part]; holders != nil {
			delete(holders, entry)
			if len(holders) == 0 {
				delete(c.facetHolders, part)
			}
		}
	}

	// Remove entry from each plain part's holders.
	for part := range entry.partDependencies() {
		if holders := c.partHolders[part]; holders != nil {
			delete(holders, entry)
			if len(holders) == 0 {
				delete(c.partHolders, part)
			}
		}
	}
}

// unindexLocked removes entry from the index. The caller holds mtx.
func (c *Cache) unindexLocked(entry *revisionEntry) {
	if c.index != nil {
		c.index.Remove(entry)
		c.unindexDepsLocked(entry)
	}
	c.unchargeLocked(entry)
}

// changeMergeLimit bounds the keys and quads merged across revisions before
// the cache treats the changes as unknown, as the World's own watch does.
const changeMergeLimit = 4096

// errChangesThrough ends a change watch once it reaches the wanted revision.
var errChangesThrough = errors.New("changes reached the revision")

// changesThrough returns the World's changes after revision from through at
// least revision to, and the revision they run through.
func (c *Cache) changesThrough(ctx context.Context, from, to uint64) (uint64, *world.ChangeSet, error) {
	// Merge each revision's changes until the watch passes to.
	var through uint64
	var changes *world.ChangeSet
	err := world.WatchChanges(ctx, c.engine, from, func(seqno uint64, next *world.ChangeSet) error {
		through, changes = seqno, world.MergeChangeSets(changes, next, changeMergeLimit, world.UnknownMergeLimit)
		if seqno >= to {
			return errChangesThrough
		}
		return nil
	})
	if !errors.Is(err, errChangesThrough) {
		return 0, nil, err
	}
	return through, changes, nil
}

// Forget removes the named value, which no reader will ask for again.
func (c *Cache) Forget(name string) {
	c.mtx.Lock()
	c.removeLocked(name)
	c.deletePreviousLocked(name)
	c.mtx.Unlock()
}

// drop removes entry from the cache unless another value replaced it.
func (c *Cache) drop(name string, entry *revisionEntry) {
	c.mtx.Lock()
	if c.entries[name] == entry {
		c.removeLocked(name)
	}
	c.mtx.Unlock()
}
