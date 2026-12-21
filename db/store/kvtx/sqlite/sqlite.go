package store_kvtx_sqlite

import (
	"context"
	"database/sql"
	"os"

	"github.com/s4wave/spacewave/db/kvtx"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	"github.com/s4wave/spacewave/db/store/kvtx/sqlite/common"
)

// Pragmas re-exports common.Pragmas for callers of this package.
type Pragmas = common.Pragmas

// Flow re-exports common.Flow, the values one key family's commits stored and
// freed.
type Flow = common.Flow

// FlowStore is implemented by a store opened with Pragmas.Families that counts
// its committed values by key family.
type FlowStore interface {
	// Flows returns each family's Flow, followed by the keys under none of
	// them, as common.Store.Flows describes.
	Flows() []Flow
}

// Sync re-exports common.Sync, how a store's commits reach the disk.
type Sync = common.Sync

// SyncNormal, SyncFull and SyncOff are the levels common.Sync describes.
const (
	// SyncNormal re-exports common.SyncNormal, the default sync level.
	SyncNormal = common.SyncNormal
	// SyncFull re-exports common.SyncFull.
	SyncFull = common.SyncFull
	// SyncOff re-exports common.SyncOff, for a scratch store.
	SyncOff = common.SyncOff
)

// ErrReadOnly is returned for a write transaction on a store opened with
// Pragmas.ReadOnly.
var ErrReadOnly = common.ErrReadOnly

// Store represents a SQLite-based key-value store. It keeps the commit
// contract the kvtx Volume runs on: ordered commits, grouped durability and a
// writer queue, with atomic commits on a local file.
type Store interface {
	kvtx.Store
	store_kvtx.Store
	kvtx.OrderedCommitStore
	kvtx.AtomicCommitStore
	kvtx.WriterQueueStore
	kvtx.FreePageStore

	// GetDB returns the underlying SQL database connection.
	GetDB() *sql.DB

	// Close closes the database connection.
	Close() error
}

// Open opens a SQLite database store.
// The implementation will be automatically selected based on CGO availability.
func Open(ctx context.Context, path string, table string) (Store, error) {
	return orNil(open(ctx, path, table))
}

// OpenWithPragmas opens a SQLite database store and applies the supplied
// tunable pragmas. The implementation is selected based on build tags.
func OpenWithPragmas(ctx context.Context, path string, table string, pragmas Pragmas) (Store, error) {
	return orNil(openWithPragmas(ctx, path, table, pragmas))
}

// OpenWithMode opens a SQLite database store with file mode.
func OpenWithMode(ctx context.Context, path string, mode os.FileMode, table string) (Store, error) {
	return orNil(openWithMode(ctx, path, mode, table))
}

// NewStore constructs a new key-value store from an existing SQLite database connection.
func NewStore(db *sql.DB, table string) (Store, error) {
	return orNil(newStore(db, table))
}

// orNil returns a nil Store with any error. Each driver returns its concrete
// *Store, so a failed open would otherwise yield a non-nil Store holding a nil
// pointer, and a caller that closes what it opened would panic in Close and
// lose the error.
func orNil(s Store, err error) (Store, error) {
	if err != nil {
		return nil, err
	}
	return s, nil
}
