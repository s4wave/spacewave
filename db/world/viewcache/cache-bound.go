package viewcache

// Option configures a Cache.
type Option func(*Cache)

// WithByteBudget bounds the bytes the cache's kept values hold to budget,
// evicting the least recently read values past it. Zero, the default, keeps
// every value until a change touches it and measures nothing. A budget of
// math.MaxInt64 measures every value without evicting any, which Charged
// reports.
//
// CacheBound.tla models the eviction beside readers, catch-ups and facet
// refreshes.
func WithByteBudget(budget int64) Option {
	return func(c *Cache) {
		c.budget = max(budget, 0)
	}
}

// Charge is what the cache's kept values hold under its byte budget. Every
// field is zero without a budget.
type Charge struct {
	// Bytes is the total charged to the kept values and the previous values,
	// which the budget bounds.
	Bytes int64
	// Values is the number of kept values charged.
	Values int
	// PreviousBytes is the part of Bytes the previous values hold. They are
	// never evicted, so the budget must exceed it.
	PreviousBytes int64
}

// Charged returns the cache's current charge.
func (c *Cache) Charged() Charge {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return Charge{Bytes: c.charged, Values: c.chargedValues, PreviousBytes: c.chargedPrevious}
}

// budgetEntry is the state of a value under the byte budget. Every field
// changes only under the cache's mtx.
//
// A value is charged while the cache keeps it finished, which is while the
// change index holds it (indexLocked to unindexLocked), and while it is its
// name's previous value. A charged value no other charged value holds as a
// part or facet is on one of the cache's two eviction lists: the protected
// one once a view waits on its retirement, since evicting it wakes those
// views, and the plain one otherwise. A held part is off both lists, since
// evicting it would free nothing while its holders keep it.
type budgetEntry struct {
	// bytes is the value's measured size, set once its computation ends.
	bytes int64
	// charged is set while the value is kept finished and charged.
	charged bool
	// holders counts the charged values holding it as a part or facet.
	holders int32
	// list is the eviction list holding it, or nil.
	list *evictionList
	// prev and next link it within list.
	prev, next *revisionEntry
}

// evictionList is a doubly linked list of values, most recently read first.
type evictionList struct {
	head, tail *revisionEntry
}

// pushFront puts e, on no list, at the front of l.
func (l *evictionList) pushFront(e *revisionEntry) {
	// Link e ahead of the old head, which becomes the tail of a list that
	// was empty.
	e.budget.list = l
	e.budget.prev = nil
	e.budget.next = l.head
	if l.head != nil {
		l.head.budget.prev = e
	} else {
		l.tail = e
	}
	l.head = e
}

// unlist takes e off its eviction list, if any.
func (e *revisionEntry) unlist() {
	// An unlisted value has nothing to unlink.
	l := e.budget.list
	if l == nil {
		return
	}

	// Join e's neighbors, or move the list's ends past e.
	if e.budget.prev != nil {
		e.budget.prev.budget.next = e.budget.next
	} else {
		l.head = e.budget.next
	}
	if e.budget.next != nil {
		e.budget.next.budget.prev = e.budget.prev
	} else {
		l.tail = e.budget.prev
	}
	e.budget.list, e.budget.prev, e.budget.next = nil, nil, nil
}

// measure sets e's size from its value and its own reads, once its
// computation ended, when the cache has a byte budget. It runs without the
// cache's mtx, before the value is published to a catch-up, and costs time in
// proportion to what the value reaches.
func (c *Cache) measure(e *revisionEntry) {
	if c.budget == 0 || e.err != nil {
		return
	}
	e.budget.bytes = entryOverhead + valueBytes(e.value) + e.reads.ApproxBytes()
}

// entryOverhead is the fixed cost charged to each value: its entry, its map
// slot and its index records.
const entryOverhead = 512

// chargeLocked charges e, which the cache now keeps finished, and lists it.
// Its parts gain a holder and leave the lists. Charging an entry already
// charged, as indexing it again does, changes nothing. The caller holds mtx
// and calls evictLocked before releasing it.
func (c *Cache) chargeLocked(e *revisionEntry) {
	// Without a budget, or once charged, there is nothing to charge.
	if c.budget == 0 || e.budget.charged {
		return
	}

	// Charge e's bytes, take its parts off the lists, and list e.
	e.budget.charged = true
	c.charged += e.budget.bytes
	c.chargedValues++
	for part := range e.heldParts() {
		c.holdLocked(part)
	}
	c.listLocked(e)
}

// unchargeLocked releases the charge of e, which the cache stops keeping.
// Its parts lose a holder, and a charged part left with none is listed. The
// caller holds mtx.
func (c *Cache) unchargeLocked(e *revisionEntry) {
	// An uncharged value holds no charge to release.
	if !e.budget.charged {
		return
	}

	// Release e's bytes and its hold on each part.
	e.budget.charged = false
	c.charged -= e.budget.bytes
	c.chargedValues--
	e.unlist()
	for part := range e.heldParts() {
		c.releaseLocked(part)
	}
}

