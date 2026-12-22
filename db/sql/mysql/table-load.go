package mysql

import (
	"context"
	"iter"
	"math"
	"runtime"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	kvtx_block_pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/util/extsort"
)

// sortBudget is the memory that the sorts of one index build or table load
// share before they spill to files.
const sortBudget = 64 << 20

// TableLoader is a write transaction that loads whole tables.
type TableLoader interface {
	// LoadTable fills an empty table with rows in ascending primary key order.
	// See Tx.LoadTable.
	LoadTable(ctx context.Context, database, table string, rows iter.Seq2[sql.Row, error]) error
}

// LoadTable fills an empty table in the page format with rows, whose primary
// keys must be strictly ascending. The table and each of its indexes are built
// once, from the leaves up, so the load writes no page that a later row
// replaces, and its memory does not grow with the number of rows. The stored
// table equals the one that inserting the same rows gives.
//
// Each value is converted to its column's type. LoadTable takes a value for
// every column and applies no default. When rows yields an error or the load
// fails, the table stays empty and the transaction remains usable.
func (t *Tx) LoadTable(ctx context.Context, database, table string, rows iter.Seq2[sql.Row, error]) error {
	// Open the table through the catalog that the transaction's statements use.
	db, err := t.OpenDatabase(ctx, database, false)
	if err != nil {
		return err
	}
	sqlCtx := sql.NewContext(ctx)
	found, ok, err := db.GetTableInsensitive(sqlCtx, table)
	if err != nil {
		return err
	}
	target, isTable := found.(*Table)
	if !ok || !isTable {
		return sql.ErrTableNotFound.New(table)
	}
	return target.load(sqlCtx, rows)
}

// load implements Tx.LoadTable.
func (t *Table) load(ctx *sql.Context, rows iter.Seq2[sql.Row, error]) error {
	// Require an empty table that orders its rows by primary key.
	if err := t.checkLoadable(ctx); err != nil {
		return errors.Wrapf(err, "load table %s", t.name)
	}

	// Build on a detached graph so a failure leaves the table empty.
	dbCtx := GetDbContext(ctx)
	next, err := LoadTable(dbCtx, t.name, t.bcs.DetachRecursive(false, true, false))
	if err != nil {
		return err
	}
	next.sortDir = t.sortDir

	// Publish the loaded table once it is complete.
	if err := next.loadRows(ctx, rows); err != nil {
		return errors.Wrapf(err, "load table %s", t.name)
	}
	return t.replaceRoot(dbCtx, next.bcs)
}

// checkLoadable returns an error unless load can fill the table.
func (t *Table) checkLoadable(ctx *sql.Context) error {
	// Require a writable page table whose rows have keys of their own.
	if t.bcs.GetTransaction().IsReadOnly() {
		return tx.ErrNotWrite
	}
	if t.root.GetFormat() != TableFormat_TABLE_FORMAT_PAGES {
		return errors.Errorf("table format %s does not load in bulk", t.root.GetFormat().String())
	}
	if len(t.schema.PkOrdinals) == 0 {
		return errors.New("a table without a primary key does not load in bulk")
	}

	// Apply held writes, which the detached graph would miss.
	if err := t.flushTrees(GetDbContext(ctx)); err != nil {
		return err
	}

	// Open the row tree.
	part, err := t.rowPartition()
	if err != nil {
		return err
	}
	tree, err := part.BuildTreeTx(GetDbContext(ctx), false)
	if err != nil {
		return err
	}
	defer tree.Discard()

	// Require that no row would be replaced.
	size, err := tree.Size(GetDbContext(ctx))
	if err != nil {
		return err
	}
	if size != 0 {
		return ErrTableNotEmpty
	}
	return nil
}

// loadRows builds the row tree from rows, sorting the entries of each index on
// the way, and then builds each index.
func (t *Table) loadRows(ctx *sql.Context, rows iter.Seq2[sql.Row, error]) error {
	// Start one sort per index within the shared budget.
	sorts := make([]*indexSort, len(t.root.GetIndexes()))
	for i, index := range t.root.GetIndexes() {
		sort, err := t.newIndexSort(index, sortBudget/len(sorts))
		if err != nil {
			return err
		}
		defer sort.close()
		sorts[i] = sort
	}

	// Start a build of the row tree.
	part, err := t.rowPartition()
	if err != nil {
		return err
	}
	loader, err := t.treeLoader(ctx, part.pt.GetRowKeyValue(), part.treeCursor())
	if err != nil {
		return err
	}

	// Stream the rows into it and their entries into the sorts.
	if err := t.streamRows(ctx, rows, loader, sorts); err != nil {
		return err
	}
	if err := loader.Finish(GetDbContext(ctx)); err != nil {
		return err
	}

	// Build each index from its sorted entries.
	for _, sort := range sorts {
		if err := sort.build(ctx); err != nil {
			return err
		}
	}
	t.bcs.SetBlock(t.root, true)
	return t.flushTrees(GetDbContext(ctx))
}

