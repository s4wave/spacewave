package mysql

import (
	"context"
	"io"
	"iter"
	"slices"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
)

// errStopChanges ends a walk whose consumer took the last change it wanted.
var errStopChanges = errors.New("stop walking changes")

// RowChange is one row that differs between two roots of a store.
type RowChange struct {
	// Before is the row at the older root, or nil when it was inserted.
	Before sql.Row
	// After is the row at the newer root, or nil when it was deleted.
	After sql.Row
}

// ChangeReader is a read transaction that tells which rows changed.
type ChangeReader interface {
	// RootRef returns the root the transaction reads. See Tx.RootRef.
	RootRef() *block.BlockRef
	// KeepRoot keeps that root comparable. See Tx.KeepRoot.
	KeepRoot(ctx context.Context) (func(), error)
	// TableRef returns the reference of a table's root. See Tx.TableRef.
	TableRef(ctx context.Context, database, table string) (*block.BlockRef, error)
	// ChangedRows yields the rows changed since an older root. See Tx.ChangedRows.
	ChangedRows(ctx context.Context, older *block.BlockRef, database, table string) iter.Seq2[RowChange, error]
}

// RootRef returns the root that a read transaction reads, or an empty reference
// for an empty store. A caller keeps it beside what it computed from the
// transaction's rows, and passes it to ChangedRows of a later transaction.
func (t *Tx) RootRef() *block.BlockRef {
	return t.bcs.GetRef().Clone()
}

// KeepRoot keeps the root a read transaction reads comparable by ChangedRows
// after the transaction ends, until the returned release. A store that writes
// only the roots a checkpoint covers otherwise drops a root replaced before the
// next one. It holds the root's blocks in memory while they are not stored, and
// writes nothing. A stored block may still be freed once nothing else holds it,
// and ChangedRows then yields ErrChangesUnknown.
func (t *Tx) KeepRoot(ctx context.Context) (func(), error) {
	if t.write {
		return nil, errors.New("keeping a root needs a read transaction")
	}
	return block.PinRoot(block.WithMemoryPin(ctx), t.tx.GetStoreOps(), t.bcs.GetRef())
}

// ChangedRows yields each row of a table that differs between older, an earlier
// root of the store, and the root this read transaction reads. It yields them in
// primary key order, with changed key columns as a deletion and an insertion. A
// table that older lacks yields all its rows as inserted.
//
// It skips every page the two roots share, so it reads only the pages above the
// changed rows, and it holds one path of them at a time.
//
// It yields ErrChangesUnknown when a block is gone or the table's definition
// changed. The caller then drops the changes it got and reads the whole table. A
// block missing from the newer root is reported the same way, since that read
// fails in turn. An error is the last thing yielded.
func (t *Tx) ChangedRows(ctx context.Context, older *block.BlockRef, database, table string) iter.Seq2[RowChange, error] {
	return func(yield func(RowChange, error) bool) {
		// Stop the walk when the consumer stops.
		err := t.walkChangedRows(ctx, older, database, table, func(change RowChange) error {
			if !yield(change, nil) {
				return errStopChanges
			}
			return nil
		})
		if err == nil || errors.Is(err, errStopChanges) {
			return
		}

		// Tell the caller to rebuild when a compared block is gone.
		if errors.Is(err, block.ErrNotFound) {
			err = errors.Wrap(ErrChangesUnknown, err.Error())
		}
		yield(RowChange{}, errors.Wrapf(err, "changes of table %s", table))
	}
}

// walkChangedRows calls fn with each change that ChangedRows yields.
func (t *Tx) walkChangedRows(
	ctx context.Context,
	older *block.BlockRef,
	database, table string,
	fn func(RowChange) error,
) error {
	// Compare committed roots only: a write transaction has pages in no root.
	if t.write {
		return errors.New("changed rows need a read transaction")
	}

	// Compare the table's references, which are equal for equal rows and
	// definitions, before opening the table or its trees.
	previous, err := t.at(ctx, older)
	if err != nil {
		return err
	}
	olderRef, err := previous.TableRef(ctx, database, table)
	if err != nil {
		return err
	}
	ref, err := t.TableRef(ctx, database, table)
	if err != nil {
		return err
	}
	if !ref.GetEmpty() && ref.EqualsRef(olderRef) {
		return nil
	}

	// Open the table at both roots.
	sqlCtx := sql.NewContext(ctx)
	after, err := t.openTable(sqlCtx, database, table)
	if err != nil {
		return err
	}
	if after == nil {
		return sql.ErrTableNotFound.New(table)
	}
	before, err := previous.openTable(sqlCtx, database, table)
	if err != nil {
		return err
	}

	// Yield every row of a table that is new.
	if before == nil {
		return after.walkRows(sqlCtx, func(row sql.Row) error {
			return fn(RowChange{After: row})
		})
	}

	// Compare rows only where equal keys and values mean equal rows.
	if !before.sameDefinition(after) {
		return errors.Wrap(ErrChangesUnknown, "the table was redefined")
	}
	return walkTableChanges(sqlCtx, before, after, fn)
}

