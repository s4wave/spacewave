package mysql

import (
	"context"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/sbset"
)

// BuildTableRow constructs a TableRow by marshaling cols with msgpack blobs.
//
// Stores sub-blocks and references using the cursor. Sets the block at the cursor.
// If columns are large enough, they will be sharded into separate blocks.
// Supports streaming decoding at a later time.
// buildBlobOpts is optional
// bcs is required
// autoIncIdx and autoIncVal are optional.
func BuildTableRow(
	ctx context.Context,
	bcs *block.Cursor,
	row sql.Row,
	buildBlobOpts *blob.BuildBlobOpts,
) (*TableRow, error) {
	// Allocate every column first: following a column's sub-block needs the
	// column to exist, and a large value stores its chunks under that cursor.
	cols := make([]TableColumn, len(row))
	tr := &TableRow{Columns: make([]*TableColumn, len(row))}
	for i := range cols {
		tr.Columns[i] = &cols[i]
	}
	bcs.ClearAllRefs()
	bcs.SetBlock(tr, true)
	colSet := sbset.NewSubBlockSet(&tr.Columns, bcs.FollowSubBlock(1))

	// Encode every SQL row value into its column sub-block.
	for i, col := range row {
		_, ibcs := colSet.Get(i)
		if err := tr.Columns[i].setValue(ctx, ibcs, buildBlobOpts, col); err != nil {
			return nil, errors.Wrapf(err, "column[%d]", i)
		}
	}

	// Mark the completed table row block for persistence.
	bcs.SetBlock(tr, true)
	return tr, nil
}

// _ is a type assertion
var (
	_ block.Block              = (*TableRow)(nil)
	_ block.BlockWithSubBlocks = (*TableRow)(nil)
)