// holdLocked counts one more charged holder of part. The caller holds mtx.
func (c *Cache) holdLocked(part *revisionEntry) {
	part.budget.holders++
	part.unlist()
}

// releaseLocked counts one fewer charged holder of part, and lists it when
// it is charged and none is left. The caller holds mtx.
func (c *Cache) releaseLocked(part *revisionEntry) {
	part.budget.holders--
	c.listLocked(part)
}

// listLocked puts a charged value no charged value holds at the front of its
// eviction list. The caller holds mtx.
func (c *Cache) listLocked(e *revisionEntry) {
	if !e.budget.charged || e.budget.holders != 0 || e.budget.list != nil {
		return
	}
	if e.retired != nil {
		c.protected.pushFront(e)
		return
	}
	c.plain.pushFront(e)
}

// touchLocked moves e, which a reader just took, to the front of its list.
// The caller holds mtx.
func (c *Cache) touchLocked(e *revisionEntry) {
	if l := e.budget.list; l != nil && l.head != e {
		e.unlist()
		c.listLocked(e)
	}
}

// protectLocked moves e to the protected list once a view waits on its
// retirement. The caller holds mtx.
func (c *Cache) protectLocked(e *revisionEntry) {
	if e.budget.list == &c.plain {
		e.unlist()
		c.listLocked(e)
	}
}

// repointLocked moves a holder's charge from the facet part old to the one
// that replaced it, part of a charged value a catch-up repointed. The caller
// holds mtx.
func (c *Cache) repointLocked(holder, old, replaced *revisionEntry) {
	if !holder.budget.charged {
		return
	}
	c.holdLocked(replaced)
	c.releaseLocked(old)
}

// chargePreviousLocked charges or releases the previous value pv of a name,
// by sign. The caller holds mtx.
func (c *Cache) chargePreviousLocked(pv previousValue, sign int64) {
	if c.budget == 0 || pv.entry == nil {
		return
	}
	c.charged += sign * pv.entry.budget.bytes
	c.chargedPrevious += sign * pv.entry.budget.bytes
}

// setPreviousLocked keeps pv as name's previous value in place of any other.
// The caller holds mtx.
func (c *Cache) setPreviousLocked(name string, pv previousValue) {
	if c.previous == nil {
		c.previous = make(map[string]previousValue)
	}
	c.chargePreviousLocked(c.previous[name], -1)
	c.previous[name] = pv
	c.chargePreviousLocked(pv, 1)
}

// deletePreviousLocked forgets name's previous value. The caller holds mtx.
func (c *Cache) deletePreviousLocked(name string) {
	if pv, ok := c.previous[name]; ok {
		c.chargePreviousLocked(pv, -1)
		delete(c.previous, name)
	}
}

// evictLocked removes the least recently read plain values, and then the
// protected ones, while the charge exceeds the budget. Only finished values
// are listed, so no computation is evicted. Eviction leaves seqno and the
// history alone. Call it, holding mtx, at the end of each critical section
// that charged a value.
//
// Invariant: a listed value is c.entries[value.name]. keepLocked is the only
// writer of entries and unindexes, so unlists, the value it replaces, and
// removeLocked is the only delete. Should that break, removing by name would
// take another entry, perhaps one still computing, and leave the victim
// listed and charged, so the loop would spin holding mtx. A mismatched
// victim is released alone instead and counted as evict-mismatch.
//
// Previous values are charged but never listed, since a reader of Recent
// waits on them. If they alone exceed the budget, every plain and protected
// value is evicted and the loop stops with the charge still over it.
func (c *Cache) evictLocked() {
	// Without a budget nothing is charged.
	if c.budget == 0 {
		return
	}

	// Take the tail of the plain list, then of the protected one, until the
	// charge fits or nothing is listed.
	for c.charged > c.budget {
		victim := c.plain.tail
		if victim == nil {
			victim = c.protected.tail
		}
		if victim == nil {
			return
		}
		if c.entries[victim.name] != victim {
			c.unchargeLocked(victim)
			c.countDrop(victim.name, "evict-mismatch")
			continue
		}
		c.removeLocked(victim.name)
		c.countDrop(victim.name, "evicted")
	}
}

// heldParts yields each part and facet part e holds, once per reference,
// so holding and releasing them stay symmetric.
func (e *revisionEntry) heldParts() func(yield func(*revisionEntry) bool) {
	return func(yield func(*revisionEntry) bool) {
		for _, part := range e.parts {
			if !yield(part) {
				return
			}
		}
		for _, facet := range e.facets {
			if !yield(facet.part) {
				return
			}
		}
	}
}
