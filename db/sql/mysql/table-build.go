package mysql

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/tx"
)

// maxBuildPages is the number of pages a tableBuild holds in memory. At the page
// size they take about as much as the byte limit of a block.BufferedStore, which
// therefore bounds a build of small pages and one of large values alike.
const maxBuildPages = 32 << 10

// tableBuild is the replacement of a table, which a bulk load or a schema change
// builds beside it. Until publish succeeds the table and its transaction stay as
// they were, so a caller whose build fails just drops it.
//
// A build of page trees stages its pages apart from the transaction's own. Only
// a build that outgrows its buffer writes pages through the transaction early,
// as any other write that outgrows the transaction's buffer does.
type tableBuild struct {
	// table is the table to replace.
	table *Table
	// next is the replacement, on a block graph of its own.
	next *Table
	// staged holds the pages of the replacement. It is nil for a table of row
	// blocks, which wait in the block graph until a commit reaches them.
	staged *block.BufferedStore
	// enclosing holds the pages of the transaction that publish adds to. It is
	// nil when staged is.
	enclosing *block.BufferedStore
}

// beginBuild starts a replacement that is a copy of the table. With rows set the
// copy keeps the table's trees, whose held writes the caller settles first.
// Otherwise the caller replaces every tree of the copy before it reads one.
func (t *Table) beginBuild(ctx context.Context, rows bool) (*tableBuild, error) {
	// Refuse a read transaction, whose blocks other readers share.
	btx := t.bcs.GetTransaction()
	if btx.IsReadOnly() {
		return nil, tx.ErrNotWrite
	}

	// Copy the graph, or the root alone where the rows' blocks hang from it.
	build := &tableBuild{table: t}
	pages := t.root.GetFormat() == TableFormat_TABLE_FORMAT_PAGES
	var cursor *block.Cursor
	if rows || pages {
		cursor = t.bcs.DetachRecursive(pages, true, false)
	} else {
		cursor = t.bcs.Detach(false)
		cursor.ClearAllRefs()
		cursor.SetBlock(t.root.CloneVT(), true)
	}

	// Stage the copy's pages over the transaction's, which it reads.
	if pages {
		store, _ := t.bcs.GetBlockStore()
		build.enclosing = btx.StageWrites(ctx, store)
		detached := cursor.GetTransaction()
		detached.SetStoreOps(build.enclosing)
		detached.SetBufferedStoreSettings(&block.BufferedStoreSettings{MaxPendingEntries: maxBuildPages})
		cursor.SetBlockStore(nil)
		build.staged = detached.StageWrites(ctx, build.enclosing)
	}

	// Open the copy.
	next, err := LoadTable(ctx, t.name, cursor)
	if err != nil {
		return nil, err
	}
	next.sortDir = t.sortDir
	build.next = next
	return build, nil
}

// publish replaces the table with the finished build. The pages reach the
// transaction before the root that names them, so a transaction never holds a
// root without its pages.
func (b *tableBuild) publish(ctx context.Context) error {
	// Apply the writes the replacement holds.
	if err := b.next.flushTrees(ctx); err != nil {
		return err
	}

	// Move a graph of row blocks within the transaction.
	if b.staged == nil {
		return b.table.replaceRoot(ctx, b.next.bcs)
	}

	// Merge the tree roots into the table root that holds them, and check that
	// it loads while the table is unchanged.
	merged := b.next.bcs.DetachRecursive(false, true, false)
	root, err := block.UnmarshalBlock[TableRoot](ctx, merged)
	if err != nil {
		return err
	}
	if err := (&Table{name: b.table.name, bcs: merged}).loadRootState(ctx, root); err != nil {
		return err
	}

	// Hand the pages to the transaction. A cancellation here would leave some of
	// them without a root, so the last chance to cancel comes first.
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	pages, err := b.staged.TakePending(ctx)
	if err != nil {
		return err
	}
	_, err = b.enclosing.PutBlockBatch(ctx, pages.Entries)
	pages.Complete(err)
	if err != nil {
		return err
	}

	// Replace the root. Trees held over the previous one go with it.
	t := b.table
	t.trees, t.flushErr = nil, nil
	t.bcs.ClearAllRefs()
	t.bcs.SetBlock(root, true)
	return t.loadRootState(ctx, root)
}