// streamRows adds each row to loader and its index entries to sorts, and stores
// the auto-increment counter that follows the rows.
func (t *Table) streamRows(
	ctx *sql.Context,
	rows iter.Seq2[sql.Row, error],
	loader *kvtx_block_pagetree.Loader,
	sorts []*indexSort,
) error {
	// Convert and store the rows one at a time.
	dbCtx := GetDbContext(ctx)
	primary := t.keyColumns(t.schema.PkOrdinals, nil)
	counter := t.autoIncVal
	n := 0
	for values, err := range rows {
		if err != nil {
			return err
		}
		n++
		row, err := t.convertRow(ctx, values)
		if err != nil {
			return errors.Wrapf(err, "row %d", n)
		}

		// Add the row under its primary key, which the loader requires to
		// follow the key before it.
		key, _, err := primary.encode(ctx, row)
		if err == nil {
			err = primary.format.checkRowKey(key)
		}
		if err != nil {
			return errors.Wrapf(err, "row %d", n)
		}
		data, cursor, err := t.encodeRow(dbCtx, row, nil)
		if err != nil {
			return errors.Wrapf(err, "row %d", n)
		}
		if cursor != nil {
			err = loader.AddCursor(dbCtx, key, cursor, false)
		} else {
			err = loader.Add(dbCtx, key, data)
		}
		if err != nil {
			return errors.Wrapf(err, "row %d", n)
		}

		// Add the row's index entries and count its auto-increment value.
		for _, sort := range sorts {
			if err := sort.add(ctx, row, key); err != nil {
				return errors.Wrapf(err, "row %d", n)
			}
		}
		if counter, err = t.nextAutoIncrement(ctx, row, counter); err != nil {
			return errors.Wrapf(err, "row %d", n)
		}
	}

	// Store the counter that follows the rows.
	if counter == t.autoIncVal {
		return nil
	}
	return t.NewTableEditor(ctx).SetAutoIncrementValue(ctx, counter)
}

// convertRow converts values to the column types, and refuses a value that its
// column cannot hold.
func (t *Table) convertRow(ctx *sql.Context, values sql.Row) (sql.Row, error) {
	// Require a value for every column.
	schema := t.schema.Schema
	if len(values) != len(schema) {
		return nil, sql.ErrInvalidColumnNumber.New(len(schema), len(values))
	}

	// Convert each value, keeping NULL where the column takes it.
	row := make(sql.Row, len(values))
	for i, col := range schema {
		if values[i] == nil {
			if !col.Nullable {
				return nil, sql.ErrInsertIntoNonNullableProvidedNull.New(col.Name)
			}
			continue
		}
		value, inRange, err := col.Type.Convert(ctx, values[i])
		if err != nil {
			return nil, errors.Wrapf(err, "column %s", col.Name)
		}
		if inRange != sql.InRange {
			return nil, sql.ErrValueOutOfRange.New(values[i], col.Type)
		}
		row[i] = value
	}
	return row, nil
}

// treeLoader starts a build of the page tree stored in kv, located at bcs. The
// table holds the tree, so flushTrees ends it.
func (t *Table) treeLoader(ctx *sql.Context, kv *kvtx_block.KeyValueStore, bcs *block.Cursor) (*kvtx_block_pagetree.Loader, error) {
	if _, err := t.openTree(GetDbContext(ctx), kv, bcs, true); err != nil {
		return nil, err
	}
	tree, ok := t.trees[kv].(*kvtx_block_pagetree.Tx)
	if !ok {
		return nil, ErrUnexpectedType
	}
	return tree.NewLoader(GetDbContext(ctx))
}

// indexSort collects the entries of one index of a page table in any order, and
// builds the index from them once.
type indexSort struct {
	// table holds the index.
	table *Table
	// index is the index to build.
	index *TableIndex
	// columns encodes the indexed values of a row.
	columns *keyColumns
	// sorter orders the entries.
	sorter *extsort.Sorter
}

// newIndexSort starts a sort of index's entries that keeps about budget bytes in
// memory. The caller closes it.
func (t *Table) newIndexSort(index *TableIndex, budget int) (*indexSort, error) {
	// Resolve the index columns once for every row.
	ordinals, err := t.indexColumnOrdinals(index.GetColumns())
	if err != nil {
		return nil, err
	}

	// Sort in memory where the platform has no files to spill to.
	if runtime.GOOS == "js" {
		budget = math.MaxInt
	}
	return &indexSort{
		table:   t,
		index:   index,
		columns: t.keyColumns(ordinals, index.GetColumns()),
		sorter:  extsort.New(t.sortDir, budget),
	}, nil
}

// add collects the entry of the row stored at rowKey.
func (s *indexSort) add(ctx *sql.Context, row sql.Row, rowKey []byte) error {
	key, unique, err := s.columns.indexKey(ctx, s.index, row, rowKey)
	if err != nil {
		return err
	}
	return s.sorter.Add(key, s.table.root.GetFormat().indexValue(rowKey, unique))
}

// build replaces the index's tree with the tree of the collected entries. Only
// two rows with the same values in a unique index share an entry key, so an
// entry that does not follow the one before it is a duplicate.
func (s *indexSort) build(ctx *sql.Context) error {
	// Start a build of the index's tree.
	cursor, err := s.table.indexCursor(s.index)
	if err != nil {
		return err
	}
	loader, err := s.table.treeLoader(ctx, s.index.GetKeyValue(), cursor)
	if err != nil {
		return err
	}

	// Stream the sorted entries into it.
	dbCtx := GetDbContext(ctx)
	err = s.sorter.Merge(dbCtx, nil, func(key, value []byte) error {
		return loader.Add(dbCtx, key, value)
	})
	if errors.Is(err, kvtx_block_pagetree.ErrUnsortedKeys) {
		return sql.ErrDuplicateEntry.New(s.index.GetName())
	}
	if err != nil {
		return err
	}
	return loader.Finish(dbCtx)
}

// close removes the files of the sort.
func (s *indexSort) close() {
	_ = s.sorter.Close()
}

// _ is a type assertion
var _ TableLoader = (*Tx)(nil)
