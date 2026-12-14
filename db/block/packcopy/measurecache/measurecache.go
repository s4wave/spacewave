// Package measurecache reads Step 0's work/measure.db SQLite cache as a
// packcopy source. It lives apart from packcopy so the runtime, which copies
// packs for Space backups, does not link the SQLite driver.
package measurecache

import (
	"context"
	"database/sql"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	store_kvtx_sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
)

// Source serves blocks from Step 0's work/measure.db SQLite cache
// before any local account-store snapshot or remote B2/S3 source is queried.
// It reads cache(ref, data) and, when a cached block lacks stored refs, falls
// back to edges(child, parent) only if an index leads with parent. Step 0's
// walker keys edges by (child, parent), so without that index each lookup
// scans the whole table; the source then leaves such refs unknown for the
// copier's Typer. An operator who wants the fallback runs
// CREATE INDEX edges_parent ON edges(parent) on a copy of the file.
type Source struct {
	// store owns the SQLite connection lifecycle.
	store store_kvtx_sqlite.Store
	// db is the underlying read handle.
	db *sql.DB
	// edgesByParent reports that edges has an index leading with parent, so
	// readEdges is a seek rather than a table scan.
	edgesByParent bool
	// hits counts blocks served from the cache.
	hits atomic.Uint64
	// misses counts lookups absent from the cache.
	misses atomic.Uint64
}

// Open opens a measure.db SQLite file for cache-first block reads.
func Open(ctx context.Context, path string) (*Source, error) {
	// Open the SQLite file with a bounded page cache.
	store, err := store_kvtx_sqlite.OpenWithPragmas(ctx, path, "scratch", store_kvtx_sqlite.Pragmas{
		CacheSize: -4096,
		TempStore: 1,
	})
	if err != nil {
		return nil, errors.Wrap(err, "open measure cache")
	}
	s := &Source{store: store, db: store.GetDB()}
	s.edgesByParent, err = s.hasParentIndex(ctx)
	if err != nil {
		_ = store.Close()
		return nil, errors.Wrap(err, "inspect measure cache edges")
	}
	return s, nil
}

// EdgesByParent reports whether cached blocks without refs take their children
// from the edges table.
func (s *Source) EdgesByParent() bool {
	return s.edgesByParent
}

// hasParentIndex reports whether edges exists with an index, the primary key
// included, whose first column is parent. A missing edges table is false.
func (s *Source) hasParentIndex(ctx context.Context) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_index_list('edges') AS l
JOIN pragma_index_info(l.name) AS i WHERE i.seqno = 0 AND i.name = 'parent'`).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// Close closes the underlying SQLite handle.
func (s *Source) Close() error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.Close()
}

// Hits returns the number of blocks served from the measure cache.
func (s *Source) Hits() uint64 {
	return s.hits.Load()
}

// Misses returns the number of cache misses.
func (s *Source) Misses() uint64 {
	return s.misses.Load()
}

// GetStoredBlock looks up ref in measure.db's cache table. A miss returns
// (nil, nil) so the copier falls through to the next source.
func (s *Source) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Query cache(ref, data) by marshaled block ref string.
	key := ref.MarshalString()
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT data FROM cache WHERE ref = ?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		s.misses.Add(1)
		return nil, nil
	}
	if err != nil {
		return nil, errors.Wrap(err, "query measure cache")
	}

	// Decode and verify the cached block bytes.
	stored, err := block.DecodeBlockObject(raw)
	if err != nil {
		return nil, &block.CorruptError{Ref: ref}
	}
	if err := ref.VerifyData(stored.Data, false); err != nil {
		return nil, &block.CorruptError{Ref: ref}
	}

	// If the cached object carries no refs, try measure.db's edges table
	// when an index makes the lookup a seek.
	if stored.RefsSource == block.RefsUnknown && s.edgesByParent {
		if children, ok, err := s.readEdges(ctx, key); err == nil && ok {
			stored.Refs = children
			stored.RefsSource = block.RefsListed
		}
	}
	s.hits.Add(1)
	return stored, nil
}

// readEdges reads child refs for parent from measure.db's edges table when
// present.
func (s *Source) readEdges(ctx context.Context, parent string) ([]*block.BlockRef, bool, error) {
	// Query edges(child, parent) for this parent ref.
	rows, err := s.db.QueryContext(ctx, "SELECT child FROM edges WHERE parent = ?", parent)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	// Parse each child ref string.
	var children []*block.BlockRef
	for rows.Next() {
		var childStr string
		if err := rows.Scan(&childStr); err != nil {
			return nil, false, err
		}
		childRef, err := block.UnmarshalBlockRefB58(childStr)
		if err != nil {
			return nil, false, err
		}
		children = append(children, childRef)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return children, len(children) > 0, nil
}
