package mysql

import (
	"context"
	"sync"
	"sync/atomic"

	sqle "github.com/dolthub/go-mysql-server"
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/tx"
)

// Tx contains a transaction against the mysql data store.
type Tx struct {
	// unlock releases the root gate after the transaction's final operation.
	unlock     func()
	commitOnce atomic.Bool
	// store is the committed root this transaction commits to.
	store *storeRoot
	// engine is the store's SQL engine, shared by its transactions.
	engine *sqle.Engine
	write  bool

	root *Root
	tx   *block.Transaction
	bcs  *block.Cursor
	// rmtx guards openDbs and the database catalog in root.
	rmtx sync.RWMutex
	// openDbs holds the open databases by name.
	openDbs map[string]*Database
}

// GetBlockTransaction returns the underlying block transaction.
func (t *Tx) GetBlockTransaction() *block.Transaction {
	return t.tx
}

// Commit commits the transaction to storage.
// Can return an error to indicate tx failure. A write transaction that was
// already committed or discarded returns ErrDiscarded, since this call wrote
// nothing.
func (t *Tx) Commit(ctx context.Context) error {
	// End the transaction once.
	if !t.write {
		t.Discard()
		return nil
	}
	if !t.commitOnce.CompareAndSwap(false, true) {
		return tx.ErrDiscarded
	}
	defer t.unlock()

	// Write the tables and the catalog, then commit their root.
	res, err := t.writeRoot(ctx)
	if err != nil {
		return err
	}
	return t.store.commit(res)
}

// writeRoot writes the open tables and the catalog and returns the reference of
// their root, or nil for an empty catalog.
func (t *Tx) writeRoot(ctx context.Context) (*block.BlockRef, error) {
	// Write the tables first, whose references the catalog holds.
	t.bcs.SetBlock(t.root, true)
	if err := t.flushTables(ctx); err != nil {
		return nil, err
	}

	// Write the catalog.
	res, _, err := t.tx.Write(ctx, true)
	if err != nil || t.root.SizeVT() == 0 {
		return nil, err
	}
	return res, nil
}

// Discard cancels the transaction.
// If called after Commit, does nothing.
// Cannot return an error.
// Can be called unlimited times.
func (t *Tx) Discard() {
	if t.commitOnce.CompareAndSwap(false, true) {
		t.unlock()
	}
}

// DatabaseCount returns the number of databases in the tree.
func (t *Tx) DatabaseCount() int {
	t.rmtx.RLock()
	defer t.rmtx.RUnlock()
	return len(t.root.GetDatabases())
}

// OpenDatabase opens a database with the given name.
//
// If the database does not exist, create is set, and tx is a write tx, the
// database will be created.
func (t *Tx) OpenDatabase(ctx context.Context, name string, create bool) (*Database, error) {
	// Require a database name before opening it in the transaction.
	if name == "" {
		return nil, ErrEmptyDatabaseName
	}

	// Hold the transaction lock while opening the requested database.
	t.rmtx.Lock()
	defer t.rmtx.Unlock()
	readOnly := !t.write
	return t.openDatabaseLocked(ctx, name, create, readOnly)
}

// BuildDatabaseProvider builds the database catalog from the available dbs.
func (t *Tx) BuildDatabaseProvider(ctx context.Context) (sql.DatabaseProvider, error) {
	return &databaseProvider{ctx: ctx, tx: t}, nil
}

// openDatabaseLocked implements OpenDatabase when rmtx is locked by caller.
func (t *Tx) openDatabaseLocked(ctx context.Context, name string, create, readOnly bool) (*Database, error) {
	// Use the transaction cached database when it is already open.
	if d, ok := t.openDbs[name]; ok {
		// note: d may be nil here.
		return d, nil
	}

	// Find or create the named database root within the transaction.
	dbs := t.root.GetRootDbSet(t.bcs)
	nsb, rcs, ok := dbs.LookupByName(name)
	var dsb *RootDb
	if !ok {
		if !create {
			return nil, ErrDatabaseNotFound.New(name)
		}
		if !t.write {
			return nil, tx.ErrNotWrite
		}
		rcs = t.insertDatabaseLocked(name)
	} else {
		dsb, ok = nsb.(*RootDb)
		if !ok {
			return nil, ErrUnexpectedType
		}
		rcs = rcs.FollowRef(2, dsb.GetRef())
	}

	// Load the database root and retain its handle in the transaction.
	return t.loadDatabaseLocked(ctx, name, readOnly, rcs)
}

// loadDatabaseLocked opens the database root at rcs and retains its handle in
// the transaction. The caller holds rmtx.
func (t *Tx) loadDatabaseLocked(ctx context.Context, name string, readOnly bool, rcs *block.Cursor) (*Database, error) {
	// Load the root.
	db, err := NewDatabase(ctx, name, readOnly, t.root.newTableFormat(), rcs)
	if err != nil {
		return nil, err
	}

	// Give the database the store's options and retain its handle.
	db.sortDir = t.store.sortDir
	t.openDbs[name] = db
	return db, nil
}

// insertDatabaseLocked adds an empty database to the catalog and returns the
// cursor at its root. The first database fixes the format of the store's new
// tables. The caller holds rmtx in a write transaction.
func (t *Tx) insertDatabaseLocked(name string) *block.Cursor {
	// Record the store's requested format while no database depends on it.
	if format := t.store.tableFormat; format != 0 && len(t.root.GetDatabases()) == 0 {
		t.root.TableFormat = format
	}

	// Insert the database record and initialize its root block.
	_, rcs := t.root.InsertDatabase(name, nil, t.bcs)
	t.bcs.SetBlock(t.root, true)
	rcs = rcs.FollowRef(2, nil)
	rcs.SetBlock(NewDatabaseRootBlock(), true)
	return rcs
}

// Warm reads the stored pages that committing the transaction's writes would
// rewrite, and commits nothing. A caller that rehearses a write warms it and
// discards the transaction, which costs none of the encoding, hashing and
// storing that Commit does. Tables without page trees warm nothing.
func (t *Tx) Warm(ctx context.Context) error {
	for _, table := range t.openTables() {
		if err := table.warmTrees(ctx); err != nil {
			return err
		}
	}
	return nil
}

// TableRef returns the reference of a table's root as the transaction opened
// the store, or an empty reference when the store lacks the table. Equal
// references mean equal rows and definitions, so a caller that has checked a
// table's contents need not read them again while the reference stays.
func (t *Tx) TableRef(ctx context.Context, database, table string) (*block.BlockRef, error) {
	// Open the database.
	db, err := t.OpenDatabase(ctx, database, false)
	if err != nil {
		if ErrDatabaseNotFound.Is(err) {
			return nil, nil
		}
		return nil, err
	}
	return db.tableRef(table)
}

// flushTables applies the writes that open tables hold in their trees to the
// block graph. Commit calls it before it writes the graph.
func (t *Tx) flushTables(ctx context.Context) error {
	for _, table := range t.openTables() {
		if err := table.flushTrees(ctx); err != nil {
			return err
		}
	}
	return nil
}

// openTables returns the tables that the transaction has open in any database.
func (t *Tx) openTables() []*Table {
	// Hold the catalog while reading it.
	t.rmtx.RLock()
	defer t.rmtx.RUnlock()

	// Collect the tables of each database.
	var tables []*Table
	for _, db := range t.openDbs {
		if db != nil {
			tables = append(tables, db.openTables()...)
		}
	}
	return tables
}
