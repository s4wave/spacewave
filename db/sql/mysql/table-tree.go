package mysql

import (
	"context"
	"fmt"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	kvtx_block_pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
	"github.com/s4wave/spacewave/db/tx"
)

// flushTx is a tree transaction that buffers its writes until Flush applies
// them to the block graph.
type flushTx interface {
	kvtx.BlockTx
	// Flush applies the buffered writes to the tree's root.
	Flush(ctx context.Context) error
}

// heldTree lends a tree the table keeps open. Ending the loan leaves the tree
// and its buffered writes with the table.
type heldTree struct {
	flushTx
}

// Commit returns the tree to its table, which applies the writes later.
func (heldTree) Commit(context.Context) error { return nil }

// Discard returns the tree to its table without dropping its writes.
func (heldTree) Discard() {}

// openTree opens the tree stored in kv, located at bcs.
//
// A page tree applies its buffered writes in one pass, and rewrites every page
// from the root down to a changed leaf each time it does. A write transaction
// therefore opens each page tree once, shares it between readers and writers so
// they see one state, and applies its writes in flushTrees.
func (t *Table) openTree(
	ctx context.Context,
	kv *kvtx_block.KeyValueStore,
	bcs *block.Cursor,
	write bool,
) (kvtx.BlockTx, error) {
	// Refuse a write that no commit would store.
	if write {
		if t.bcs.GetTransaction().IsReadOnly() {
			return nil, tx.ErrNotWrite
		}
		if t.flushErr != nil {
			return nil, t.flushErr
		}
	}

	// Open a separate tree where no write waits in a buffer.
	if t.root.GetFormat() != TableFormat_TABLE_FORMAT_PAGES || t.bcs.GetTransaction().IsReadOnly() {
		return kv.BuildKvTransaction(ctx, bcs, write)
	}

	// Lend the tree the table already holds.
	if tree := t.trees[kv]; tree != nil {
		return heldTree{tree}, nil
	}

	// Open the tree for the rest of the write transaction.
	tree, err := kv.BuildKvTransaction(ctx, bcs, true)
	if err != nil {
		return nil, err
	}
	held, ok := tree.(flushTx)
	if !ok {
		tree.Discard()
		return nil, ErrUnexpectedType
	}
	if t.trees == nil {
		t.trees = make(map[*kvtx_block.KeyValueStore]flushTx)
	}
	t.trees[kv] = held
	return heldTree{held}, nil
}

// flushTrees applies the writes of every held tree to the table's block graph
// and stops holding them. An error is final: the writes stay in a tree that can
// no longer apply them, so the table refuses further writes and every later
// flushTrees, the commit's included, returns the error. A statement that leaves
// the transaction open calls settleTrees instead.
func (t *Table) flushTrees(ctx context.Context) error {
	for _, tree := range t.trees {
		if err := tree.Flush(ctx); err != nil {
			t.flushErr = err
			return err
		}
	}
	t.trees = nil
	return nil
}