// at opens a read transaction at an earlier root of the store. It is valid until
// t ends, and needs no Discard.
func (t *Tx) at(ctx context.Context, ref *block.BlockRef) (*Tx, error) {
	btx, bcs := t.tx.ReadAt(ref)
	root, err := block.UnmarshalBlock[Root](ctx, bcs)
	if err != nil {
		return nil, err
	}
	return &Tx{
		store:   t.store,
		engine:  t.engine,
		root:    root,
		tx:      btx,
		bcs:     bcs,
		openDbs: make(map[string]*Database),
		unlock:  func() {},
	}, nil
}

// openTable opens a table by name, or returns nil when the transaction's root
// has no such table.
func (t *Tx) openTable(ctx *sql.Context, database, table string) (*Table, error) {
	// Treat a database that does not exist as one without tables.
	db, err := t.OpenDatabase(ctx, database, false)
	if err != nil {
		if ErrDatabaseNotFound.Is(err) {
			return nil, nil
		}
		return nil, err
	}

	// Require a stored table rather than a view.
	found, ok, err := db.GetTableInsensitive(ctx, table)
	if err != nil || !ok {
		return nil, err
	}
	stored, ok := found.(*Table)
	if !ok {
		return nil, ErrUnexpectedType
	}
	return stored, nil
}

// sameDefinition reports whether both tables encode a row the same way under the
// same key, so that their trees are comparable.
func (t *Table) sameDefinition(other *Table) bool {
	return t.root.GetFormat() == other.root.GetFormat() &&
		t.root.GetCollationId() == other.root.GetCollationId() &&
		slices.Equal(t.root.GetPrimaryKeyOrdinals(), other.root.GetPrimaryKeyOrdinals()) &&
		t.root.GetTableSchema().EqualVT(other.root.GetTableSchema())
}

// walkRows calls fn with every row of the table in key order.
func (t *Table) walkRows(ctx *sql.Context, fn func(sql.Row) error) error {
	// Open the partition that stores every row.
	part, err := t.rowPartition()
	if err != nil {
		return err
	}
	rows, err := part.IterateRows(ctx)
	if err != nil {
		return err
	}
	defer rows.Close(ctx)

	// Pass on each row until the end.
	for {
		row, err := rows.Next(ctx)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := fn(row); err != nil {
			return err
		}
	}
}

// walkTableChanges calls fn with each row that differs between two tables of the
// same definition, in key order.
func walkTableChanges(ctx *sql.Context, before, after *Table, fn func(RowChange) error) error {
	// Locate the row trees at both roots.
	dbCtx := GetDbContext(ctx)
	beforePart, err := before.rowPartition()
	if err != nil {
		return err
	}
	afterPart, err := after.rowPartition()
	if err != nil {
		return err
	}

	// Decode the rows of a page table from the leaves the comparison loads.
	everyKey := []kvtx_block.KeyRange{{}}
	if before.root.GetFormat() == TableFormat_TABLE_FORMAT_PAGES {
		return kvtx_block.WalkChangedEntriesIn(dbCtx, beforePart.treeCursor(), afterPart.treeCursor(), everyKey, func(entry kvtx_block.ChangedEntry) error {
			// Pass on the row at each root, nil where the key is absent.
			old, err := before.changedRow(ctx, entry.Before)
			if err != nil {
				return err
			}
			row, err := after.changedRow(ctx, entry.After)
			if err != nil {
				return err
			}
			return fn(RowChange{Before: old, After: row})
		})
	}

	// Open a reader over each tree for the row blocks at the changed keys.
	beforeRows, err := beforePart.BuildTreeTx(dbCtx, false)
	if err != nil {
		return err
	}
	defer beforeRows.Discard()
	afterRows, err := afterPart.BuildTreeTx(dbCtx, false)
	if err != nil {
		return err
	}
	defer afterRows.Discard()

	// Compare the trees over every key.
	return kvtx_block.WalkChangedKeysIn(dbCtx, beforePart.treeCursor(), afterPart.treeCursor(), everyKey, func(key []byte) error {
		// Read the row from both trees. The comparison already loaded its pages.
		old, err := before.treeRow(ctx, beforeRows, key)
		if err != nil {
			return err
		}
		row, err := after.treeRow(ctx, afterRows, key)
		if err != nil {
			return err
		}
		return fn(RowChange{Before: old, After: row})
	})
}

// changedRow decodes a row of a page table from a value a comparison located,
// or returns nil for an absent one.
func (t *Table) changedRow(sctx *sql.Context, value kvtx_block.ChangedValue) (sql.Row, error) {
	// Read a row with chunked values through its own block.
	ctx := GetDbContext(sctx)
	if !value.Exists() {
		return nil, nil
	}
	if value.IsBlock() {
		return t.blockRow(ctx, sctx, value.Cursor(), nil)
	}

	// Decode any other row from its bytes, which decoding copies from.
	data, err := value.Bytes(ctx)
	if err != nil {
		return nil, err
	}
	return t.encodedRow(ctx, sctx, data, nil, func() (*block.Cursor, error) {
		return value.Cursor(), nil
	})
}

// _ is a type assertion
var _ ChangeReader = (*Tx)(nil)
