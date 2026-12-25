package unixfs_block

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// DirentSlice implements dirent slice functions.
type DirentSlice struct {
	alias   block.AliasIdentityToken
	dirents *[]*Dirent
	// bcs may be nil.
	// bcs should be located at the dirent slice sub-block.
	bcs *block.Cursor
}

// NewDirentSlice builds a new DirentSlice from a slice pointer.
func NewDirentSlice(dirents *[]*Dirent, parentNodeCursor *block.Cursor) *DirentSlice {
	ds := &DirentSlice{dirents: dirents}
	if parentNodeCursor != nil {
		ds.bcs = parentNodeCursor.FollowSubBlock(5)
	}
	return ds
}

// IsNil returns if the object is nil.
func (d *DirentSlice) IsNil() bool {
	return d == nil
}

// BlockAliasIdentity returns the in-memory alias token for DirentSlice.
func (d *DirentSlice) BlockAliasIdentity() *block.AliasIdentityToken {
	return &d.alias
}

// Len is the number of elements in the collection.
func (d *DirentSlice) Len() int {
	if d.dirents == nil {
		return 0
	}
	return len(*d.dirents)
}

// ApplySubBlock applies a sub-block change with a field id.
func (d *DirentSlice) ApplySubBlock(id uint32, next block.SubBlock) error {
	// Accept only directory entries and grow the slice for the requested index.
	direntSlice := *d.dirents
	dirent, ok := next.(*Dirent)
	if !ok {
		return errors.New("dirent slice sub-block must be a dirent")
	}
	if int(id) >= len(direntSlice) {
		ds := make([]*Dirent, id+1)
		copy(ds, direntSlice)
		direntSlice = ds
	}
	direntSlice[id] = dirent
	*d.dirents = direntSlice
	return nil
}

// GetSubBlocks returns all constructed sub-blocks by ID.
// May return nil, and values may also be nil.
func (d *DirentSlice) GetSubBlocks() map[uint32]block.SubBlock {
	return block.CollectSubBlocks(d)
}

// RangeSubBlocks calls fn with each entry by its index.
func (d *DirentSlice) RangeSubBlocks(fn func(id uint32, subBlock block.SubBlock)) {
	for idx, dirent := range *d.dirents {
		if dirent != nil {
			fn(uint32(idx), dirent) //nolint:gosec
		}
	}
}

// GetSubBlockCtor returns a function which creates or returns the existing
// sub-block at reference id. Can return nil to indicate invalid reference id.
func (d *DirentSlice) GetSubBlockCtor(id uint32) block.SubBlockCtor {
	return func(create bool) block.SubBlock {
		// Find or allocate the directory entry for the requested sub-block index.
		direntSlice := *d.dirents
		if int(id) >= len(direntSlice) {
			if !create {
				return nil
			}
			ds := make([]*Dirent, id+1)
			copy(ds, direntSlice)
			direntSlice = ds
		}
		dirent := direntSlice[id]
		if dirent == nil && create {
			dirent = &Dirent{}
		}
		return dirent
	}
}

// BlockPreWriteHook sorts the entries as the block is written. A directory
// changed through its cursors is already sorted, so this moves only entries of
// a node built in place.
func (d *DirentSlice) BlockPreWriteHook() error {
	slices.SortFunc(*d.dirents, func(a, b *Dirent) int {
		return strings.Compare(a.GetName(), b.GetName())
	})
	return nil
}

// SearchDirents searches a dirent slice for a name.
// If not found returns the index it should be inserted.
func (d *DirentSlice) SearchDirents(name string) (idx int, match bool) {
	// Find the insertion index and matching name in the sorted directory entries.
	if d.dirents == nil {
		return -1, false
	}
	dirents := *d.dirents
	didx := sort.Search(len(dirents), func(idx int) bool {
		return name <= dirents[idx].GetName()
	})
	if didx >= len(dirents) || didx < 0 {
		return didx, false
	}
	return didx, dirents[didx].GetName() == name
}

// GetDirentAtIndex returns a dirent at an index.
func (d *DirentSlice) GetDirentAtIndex(i int) *Dirent {
	if d.dirents == nil {
		return nil
	}
	dirents := *d.dirents
	if i < 0 || i >= len(dirents) {
		return nil
	}
	return dirents[i]
}

