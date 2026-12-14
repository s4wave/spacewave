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
	// Find the touched facet parts the cache still keeps by scanning only
	// distinct facet parts rather than every faceted watcher.
	type refresh struct {
		part    *revisionEntry
		compute func(context.Context, world.WorldState) (any, error)
	}
	var wanted []refresh
	c.mtx.Lock()
	for part, holders := range c.facetHolders {
		if c.entries[part.name] != part || len(holders) == 0 {
			continue
		}
		if part.touched(changes, nil) {
			for _, compute := range holders {
				wanted = append(wanted, refresh{part, compute})
				break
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
// cache the facet parts computed again, in place of the ones they replace, and
// points the values reading them at the new ones. The caller holds mtx.
func (c *Cache) dropTouchedLocked(changes *world.ChangeSet, next map[*revisionEntry]*revisionEntry, from uint64) {
	// Find the values the changes may touch, before the facet parts computed
	// again join the index: they hold at the new revision already.
	if c.index == nil {
		return
	}
	accepted, tested := c.index.Candidates(changes)

	// Put the facet parts computed again in place of the ones they replace.
	for old, replaced := range next {
		if c.entries[old.name] != old {
			delete(next, old)
			continue
		}
		c.keepLocked(replaced)
	}

	// Drop each value the changes touched. The index accepted a value
	// because a changed key selects one of the read sets the index checks,
	// through a map lookup per changed key, and a change to a key a set
	// records always touches the set, so an accepted value is dropped
	// without scanning the changes again, unless it reaches a part read by
	// facet, which may leave it alone. A value the index selects only by a
	// quad field, or every value for changes that cannot say what changed,
	// is tested.
	for _, entry := range accepted {
		if c.entries[entry.name] != entry {
			continue
		}
		if _, free := entry.checkedSet(); !free && !entry.touched(changes, next) {
			continue
		}
		c.dropChangedLocked(entry, changes, from)
	}
	for _, entry := range tested {
		if c.entries[entry.name] != entry || !entry.touched(changes, next) {
			continue
		}
		c.dropChangedLocked(entry, changes, from)
	}

	// Skip repointing when no facet part was refreshed.
	if len(next) == 0 {
		return
	}

	// Repoint only the surviving entries that read a refreshed facet part.
	var queue []*revisionEntry
	queued := make(map[*revisionEntry]struct{})
	for old := range next {
		holders := c.facetHolders[old]
		if len(holders) == 0 {
			continue
		}
		batch := make([]*revisionEntry, 0, len(holders))
		for entry := range holders {
			batch = append(batch, entry)
		}
		for _, entry := range batch {
			repoint := func(prev, replaced *revisionEntry) {
				c.repointLocked(entry, prev, replaced)
				c.repointDepsLocked(entry, prev, replaced)
			}
			if entry.replaceFacetsLocked(next, repoint) {
				if _, seen := queued[entry]; !seen {
					queued[entry] = struct{}{}
					queue = append(queue, entry)
				}
			}
		}
	}

	// Re-index repointed entries and their transitive dependents through the
	// reverse dependency map without scanning unrelated cache entries or
	// redundantly re-registering reverse dependency links.
	for len(queue) != 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.finished && c.entries[cur.name] == cur {
			c.index.Add(cur, world.NewReadSetsInterest(cur.checkedSets()...))
		}
		for parent := range c.partHolders[cur] {
			if _, seen := queued[parent]; !seen {
				queued[parent] = struct{}{}
				queue = append(queue, parent)
			}
		}
	}
}

// dropChangedLocked drops entry, which a change after revision from touched.
// One a reader asked for through recent stays as its name's previous value,
// held through from. The caller holds mtx.
func (c *Cache) dropChangedLocked(entry *revisionEntry, changes *world.ChangeSet, from uint64) {
	// Retain a previously observed result until its replacement is ready.
	c.removeLocked(entry.name)
	if entry.recent && entry.err == nil && !entry.stale {
		c.setPreviousLocked(entry.name, previousValue{entry: entry.detached(), through: from})
	}
	cause := "changed"
	if changes.Unknown {
		cause = "unknown"
	}
	c.countDrop(entry.name, cause)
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

// keepLocked keeps entry under its name in place of any other value. A
// finished one is indexed. The caller holds mtx.
func (c *Cache) keepLocked(entry *revisionEntry) {
	// Replace the value kept under the name.
	if c.entries == nil {
		c.entries = make(map[string]*revisionEntry)
	}
	if old := c.entries[entry.name]; old != nil {
		c.unindexLocked(old)
		if old != entry {
			old.retireLocked()
		}
	}
	c.entries[entry.name] = entry

	// Index a finished value. get indexes its own once it finishes.
	if entry.finished {
		c.indexLocked(entry)
	}
}

// removeLocked removes the value kept under name. The caller holds mtx.
func (c *Cache) removeLocked(name string) {
	if entry := c.entries[name]; entry != nil {
		c.unindexLocked(entry)
		entry.retireLocked()
		delete(c.entries, name)
	}
}

// indexLocked indexes entry, a finished value the cache keeps, by every read
// set checking it consults, replacing an earlier entry. The caller holds mtx.
func (c *Cache) indexLocked(entry *revisionEntry) {
	// Create the index with its first value.
	if c.index == nil {
		c.index = world.NewChangeIndex[*revisionEntry]()
		c.facetHolders = make(map[*revisionEntry]map[*revisionEntry]func(context.Context, world.WorldState) (any, error))
		c.partHolders = make(map[*revisionEntry]map[*revisionEntry]struct{})
	}

	// Index the value, and record reverse dependencies for facet parts and
	// entries reaching a facet.
	c.index.Add(entry, world.NewReadSetsInterest(entry.checkedSets()...))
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

// indexDepsLocked registers entry in the reverse facet and part holder maps.
// The caller holds mtx.
func (c *Cache) indexDepsLocked(entry *revisionEntry) {
	// Register direct facet parts so refreshFacets scans only distinct parts.
	for part, compute := range entry.facetComputations() {
		holders := c.facetHolders[part]
		if holders == nil {
			holders = make(map[*revisionEntry]func(context.Context, world.WorldState) (any, error))
			c.facetHolders[part] = holders
		}
		holders[entry] = compute
	}

	// Skip reverse part links when entry reaches no facet part.
	if _, free := entry.checkedSet(); free {
		return
	}

	// Link entry as a direct dependent of every plain and facet part it reads.
	for part := range entry.partDependencies() {
		c.addPartHolderLocked(part, entry)
	}
	for part := range entry.facetComputations() {
		c.addPartHolderLocked(part, entry)
	}
}

// addPartHolderLocked links holder as a direct dependent of dep. The caller
// holds mtx.
func (c *Cache) addPartHolderLocked(dep, holder *revisionEntry) {
	holders := c.partHolders[dep]
	if holders == nil {
		holders = make(map[*revisionEntry]struct{})
		c.partHolders[dep] = holders
	}
	holders[holder] = struct{}{}
}

// removePartHolderLocked unlinks holder from dep's direct dependents. The
// caller holds mtx.
func (c *Cache) removePartHolderLocked(dep, holder *revisionEntry) {
	if holders := c.partHolders[dep]; holders != nil {
		delete(holders, holder)
		if len(holders) == 0 {
			delete(c.partHolders, dep)
		}
	}
}

// repointDepsLocked moves holder's reverse facet and part links from old to
// replaced. The caller holds mtx.
func (c *Cache) repointDepsLocked(holder, old, replaced *revisionEntry) {
	// Move facetHolders link preserving holder's compute function.
	if holders := c.facetHolders[old]; holders != nil {
		if compute, ok := holders[holder]; ok {
			delete(holders, holder)
			if len(holders) == 0 {
				delete(c.facetHolders, old)
			}
			nextHolders := c.facetHolders[replaced]
			if nextHolders == nil {
				nextHolders = make(map[*revisionEntry]func(context.Context, world.WorldState) (any, error))
				c.facetHolders[replaced] = nextHolders
			}
			nextHolders[holder] = compute
		}
	}

	// Move partHolders link from old to replaced.
	c.removePartHolderLocked(old, holder)
	c.addPartHolderLocked(replaced, holder)
}

// unindexDepsLocked removes entry from the reverse facet and part holder maps.
// The caller holds mtx.
func (c *Cache) unindexDepsLocked(entry *revisionEntry) {
	// Remove entry from each facet part's holder maps.
	for part := range entry.facetComputations() {
		if holders := c.facetHolders[part]; holders != nil {
			delete(holders, entry)
			if len(holders) == 0 {
				delete(c.facetHolders, part)
			}
		}
		c.removePartHolderLocked(part, entry)
	}

	// Remove entry from each plain part's reverse holder map.
	for part := range entry.partDependencies() {
		c.removePartHolderLocked(part, entry)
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
