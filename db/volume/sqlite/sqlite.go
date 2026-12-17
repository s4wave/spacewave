package volume_sqlite

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"

	"github.com/s4wave/spacewave/db/coord"
	coord_filelock "github.com/s4wave/spacewave/db/coord/filelock"
	kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	skvtx "github.com/s4wave/spacewave/db/store/kvtx"
	sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
	kvtx_vlogger "github.com/s4wave/spacewave/db/store/kvtx/vlogger"
	"github.com/s4wave/spacewave/db/volume"
	kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/sirupsen/logrus"
)

// Sqlite implements a SqliteDB backed volume.
type Sqlite = kvtx.Volume

// NewSqlite builds a new Sqlite volume, opening the database.
func NewSqlite(
	ctx context.Context,
	le *logrus.Entry,
	conf *Config,
) (*Sqlite, error) {
	return NewSqliteWithOptions(ctx, le, conf, Options{})
}

// Options sets how NewSqliteWithOptions opens a Volume beyond its Config.
type Options struct {
	// WALCheckpointBytes bounds the write-ahead log, as
	// sqlite.Pragmas.WALCheckpointBytes describes. 0 keeps the store's
	// default bound. A Volume whose log grows megabytes a second wants a bound
	// above the default bound, so the Volume checkpoints less often.
	WALCheckpointBytes int64
}

// NewSqliteWithOptions builds a Sqlite volume as NewSqlite does, with opts
// applied.
func NewSqliteWithOptions(
	ctx context.Context,
	le *logrus.Entry,
	conf *Config,
	opts Options,
) (*Sqlite, error) {
	// Lay out the Volume's keys, so the store counts the values of each of
	// its key families.
	keys, err := kvkey.NewKVKey(conf.GetKvKeyOpts())
	if err != nil {
		return nil, err
	}
	families := kvtx.ValueFamilies(keys)
	prefixes := make([][]byte, len(families))
	for i, f := range families {
		prefixes[i] = f.Prefix
	}

	// Open the SQLite store with the configured cache and database layout.
	pragmas := sqlite.Pragmas{
		CacheSize:          conf.GetCacheSize(),
		MmapSize:           conf.GetMmapSize(),
		TempStore:          int32(conf.GetTempStore()),
		PageSize:           conf.GetPageSize(),
		WALCheckpointBytes: opts.WALCheckpointBytes,
		Families:           prefixes,
	}
	store, err := sqlite.OpenWithPragmas(ctx, conf.GetPath(), conf.GetTable(), pragmas)
	if err != nil {
		return nil, err
	}

	// Wrap the opened store as a volume with database deletion support.
	path := conf.GetPath()
	vol, err := NewWithStore(ctx, le, conf, store, func() error { return os.Remove(path) }, func(_ string, inner coord.Coordinator) coord.Coordinator {
		return coord_filelock.NewCoordinator(filepath.Dir(path), path+"\x00"+conf.GetTable(), inner)
	})
	if err != nil {
		return nil, err
	}

	return vol, nil
}

// Store combines a KV transaction store with its physical SQLite pool.
type Store interface {
	skvtx.Store
	// GetDB returns the pool owned by this store.
	GetDB() *sql.DB
	// Close flushes pending commits, stops the store's background work and
	// closes the pool.
	Close() error
}

// NewWithStore takes ownership of an opened SQLite store, including on failure.
// The opener configures durability and coordinates access to the backing path.
func NewWithStore(
	ctx context.Context,
	le *logrus.Entry,
	conf *Config,
	store Store,
	deleteFn func() error,
	coordinate ...func(string, coord.Coordinator) coord.Coordinator,
) (*Sqlite, error) {
	// Configure the volume key namespace while taking ownership of the store.
	db := store.GetDB()
	kvkey, err := kvkey.NewKVKey(conf.GetKvKeyOpts())
	if err != nil {
		_ = store.Close()
		return nil, err
	}

	// Enable transaction logging when requested by the volume configuration.
	var vstore skvtx.Store = store
	if conf.GetVerbose() {
		vstore = kvtx_vlogger.NewVLogger(le, vstore)
	}

	// Report the values a store opened with the Volume's key families counts.
	var flows func(*volume.VolumeFlows)
	if fs, ok := store.(sqlite.FlowStore); ok {
		families := kvtx.ValueFamilies(kvkey)
		flows = func(f *volume.VolumeFlows) {
			f.Values = valueFlows(families, fs.Flows())
		}
	}

	// Build the volume with SQLite storage statistics and pool cleanup.
	var policy func(string, coord.Coordinator) coord.Coordinator
	if len(coordinate) != 0 {
		policy = coordinate[0]
	}
	vol, err := kvtx.NewVolumeWithBackend(
		policy, nil, flows,
		ctx,
		ControllerID,
		kvkey,
		vstore,
		conf.GetStoreConfig(),
		conf.GetNoGenerateKey() || conf.GetVolumeConfig().GetNoGenerateKey(),
		conf.GetNoWriteKey(),
		func(ctx context.Context) (*volume.StorageStats, error) {
			// Measure the SQLite database footprint from its page count and page size.
			var pageCount, pageSize uint64
			if err := db.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pageCount); err != nil {
				return nil, err
			}
			if err := db.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
				return nil, err
			}

			// Count stored blocks in a read transaction for the volume statistics.
			tx, err := store.NewTransaction(ctx, false)
			if err != nil {
				return nil, err
			}
			defer tx.Discard()
			count, err := tx.Size(ctx)
			if err != nil {
				return nil, err
			}

			return &volume.StorageStats{
				TotalBytes: pageCount * pageSize,
				BlockCount: count,
			}, nil
		},
		store.Close,
		deleteFn,
	)
	if err != nil {
		return nil, err
	}
	return vol, nil
}

// valueFlows labels the flows a store opened with families counted. The last
// flow counts the keys under none of the family prefixes. A store opened
// without families counted none.
func valueFlows(families []kvtx.ValueFamily, flows []sqlite.Flow) []volume.ValueFlow {
	out := make([]volume.ValueFlow, len(flows))
	for i, f := range flows {
		name := "other"
		if i < len(families) {
			name = families[i].Name
		}
		out[i] = volume.ValueFlow{Family: name, Written: uint64(f.Written), Freed: uint64(f.Freed)} // #nosec G115 -- a flow is not negative.
	}
	return out
}

// _ is a type assertion
var (
	_ volume.Volume   = (*Sqlite)(nil)
	_ kvtx.KvtxVolume = (*Sqlite)(nil)
)
