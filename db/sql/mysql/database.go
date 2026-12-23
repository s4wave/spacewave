package mysql

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	namedsbset "github.com/s4wave/spacewave/db/block/sbset"
)

// Database is the block-graph backed SQL db cursor.
//
// Callers that share a read transaction may use it at once. Those of a write
// transaction run one statement at a time.
type Database struct {
	name     string
	readOnly bool
	// format is the format of tables the database creates.
	format TableFormat
	// sortDir is the directory of index sorts' files. See WithSortDir.
	sortDir string
	bcs     *block.Cursor
	root    *DatabaseRoot
	nsbs    *namedsbset.NamedSubBlockSet

	// mtx guards tbls and the table catalog in root and nsbs.
	mtx sync.RWMutex
	// tbls holds the open tables by their stored names.
	tbls map[string]*Table
}

// NewDatabase constructs a new database handle that creates tables in format.
func NewDatabase(ctx context.Context, name string, readOnly bool, format TableFormat, bcs *block.Cursor) (*Database, error) {
	dbr, err := block.UnmarshalBlock[DatabaseRoot](ctx, bcs)
	if err != nil {
		return nil, err
	}
	return &Database{
		name:     name,
		readOnly: readOnly,
		format:   format,
		bcs:      bcs,
		root:     dbr,
		nsbs:     dbr.GetRootTableSet(bcs),
		tbls:     make(map[string]*Table),
	}, nil
}

// Name returns the name.
func (d *Database) Name() string {
	return d.name
}

// IsReadOnly returns whether this database is read-only.
func (d *Database) IsReadOnly() bool {
	return d.readOnly
}

// MarkDirty marks the database root dirty for the next transaction write.
func (d *Database) MarkDirty() {
	d.bcs.SetBlock(d.root, true)
}

// GetTableInsensitive retrieves a table by its case insensitive name.
// Implementations should look for exact (case-sensitive matches) first. If no
// exact matches are found then any table matching the name case insensitively
// should be returned. If there is more than one table that matches a case
// insensitive comparison the resolution strategy is not defined.
func (d *Database) GetTableInsensitive(ctx *sql.Context, tblName string) (sql.Table, bool, error) {
	// Use an open table with the exact name.
	d.mtx.RLock()
	tbl := d.tbls[tblName]
	d.mtx.RUnlock()
	if tbl != nil {
		return tbl, true, nil
	}

	// Hold the catalog while opening the table, so callers at once share one
	// handle, and find its record.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	tble, bcs, err := d.lookupTableLocked(tblName)
	if err != nil || tble == nil {
		return nil, false, err
	}
	tbln := tble.GetName()

	// Share the open handle when the request spells the name in another case.
	// A second handle would not see the writes the first one holds.
	if tbl := d.tbls[tbln]; tbl != nil {
		return tbl, true, nil
	}

	// Load the table root and retain its handle in the database cache.
	ttbl, err := LoadTable(GetDbContext(ctx), tbln, bcs.FollowRef(2, tble.GetRef()))
	if err != nil {
		return nil, false, err
	}
	ttbl.sortDir = d.sortDir
	d.tbls[tbln] = ttbl
	return ttbl, true, nil
}

// lookupTableLocked finds the catalog record of a table and its cursor by the
// exact name, or else by the name in another case. It returns nil when the
// database has no such table. The caller holds mtx.
func (d *Database) lookupTableLocked(name string) (*DatabaseRootTable, *block.Cursor, error) {
	// Find the record.
	record, bcs, found := d.nsbs.LookupByName(name)
	if !found {
		record, bcs, found = d.nsbs.LookupByNameCaseInsensitive(name)
	}
	if !found {
		return nil, nil, nil
	}

	// Require a table record with the name.
	table, ok := record.(*DatabaseRootTable)
	if !ok {
		return nil, nil, ErrUnexpectedType
	}
	if !strings.EqualFold(table.GetName(), name) {
		return nil, nil, errors.Errorf("unexpected table name: %s", table.GetName())
	}
	return table, bcs, nil
}

// tableRef returns the reference of the root of the table with the exact name, or
// an empty reference when the catalog lacks it.
func (d *Database) tableRef(name string) (*block.BlockRef, error) {
	// Hold the catalog while reading it.
	d.mtx.RLock()
	defer d.mtx.RUnlock()

	// Copy the reference, which belongs to the catalog's record.
	record, _, found := d.nsbs.LookupByName(name)
	if !found {
		return nil, nil
	}
	table, ok := record.(*DatabaseRootTable)
	if !ok {
		return nil, ErrUnexpectedType
	}
	return table.GetRef().Clone(), nil
}

// openTables returns the tables that are open now.
func (d *Database) openTables() []*Table {
	d.mtx.RLock()
	defer d.mtx.RUnlock()
	return slices.Collect(maps.Values(d.tbls))
}

// GetTableNames returns the table names of every table in the database.
func (d *Database) GetTableNames(ctx *sql.Context) ([]string, error) {
	// Hold the catalog while reading it.
	d.mtx.RLock()
	defer d.mtx.RUnlock()

	// Copy the names.
	tables := d.root.GetTables()
	names := make([]string, len(tables))
	for i, t := range tables {
		names[i] = t.GetName()
	}
	return names, nil
}

// _ is a type assertion
var (
	_ sql.Database         = (*Database)(nil)
	_ sql.ReadOnlyDatabase = (*Database)(nil)

	// _ sql.StoredProcedureDatabase = ((*Database)(nil))
	// _ sql.TableCopierDatabase    = ((*Database)(nil))
	// _ sql.TemporaryTableDatabase = ((*Database)(nil))
	// _ sql.TransactionDatabase    = ((*Database)(nil))
	// _ sql.TriggerDatabase        = ((*Database)(nil))
	// _ sql.VersionedDatabase      = ((*Database)(nil))
	// _ sql.ViewDatabase = ((*Database)(nil))
)
