package viewcache

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/world"
)

// Cache keeps values derived from World revisions, shared by every
// Store bound to the same World, so the watchers that each read a new
// revision compute them once. A value carries forward to later revisions
// until one changes something it read, or the time it asked to rerun at
// passes. A reader whose snapshot is older than the cache receives the value
// at the newest revision. Values are read-only to their callers. Only read
// transactions use it: a write transaction's own changes are not part of the
// revision it started from.
type Cache struct {
	// engine is the World the values derive from, read without tracking.
	engine world.Engine
	// observer receives optional computation and invalidation metrics.
	observer Observer

	// seqno is the newest revision every entry is known to hold through. It
	// changes only under mtx, and head reads it without mtx.
	seqno atomic.Uint64
	// watched is the newest revision the World's change watch reported
	// (follow), or 0 while no watch feeds the cache and head asks the World.
	watched atomic.Uint64
	// target is the newest revision a background catch-up was asked to
	// reach. The one running catch-up reads it again after each advance.
	target atomic.Uint64
	// catchingUp is set while the one background catch-up runs.
	catchingUp atomic.Bool

	// mtx guards the fields below.
	mtx sync.Mutex
	// entries holds each value that still holds at seqno, by name.
	entries map[string]*revisionEntry
	// advancing is closed when the running catch-up to a newer revision
	// ends; nil when none runs.
	advancing chan struct{}
	// history holds the changes of the latest catch-ups, oldest first, to
	// check a value computed at a revision the cache has since passed.
	history []cacheAdvance
	// typed holds the last key listing of each type typedKeys read, by type.
	typed map[string]*typedKeyIndex
	// keys holds the key indexes KeyIndex built, which each catch-up patches.
	keys map[keyIndexID]*KeyIndex
	// index holds the finished values kept in entries by every read set
	// checking them consults, so a catch-up checks only the values its
	// changes select.
	index *world.ChangeIndex[*revisionEntry]
	// faceted holds the indexed values that read a part by facet, whose
	// parts a catch-up may replace.
	faceted map[*revisionEntry]struct{}
	// facetHolders maps each facet part to the indexed entries that read it
	// by facet, along with their recompute function.
	facetHolders map[*revisionEntry]map[*revisionEntry]func(context.Context, world.WorldState) (any, error)
	// partHolders maps each dependency entry to the indexed entries that
	// directly reference it and transitively reach a facet, so repointing
	// re-indexes only affected dependents instead of scanning c.entries.
	partHolders map[*revisionEntry]map[*revisionEntry]struct{}
	// previous holds, by name, the last built value of each name a reader
	// asked for through recent that the cache no longer holds current, until
	// a finished value replaces it.
	previous map[string]previousValue
	// behind holds, by name and revision, the computations claimed of values
	// read at a revision the cache passed, until each ends.
	behind map[behindKey]*revisionEntry
	// refreshing holds the names a background refresh computes again.
	refreshing map[string]struct{}
	// following ends when the change watch stops feeding the cache
	// (Unfollow); nil while none feeds it. A view reading a value by
	// retirement waits on it too, since no catch-up runs without the watch.
	following     context.Context
	stopFollowing context.CancelFunc
	// moved is closed, and cleared, when anything recent would answer
	// changes: seqno advances, or a finished value replaces a previous one.
	// nil until a waiter asks for it (changed).
	moved chan struct{}

	// budget bounds the bytes charged to kept values, or is 0 for none
	// (WithByteBudget). It is set at construction.
	budget int64
	// charged is the bytes charged to the kept finished values and the
	// previous values, chargedValues the number of kept values charged, and
	// chargedPrevious the part of charged the previous values hold.
	charged         int64
	chargedValues   int
	chargedPrevious int64
	// plain and protected list the charged values eviction may remove,
	// most recently read first; protected holds the ones views wait on by
	// retirement, evicted only once plain is empty.
	plain, protected evictionList
}

// New constructs a cache over an untracked World engine. The caller owns
// authorization and must encode every non-World input, including the principal,
// in each value's key. Only immutable read results may enter the cache.
func New(engine world.Engine, observer Observer, opts ...Option) *Cache {
	c := &Cache{engine: engine, observer: observer}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Engine returns the immutable engine supplying the cached revisions.
func (c *Cache) Engine() world.Engine { return c.engine }

// Seqno returns the newest revision every retained value holds through.
func (c *Cache) Seqno() uint64 { return c.seqno.Load() }
