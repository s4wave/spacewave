package common

// Pragmas configures tunable SQLite pragmas applied during Open, and the shape
// of a table Open creates. A zero value leaves SQLite's compiled default in
// place.
type Pragmas struct {
	// Sync selects how a commit reaches the disk. Connectors that open
	// several physical connections must configure each one.
	Sync Sync
	// CacheSize sets the SQLite cache_size pragma. Positive = pages,
	// negative = KiB. 0 leaves the SQLite default.
	CacheSize int32
	// MmapSize sets the SQLite mmap_size pragma in bytes. 0 leaves the
	// SQLite default (mmap disabled).
	MmapSize int64
	// DisableMmap explicitly disables memory mapping on every connection.
	// DisableMmap overrides MmapSize. The zero-value policy of existing
	// callers is unchanged.
	DisableMmap bool
	// TempStore sets the SQLite temp_store pragma. Valid values are 0
	// (DEFAULT), 1 (FILE), 2 (MEMORY). 0 leaves the SQLite default.
	TempStore int32
	// PageSize sets the SQLite page_size pragma in bytes. Must be a power
	// of two between 512 and 65536. 0 leaves the SQLite default. Only
	// effective on a fresh database.
	PageSize int32
	// WithoutRowID creates a missing table as WITHOUT ROWID, so each row is
	// stored once, in the key's B-tree, instead of in a rowid table plus a key
	// index. It suits many small rows, but SQLite advises against it for
	// rows larger than about a twentieth of a page. An existing table keeps
	// its shape.
	WithoutRowID bool
	// WALCheckpointBytes bounds the write-ahead log: journal_size_limit
	// truncates the log to it whenever SQLite restarts it, and once the
	// store's background checkpoint has copied all of a log past it, the
	// next commit restarts it from its start. Under constant reads and heavy
	// writes SQLite may never restart the log, which can then grow without
	// bound.
	// 0 uses DefaultWALCheckpointBytes.
	WALCheckpointBytes int64
	// Families are key prefixes whose committed value bytes the store counts
	// for Store.Flows: each write it commits reads the length of the value it
	// replaces or deletes, one index lookup on a page the write dirties
	// anyway. Nil counts nothing and reads nothing more.
	Families [][]byte
	// ReadOnly opens an existing table for reads beside another process
	// that writes the file. Every connection opens the file read-only and
	// runs query_only, so none writes it or checkpoints its log, even the
	// last to close. The store refuses write transactions, which would take
	// SQLite's write lock from the writer, and Open neither changes the
	// journal mode nor creates the table. The other pragmas that shape a
	// file, such as PageSize, are ignored.
	ReadOnly bool
}

// Sync is how a store's commits reach the disk.
type Sync int32

const (
	// SyncNormal runs synchronous=NORMAL, and Commit waits for a grouped
	// flush of the WAL, as Store describes: a crash loses no committed
	// write.
	SyncNormal Sync = iota
	// SyncFull runs synchronous=FULL, which also syncs the WAL at each
	// commit inside SQLite.
	SyncFull
	// SyncOff runs synchronous=OFF and never flushes the WAL, so a commit
	// waits on no disk. A process crash loses nothing, but a power loss or
	// an operating system crash may lose any commit and can corrupt the
	// file. It suits a scratch store whose owner can rebuild it.
	SyncOff
)
