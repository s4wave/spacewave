package mysql

import (
	"context"
	"io"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/kvtx"
)

// TablePartitionRowIter is a table partition iterator.
type TablePartitionRowIter struct {
	// ctx is the context to use when fetching rows.
	ctx context.Context
	// tree is the kvtx tree transaction.
	tree kvtx.BlockTx
	// it is the tree iterator.
	it kvtx.BlockIterator
	// table decodes the rows and checks them against its schema.
	table *Table
	// ordinals are the columns to return, or nil for whole rows.
	ordinals []int
}

// NewTablePartitionRowIter constructs a table partition row iterator.
func NewTablePartitionRowIter(
	ctx context.Context,
	tree kvtx.BlockTx,
	table *Table,
) (*TablePartitionRowIter, error) {
	it := tree.BlockIterate(ctx, nil, false, false)
	return &TablePartitionRowIter{
		ctx:   ctx,
		tree:  tree,
		it:    it,
		table: table,
	}, nil
}

// GetRow returns the row at the iterator position, checked against the table
// schema in the SQL context of the query.
func (i *TablePartitionRowIter) GetRow(sctx *sql.Context) (sql.Row, error) {
	// Require a valid partition iterator before decoding its row.
	if err := i.it.Err(); err != nil {
		return nil, err
	}
	if !i.it.Valid() {
		return nil, io.EOF
	}

	// Decode the row in the format its table stores.
	row, err := i.table.iteratorRow(i.ctx, sctx, i.it, i.ordinals)
	if err != nil {
		return nil, errors.Wrapf(err, "table partition row (key %x)", i.it.Key())
	}
	return projectRow(row, i.ordinals), nil
}

// Next retrieves the next row, or io.EOF after the partition is exhausted.
func (i *TablePartitionRowIter) Next(sctx *sql.Context) (sql.Row, error) {
	// Advance the partition iterator and handle failure or exhaustion.
	if err := i.it.Err(); err != nil {
		return nil, err
	}
	if !i.it.Next() {
		if err := i.it.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}

	// Decode the table row at the advanced iterator position.
	return i.GetRow(sctx)
}

// NextWithKey advances to the next row and returns its stored primary key.
// The key remains valid until the next iteration step or Close.
func (i *TablePartitionRowIter) NextWithKey(sctx *sql.Context) (sql.Row, []byte, error) {
	// Advance and decode through the same path as SQL row iteration.
	row, err := i.Next(sctx)
	if err != nil {
		return nil, nil, err
	}
	return row, i.it.Key(), nil
}

// Next2 appends the next row to frame, or returns io.EOF when exhausted.
func (i *TablePartitionRowIter) Next2(ctx *sql.Context, frame *sql.RowFrame) error {
	r, err := i.Next(ctx)
	if err != nil {
		return err
	}

	for _, v := range r {
		x, err := sql.ConvertToValue(v)
		if err != nil {
			return err
		}
		frame.Append(x)
	}

	return nil
}

// Close releases the partition iterator and its read transaction.
func (i *TablePartitionRowIter) Close(sctx *sql.Context) error {
	i.it.Close()
	i.tree.Discard()
	return nil
}

// _ is a type assertion
var (
	_ sql.RowIter = (*TablePartitionRowIter)(nil)
)
