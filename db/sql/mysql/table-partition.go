package mysql

import (
	"context"
	"strconv"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// TablePartition is a table partition handle.
type TablePartition struct {
	// pt is the partition root.
	pt *TablePartitionRoot
	// bcs is the block cursor at the partition sub-block.
	bcs *block.Cursor
	// idx is the block index.
	idx int
	// table owns the partition and the trees its transaction holds open.
	table *Table
}

// NewTablePartition constructs a table partition handle.
//
// bcs should be located at the TablePartitionRoot sub-block.
func NewTablePartition(
	idx int,
	t *TablePartitionRoot, bcs *block.Cursor,
	table *Table,
) (*TablePartition, error) {
	// ensure the partition impl is supported
	if err := t.Validate(); err != nil {
		return nil, err
	}
	return &TablePartition{
		pt:    t,
		bcs:   bcs,
		idx:   idx,
		table: table,
	}, nil
}

// NewTablePartitionRoot constructs an empty table partition that stores rows of
// schema in the format's tree.
func NewTablePartitionRoot(format TableFormat, schema sql.Schema) (*TablePartitionRoot, error) {
	rows, err := format.newRowTree(schema)
	if err != nil {
		return nil, err
	}
	return &TablePartitionRoot{RowKeyValue: rows}, nil
}

// Key returns the partition key.
func (p *TablePartition) Key() []byte {
	return []byte(strconv.Itoa(p.idx))
}

// BuildTreeTx opens the tree that stores the partition's rows.
func (p *TablePartition) BuildTreeTx(ctx context.Context, write bool) (kvtx.BlockTx, error) {
	return p.table.openTree(ctx, p.pt.GetRowKeyValue(), p.treeCursor(), write)
}

// treeCursor locates the tree that stores the partition's rows.
func (p *TablePartition) treeCursor() *block.Cursor {
	return p.bcs.FollowSubBlock(1)
}

// IterateRows returns a row iterator.
func (p *TablePartition) IterateRows(ctx *sql.Context) (sql.RowIter, error) {
	cctx := GetDbContext(ctx)
	tx, err := p.BuildTreeTx(cctx, false)
	if err != nil {
		return nil, err
	}
	return NewTablePartitionRowIter(cctx, tx, p.table)
}

// _ is a type assertion
var (
	_ sql.Partition = (*TablePartition)(nil)
)