// LookupDirent looks for a dirent with a given name.
// returns nil if not found.
func (d *DirentSlice) LookupDirent(name string) (*Dirent, int) {
	if d.dirents == nil {
		return nil, 0
	}
	didx, match := d.SearchDirents(name)
	if !match {
		return nil, didx
	}
	return (*d.dirents)[didx], didx
}

// FollowDirentAsCursor follows a directory entry to its node reference.
// bcs must be set on the dirent slice.
// ensures that the next node type is as expected.
// may return ErrOutOfBounds.
func (d *DirentSlice) FollowDirentAsCursor(didx int) (*block.Cursor, *Dirent, error) {
	// Require a directory slice and cursor before following an entry.
	if d.dirents == nil || d.bcs == nil {
		return nil, nil, unixfs_errors.ErrOutOfBounds
	}
	dirents := *d.dirents
	if didx < 0 || didx >= len(dirents) {
		return nil, nil, unixfs_errors.ErrOutOfBounds
	}

	// Follow the directory entry cursor to its inode reference.
	dirent := dirents[didx]
	subRef := d.bcs.FollowSubBlock(uint32(didx)) //nolint:gosec
	nodeRef := subRef.FollowRef(2, dirent.GetNodeRef())
	return nodeRef, dirent, nil
}

// FollowDirent follows a directory entry to its node reference.
// bcs must be set on the dirent slice.
// ensures that the next node type is as expected.
// may return ErrOutOfBounds.
func (d *DirentSlice) FollowDirent(ctx context.Context, didx int) (*FSTree, *Dirent, error) {
	// Open the inode cursor for the requested directory entry.
	bcs, dirent, err := d.FollowDirentAsCursor(didx)
	if err != nil {
		return nil, dirent, err
	}

	// Load the referenced inode and require its directory entry type.
	dnode, err := FetchCheckFSNode(ctx, bcs, dirent.GetNodeType())
	if err != nil {
		return nil, dirent, err
	}
	if dnode == nil {
		return nil, nil, errors.Errorf("dirent returned empty fsnode: %s", dirent.GetName())
	}

	return newTxFSTree(ctx, bcs, dnode), dirent, nil
}

// RemoveDirents removes the named entries, keeping the rest in name order.
// returns if any were removed.
func (d *DirentSlice) RemoveDirents(names []string) bool {
	// Drop each entry, moving the cursors of the later ones along with them.
	var any bool
	for _, name := range names {
		idx, match := d.SearchDirents(name)
		if !match {
			continue
		}
		any = true
		d.bcs.ClearRef(uint32(idx))                   //nolint:gosec
		d.bcs.MoveRef(uint32(idx), uint32(d.Len()-1)) //nolint:gosec
		*d.dirents = slices.Delete(*d.dirents, idx, idx+1)
	}

	// Mark the changed directory dirty.
	if any {
		d.bcs.MarkDirty()
	}
	return any
}

// InsertDirent inserts an entry in name order and returns its cursor, or nil
// without a slice cursor. The cursors of later entries move along with them.
// Ensure the entry does not exist BEFORE calling InsertDirent.
func (d *DirentSlice) InsertDirent(nent *Dirent) *block.Cursor {
	// Require a directory slice before inserting an entry.
	if d.dirents == nil {
		return nil
	}

	// Insert the entry, freeing its index for a cursor of its own.
	idx, _ := d.SearchDirents(nent.GetName())
	last := uint32(d.Len()) //nolint:gosec
	d.bcs.ClearRef(last)
	d.bcs.MoveRef(last, uint32(idx)) //nolint:gosec
	*d.dirents = slices.Insert(*d.dirents, idx, nent)

	// Mark the block as dirty after changing the slice.
	subBlk := d.bcs.FollowSubBlock(uint32(idx)) //nolint:gosec
	subBlk.MarkDirty()
	return subBlk
}

// _ is a type assertion
var (
	_ block.SubBlock               = (*DirentSlice)(nil)
	_ block.BlockWithSubBlocks     = (*DirentSlice)(nil)
	_ block.BlockWithSubBlockRange = (*DirentSlice)(nil)
	_ block.BlockWithPreWriteHook  = (*DirentSlice)(nil)
)
