// Package measurecache reads and optionally writes Step 0's work/measure.db
// SQLite cache as a local packcopy source. It lives apart from packcopy so the
// runtime, which copies packs for Space backups, does not link the SQLite
// driver.
package measurecache

import (
	"context"
	"database/sql"
	"os"
	"sync"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	store_kvtx_sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
)

const (
	// flushBatchBlocks triggers a SQLite batch commit once this many fetched
	// blocks are buffered in memory.
	flushBatchBlocks = 1000
	// flushBatchBytes triggers a SQLite batch commit once this many encoded
	// bytes are buffered in memory.
	flushBatchBytes = 16 << 20
	// walCheckpointBytes bounds the SQLite WAL file size by triggering a
	// truncating checkpoint once exceeded, since direct DB writes bypass the
	// KV store's background checkpointer.
	walCheckpointBytes int64 = 256 << 20
)

// Source serves blocks from a measure.db SQLite cache before any local
// account-store snapshot or remote B2/S3 source is queried. When opened
// writable, it also persists verified remote blocks into cache(ref, data) in
// batched SQLite transactions so later reads and resumed runs never refetch
// them.
//
// It reads cache(ref, data) and, when a cached block lacks stored refs, falls
// back to edges(child, parent) only if an index leads with parent. Step 0's
// walker keys edges by (child, parent), so without that index each lookup
// scans the whole table; the source then leaves such refs unknown for the
// copier's Typer. An operator who wants the fallback runs
// CREATE INDEX edges_parent ON edges(parent) on a copy of the file.
type Source struct {
	// store owns the SQLite connection lifecycle.
	store store_kvtx_sqlite.Store
	// db is the underlying SQLite handle.
	db *sql.DB
	// walPath is the SQLite WAL path checked for periodic checkpoints.
	walPath string
	// writable reports whether PutStoredBlock writes to the cache table.
	writable bool
	// edgesByParent reports that edges has an index leading with parent, so
	// readEdges is a seek rather than a table scan.
	edgesByParent bool

	// flushMtx serializes SQLite write transactions and WAL checkpoints.
	// Lock order: flushMtx before writeMtx.
	flushMtx sync.Mutex
	// writeMtx guards pending, pendingBytes and flushing.
	writeMtx sync.Mutex
	// pending holds encoded blocks waiting for the next SQLite commit.
	pending map[string][]byte
	// pendingBytes is the total encoded bytes in pending.
	pendingBytes uint64
	// flushing holds encoded blocks currently committing to SQLite so readers
	// never miss a block between swap and commit.
	flushing map[string][]byte

	// hits counts blocks served from the cache.
	hits atomic.Uint64
	// misses counts lookups absent from the cache.
	misses atomic.Uint64
	// written counts remote blocks inserted into the cache.
	written atomic.Uint64
	// writeBytes counts encoded bytes inserted into the cache.
	writeBytes atomic.Uint64
}

// Open opens a measure.db SQLite file read-only for cache-first block reads.
// A Source opened with Open never writes to disk.
func Open(ctx context.Context, path string) (*Source, error) {
	return open(ctx, path, false)
}

// OpenWritable opens a measure.db SQLite file for cache-first reads and
// batched write-through persistence into cache(ref, data). If path exists and
// is not writable, OpenWritable returns an error without modifying it.
func OpenWritable(ctx context.Context, path string) (*Source, error) {
	// Refuse a read-only existing file before opening SQLite.
	if info, err := os.Stat(path); err == nil {
		if info.IsDir() {
			return nil, errors.Errorf("measure cache path %q is a directory", path)
		}
		f, werr := os.OpenFile(path, os.O_WRONLY, 0)
		if werr != nil {
			return nil, errors.Wrap(werr, "measure cache is not writable")
		}
		_ = f.Close()
	}
	return open(ctx, path, true)
}

// open opens the SQLite cache file with read-only or read-write pragmas.
func open(ctx context.Context, path string, writable bool) (*Source, error) {
	// Open the SQLite file with a bounded page cache.
	pragmas := store_kvtx_sqlite.Pragmas{
		CacheSize: -4096,
		TempStore: 1,
		ReadOnly:  !writable,
	}
	store, err := store_kvtx_sqlite.OpenWithPragmas(ctx, path, "scratch", pragmas)
	if err != nil {
		return nil, errors.Wrap(err, "open measure cache")
	}

	// Ensure the cache table exists when writing and inspect edges indexing.
	s := &Source{
		store:    store,
		db:       store.GetDB(),
		walPath:  path + "-wal",
		writable: writable,
	}
	if writable {
		if _, err := s.db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS cache (ref TEXT PRIMARY KEY, data BLOB NOT NULL)"); err != nil {
			_ = store.Close()
			return nil, errors.Wrap(err, "ensure measure cache table")
		}
		s.pending = make(map[string][]byte)
	}
	s.edgesByParent, err = s.hasParentIndex(ctx)
	if err != nil {
		_ = store.Close()
		return nil, errors.Wrap(err, "inspect measure cache edges")
	}
	return s, nil
}