// settleTrees applies the writes of every held tree as flushTrees does, before a
// statement reads, copies or moves the table's block graph. Canceling the
// statement leaves the held writes ready for the commit: the cancelable part
// only reads the pages to rewrite, and the rewrite then finds them in memory.
func (t *Table) settleTrees(ctx context.Context) error {
	// Read the pages while the statement may still stop.
	if len(t.trees) == 0 {
		return nil
	}
	if err := t.warmTrees(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// Rewrite them whether or not the statement goes on.
	return t.flushTrees(context.WithoutCancel(ctx))
}

// warmTrees reads the stored pages that flushTrees would rewrite.
func (t *Table) warmTrees(ctx context.Context) error {
	for _, tree := range t.trees {
		pages, ok := tree.(*kvtx_block_pagetree.Tx)
		if !ok {
			continue
		}
		if err := pages.Warm(ctx); err != nil {
			return err
		}
	}
	return nil
}

// setTreeRow stores row under key.
func (t *Table) setTreeRow(
	ctx context.Context,
	tree kvtx.BlockTx,
	key []byte,
	row sql.Row,
	opts *blob.BuildBlobOpts,
) error {
	data, cursor, err := t.encodeRow(ctx, row, opts)
	if err != nil {
		return err
	}
	if cursor != nil {
		return tree.SetCursorAtKey(ctx, key, cursor, false)
	}
	return tree.Set(ctx, key, data)
}

// encodeRow returns the value a tree stores for row: the encoded row, or the
// cursor at its block. The page format holds the encoded row in the tree. A row
// with a value too large to store inline refers to further blocks, so either
// format stores it as a block of its own.
func (t *Table) encodeRow(ctx context.Context, row sql.Row, opts *blob.BuildBlobOpts) ([]byte, *block.Cursor, error) {
	// Write a page table's plain values straight to bytes.
	if t.root.GetFormat() == TableFormat_TABLE_FORMAT_PAGES && opts == nil {
		if data, ok := appendRow(make([]byte, 0, 16*len(row)), row); ok {
			return data, nil, nil
		}
	}

	// Build the row apart from the tree so value encoding cannot partially
	// change it.
	cursor := t.bcs.Detach(false)
	cursor.ClearAllRefs()
	stored, err := BuildTableRow(ctx, cursor, row, opts)
	if err != nil {
		return nil, nil, err
	}
	if t.root.GetFormat() != TableFormat_TABLE_FORMAT_PAGES || stored.readsThroughCursor() {
		return nil, cursor, nil
	}

	// Encode the self-contained row.
	data, err := stored.MarshalVT()
	return data, nil, err
}

// treeRow decodes the row under key, or returns nil when there is none.
func (t *Table) treeRow(sctx *sql.Context, tree kvtx.BlockTx, key []byte) (sql.Row, error) {
	// Follow the reference to a row block.
	ctx := GetDbContext(sctx)
	if t.root.GetFormat() != TableFormat_TABLE_FORMAT_PAGES {
		cursor, err := tree.GetCursorAtKey(ctx, key)
		if err != nil || cursor == nil {
			return nil, err
		}
		return t.blockRow(ctx, sctx, cursor, nil)
	}

	// Decode the row from the tree.
	data, found, err := tree.Get(ctx, key)
	if err != nil || !found {
		return nil, err
	}
	return t.encodedRow(ctx, sctx, data, nil, func() (*block.Cursor, error) {
		return tree.GetCursorAtKey(ctx, key)
	})
}

// iteratorRow decodes the row at the iterator's position. ctx covers storage
// reads and sctx is the query that checks the row. only names the columns to
// decode, and the rest are nil. A nil only decodes every column.
func (t *Table) iteratorRow(ctx context.Context, sctx *sql.Context, it kvtx.BlockIterator, only []int) (sql.Row, error) {
	// Follow the reference to a row block.
	if t.root.GetFormat() != TableFormat_TABLE_FORMAT_PAGES {
		return t.blockRow(ctx, sctx, it.ValueCursor(), only)
	}

	// Decode the row from the tree.
	data, err := it.Value()
	if err != nil {
		return nil, err
	}
	return t.encodedRow(ctx, sctx, data, only, func() (*block.Cursor, error) {
		return it.ValueCursor(), nil
	})
}

// blockRow decodes the columns at only, or every column for nil, of the row
// block at cursor.
func (t *Table) blockRow(ctx context.Context, sctx *sql.Context, cursor *block.Cursor, only []int) (sql.Row, error) {
	// Detach the cursor so the decoded row outlives the tree transaction.
	cursor = cursor.DetachTransaction()
	stored, err := UnmarshalTableRow(ctx, cursor)
	if err != nil {
		return nil, err
	}
	return t.checkedRow(ctx, sctx, stored, cursor, only)
}

// encodedRow decodes the columns at only, or every column for nil, of a row from
// the bytes its key holds. locate returns the cursor at the row's block, which
// only a row with chunked values has.
func (t *Table) encodedRow(
	ctx context.Context,
	sctx *sql.Context,
	data []byte,
	only []int,
	locate func() (*block.Cursor, error),
) (sql.Row, error) {
	// Read the values straight from the bytes when they are all plain.
	if row := readRow(data, len(t.schema.Schema), only); row != nil {
		if err := t.checkColumns(sctx, row, only); err != nil {
			return nil, err
		}
		return row, nil
	}

	// Decode the row, which copies what it keeps from data.
	stored := &TableRow{}
	if err := stored.UnmarshalVT(data); err != nil {
		return nil, err
	}
	if !stored.readsThroughCursor() {
		return t.checkedRow(ctx, sctx, stored, nil, only)
	}

	// Read the chunked values through the row's own block.
	cursor, err := locate()
	if err != nil {
		return nil, err
	}
	if cursor == nil {
		return nil, block.ErrNotFound
	}
	return t.blockRow(ctx, sctx, cursor, only)
}

// checkedRow converts the columns at only, or every column for nil, of a stored
// row to SQL values and checks them against the table schema. cursor locates the
// row's block when it has one.
func (t *Table) checkedRow(
	ctx context.Context,
	sctx *sql.Context,
	stored *TableRow,
	cursor *block.Cursor,
	only []int,
) (sql.Row, error) {
	// Require the schema's width, so every column has a place in the row.
	if count, width := len(stored.GetColumns()), len(t.schema.Schema); count != width {
		return nil, sql.ErrUnexpectedRowLength.New(width, count)
	}

	// Convert and check the columns.
	row, err := stored.fetchSqlColumns(ctx, cursor, only)
	if err != nil {
		return nil, err
	}
	if err := t.checkColumns(sctx, row, only); err != nil {
		return nil, err
	}
	return row, nil
}

// checkColumns checks the values of row at only, or every value for nil, against
// the table schema. row is as wide as the schema.
func (t *Table) checkColumns(sctx *sql.Context, row sql.Row, only []int) error {
	count := len(row)
	if only != nil {
		count = len(only)
	}
	for n := range count {
		ord := n
		if only != nil {
			ord = only[n]
		}
		if !checkValue(sctx, t.schema.Schema[ord], row[ord]) {
			return sql.ErrUnexpectedType.New(ord, fmt.Sprintf("%T", row[ord]))
		}
	}
	return nil
}
