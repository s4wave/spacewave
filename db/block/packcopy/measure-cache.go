package packcopy

import (
	"context"
	"database/sql"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	store_kvtx_sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
)

// MeasureCacheSource serves blocks from Step 0's work/measure.db SQLite cache
// before any local account-store snapshot or remote B2/S3 source is queried.
// It reads cache(ref, data) and, when a cached block lacks stored refs, falls
// back to edges(child, parent) if that table exists.
type MeasureCacheSource struct {
	// store owns the SQLite connection lifecycle.
	store store_kvtx_sqlite.Store
	// db is the underlying read handle.
	db *sql.DB
	// hits counts blocks served from the cache.
	hits atomic.Uint64
	// misses counts lookups absent from the cache.
	misses atomic.Uint64
}

// OpenMeasureCache opens a measure.db SQLite file for cache-first block reads.
func OpenMeasureCache(ctx context.Context, path string) (*MeasureCacheSource, error) {
	// Open the SQLite file with a bounded page cache.
	store, err := store_kvtx_sqlite.OpenWithPragmas(ctx, path, "scratch", store_kvtx_sqlite.Pragmas{
		CacheSize: -4096,
		TempStore: 1,
	})
	if err != nil {
		return nil, errors.Wrap(err, "open measure cache")
	}
	return &MeasureCacheSource{store: store, db: store.GetDB()}, nil
}

// Close closes the underlying SQLite handle.
func (s *MeasureCacheSource) Close() error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.Close()
}

// Hits returns the number of blocks served from the measure cache.
func (s *MeasureCacheSource) Hits() uint64 {
	return s.hits.Load()
}

// Misses returns the number of cache misses.
func (s *MeasureCacheSource) Misses() uint64 {
	return s.misses.Load()
}

// GetStoredBlock looks up ref in measure.db's cache table. A miss returns
// (nil, nil) so the copier falls through to the next source.
func (s *MeasureCacheSource) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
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

	// If the cached object carries no refs, try measure.db's edges table.
	if stored.RefsSource == block.RefsUnknown {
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
func (s *MeasureCacheSource) readEdges(ctx context.Context, parent string) ([]*block.BlockRef, bool, error) {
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

// _ checks MeasureCacheSource implements Source.
var _ Source = (*MeasureCacheSource)(nil)