// IsLocal reports that measurecache serves from local disk.
func (s *Source) IsLocal() bool {
	return true
}

// Writable reports whether the cache accepts write-through inserts.
func (s *Source) Writable() bool {
	return s != nil && s.writable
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

// ScanRefs calls fn with the ref of each block committed to the cache, in no
// particular order, from one read of the cache table. A row whose ref does
// not parse is skipped. Blocks still buffered for a write are not scanned.
func (s *Source) ScanRefs(ctx context.Context, fn func(ref *block.BlockRef) error) error {
	// Read the refs alone, never the blocks.
	rows, err := s.db.QueryContext(ctx, "SELECT ref FROM cache")
	if err != nil {
		return errors.Wrap(err, "scan measure cache")
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return errors.Wrap(err, "scan measure cache")
		}
		ref, err := block.UnmarshalBlockRefB58(key)
		if err != nil || ref == nil {
			continue
		}
		if err := fn(ref); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Close flushes any buffered write-through blocks and closes the SQLite handle.
func (s *Source) Close() error {
	// Skip closing an uninitialized source.
	if s == nil || s.store == nil {
		return nil
	}

	// Flush pending blocks before closing the SQLite store.
	flushErr := s.Flush()
	closeErr := s.store.Close()
	if flushErr != nil {
		return flushErr
	}
	return closeErr
}

// Hits returns the number of blocks served from the measure cache.
func (s *Source) Hits() uint64 {
	return s.hits.Load()
}

// Misses returns the number of cache misses.
func (s *Source) Misses() uint64 {
	return s.misses.Load()
}

// Written returns the number of blocks persisted via write-through caching.
func (s *Source) Written() uint64 {
	return s.written.Load()
}

// WriteBytes returns the encoded bytes persisted via write-through caching.
func (s *Source) WriteBytes() uint64 {
	return s.writeBytes.Load()
}

// PutStoredBlock buffers a verified block for batched write-through persistence
// into cache(ref, data). It is a no-op when the cache was opened read-only.
func (s *Source) PutStoredBlock(ref *block.BlockRef, stored *block.StoredBlock) error {
	// Skip writes when opened read-only or given an empty block.
	if s == nil || !s.writable || ref.GetEmpty() || stored == nil {
		return nil
	}

	// Encode the verified block object in the same format Step 0 stores.
	raw, err := block.EncodeBlockObject(stored.Data, stored.Refs, stored.RefsSource.Recorded())
	if err != nil {
		return err
	}

	// Buffer the encoded bytes in memory and flush once the batch fills.
	key := ref.MarshalString()
	s.writeMtx.Lock()
	if _, dup := s.pending[key]; !dup {
		if _, inFlush := s.flushing[key]; !inFlush {
			s.pending[key] = raw
			s.pendingBytes += uint64(len(raw))
		}
	}
	shouldFlush := len(s.pending) >= flushBatchBlocks || s.pendingBytes >= flushBatchBytes
	s.writeMtx.Unlock()
	if shouldFlush {
		return s.Flush()
	}
	return nil
}

// Flush commits all buffered write-through blocks to SQLite in one transaction
// and checkpoints the WAL when it grows past walCheckpointBytes. It uses a
// background context so a signal or budget stop still persists fetched blocks.
func (s *Source) Flush() error {
	// Skip flushing when read-only.
	if s == nil || !s.writable {
		return nil
	}

	// Serialize SQLite writes so concurrent flushes do not contend.
	s.flushMtx.Lock()
	defer s.flushMtx.Unlock()

	// Swap pending into flushing so readers keep seeing every buffered block
	// until the SQLite transaction commits.
	s.writeMtx.Lock()
	if len(s.pending) == 0 {
		s.writeMtx.Unlock()
		return nil
	}
	batch := s.pending
	batchBytes := s.pendingBytes
	s.pending = make(map[string][]byte)
	s.pendingBytes = 0
	s.flushing = batch
	s.writeMtx.Unlock()

	// Commit every buffered row in one SQLite transaction.
	ctx := context.Background()
	err := s.commitBatch(ctx, batch)
	s.writeMtx.Lock()
	if err != nil {
		// Restore uncommitted blocks on error so no data is silently lost.
		for k, v := range batch {
			if _, ok := s.pending[k]; !ok {
				s.pending[k] = v
				s.pendingBytes += uint64(len(v))
			}
		}
	}
	s.flushing = nil
	s.writeMtx.Unlock()
	if err != nil {
		return err
	}

	// Update written counters and bound the WAL size.
	s.written.Add(uint64(len(batch)))
	s.writeBytes.Add(batchBytes)
	s.maybeCheckpointWAL(ctx)
	return nil
}

// commitBatch inserts all rows of batch into cache(ref, data) in one SQLite
// transaction.
func (s *Source) commitBatch(ctx context.Context, batch map[string][]byte) error {
	// Start a write transaction and prepare the insert statement once.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.Wrap(err, "begin measure cache write tx")
	}
	defer func() {
		_ = tx.Rollback()
	}()
	stmt, err := tx.PrepareContext(ctx, "INSERT OR IGNORE INTO cache (ref, data) VALUES (?, ?)")
	if err != nil {
		return errors.Wrap(err, "prepare measure cache insert")
	}
	defer stmt.Close()

	// Insert every block in the batch and commit once.
	for ref, raw := range batch {
		if _, err := stmt.ExecContext(ctx, ref, raw); err != nil {
			return errors.Wrap(err, "insert measure cache block")
		}
	}
	if err := tx.Commit(); err != nil {
		return errors.Wrap(err, "commit measure cache batch")
	}
	return nil
}

// maybeCheckpointWAL truncates the SQLite WAL when it exceeds walCheckpointBytes.
func (s *Source) maybeCheckpointWAL(ctx context.Context) {
	info, err := os.Stat(s.walPath)
	if err != nil || info.Size() < walCheckpointBytes {
		return
	}
	var busy, frames, copied int
	_ = s.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &copied)
}

// lookupPending returns buffered raw bytes for key if not yet committed.
func (s *Source) lookupPending(key string) ([]byte, bool) {
	// Skip locking when the cache is read-only.
	if !s.writable {
		return nil, false
	}

	// Check pending and in-flight flush buffers under writeMtx.
	s.writeMtx.Lock()
	raw, ok := s.pending[key]
	if !ok && s.flushing != nil {
		raw, ok = s.flushing[key]
	}
	s.writeMtx.Unlock()
	return raw, ok
}

// GetStoredBlock looks up ref in the pending write buffer and measure.db's
// cache table. A miss returns (nil, nil) so the copier falls through to the
// next source.
func (s *Source) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Check buffered write-through blocks before querying SQLite.
	key := ref.MarshalString()
	raw, ok := s.lookupPending(key)
	if !ok {
		err := s.db.QueryRowContext(ctx, "SELECT data FROM cache WHERE ref = ?", key).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			s.misses.Add(1)
			return nil, nil
		}
		if err != nil {
			return nil, errors.Wrap(err, "query measure cache")
		}
	}
	return s.decodeRow(ctx, ref, key, raw)
}

// GetStoredBlockBatch looks up refs in the pending write buffer and one
// read-only SQLite transaction with a prepared statement, calling fn once per
// ref.
func (s *Source) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	// Skip SQLite for an empty batch.
	if len(refs) == 0 {
		return nil
	}

	// Open one read-only transaction and prepared statement for the batch.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return errors.Wrap(err, "begin measure cache read tx")
	}
	defer func() {
		_ = tx.Rollback()
	}()
	stmt, err := tx.PrepareContext(ctx, "SELECT data FROM cache WHERE ref = ?")
	if err != nil {
		return errors.Wrap(err, "prepare measure cache select")
	}
	defer stmt.Close()

	// Resolve each ref from memory or SQLite and deliver it to fn.
	for i, ref := range refs {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if ref.GetEmpty() {
			if ferr := fn(i, nil, nil); ferr != nil {
				return ferr
			}
			continue
		}
		key := ref.MarshalString()
		raw, ok := s.lookupPending(key)
		if !ok {
			qerr := stmt.QueryRowContext(ctx, key).Scan(&raw)
			if errors.Is(qerr, sql.ErrNoRows) {
				s.misses.Add(1)
				if ferr := fn(i, nil, nil); ferr != nil {
					return ferr
				}
				continue
			}
			if qerr != nil {
				return errors.Wrap(qerr, "query measure cache batch")
			}
		}
		stored, derr := s.decodeRow(ctx, ref, key, raw)
		if ferr := fn(i, stored, derr); ferr != nil {
			return ferr
		}
	}
	return nil
}

// decodeRow decodes, verifies, and optionally enriches a cached block row.
func (s *Source) decodeRow(ctx context.Context, ref *block.BlockRef, key string, raw []byte) (*block.StoredBlock, error) {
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

// _ checks Source implements block.StoredBlockBatcher.
var _ block.StoredBlockBatcher = (*Source)(nil)
