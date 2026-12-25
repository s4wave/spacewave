package mysql

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	namedsbset "github.com/s4wave/spacewave/db/block/sbset"
)

// NewRootBlock constructs a new root block.
func NewRootBlock() block.Block {
	return &Root{}
}

// LoadRoot follows the root cursor.
// may return nil.
func LoadRoot(ctx context.Context, cursor *block.Cursor) (*Root, error) {
	// Decode the Root block from the supplied cursor.
	ni, err := cursor.Unmarshal(ctx, NewRootBlock)
	if err != nil {
		return nil, err
	}

	// Require a present Root block before validating its contents.
	niv, ok := ni.(*Root)
	if !ok || niv == nil {
		return nil, nil
	}

	// Validate the decoded Root block before returning it.
	if err := niv.Validate(); err != nil {
		return nil, err
	}
	return niv, nil
}

// DecodedBlockCacheTypeKey returns the decoded-block cache type key.
func (n *Root) DecodedBlockCacheTypeKey() string {
	return "db/sql/mysql.Root"
}

// SharesDecodedBlockWithReaders marks Root as safe for read-only
// transactions to share without cloning. A write transaction takes a private
// copy.
func (n *Root) SharesDecodedBlockWithReaders() {}

// Validate validates the root block.
func (n *Root) Validate() error {
	var prevName string
	for i, ent := range n.GetDatabases() {
		if err := ent.Validate(); err != nil {
			return errors.Wrapf(err, "root databases[%s]", ent.GetName())
		}
		// enforce i[n] < i[n+1]
		if i > 0 {
			if dbname := ent.GetName(); strings.Compare(prevName, dbname) >= 0 {
				return errors.Errorf(
					"databases[%d] %s cannot be after or equal to databases[%d] %s",
					i, dbname,
					i-1, prevName,
				)
			}
		}
		prevName = ent.GetName()
	}
	return nil
}

// ApplySubBlock applies a sub-block change with a field id.
func (n *Root) ApplySubBlock(id uint32, next block.SubBlock) error {
	switch id {
	case 1:
		sb, ok := next.(*namedsbset.NamedSubBlockSet)
		if !ok {
			return errors.New("unexpected type for root db set field")
		}
		// sb is already configured to reference root.
		_ = sb
	}
	return nil
}

// GetSubBlocks returns all constructed sub-blocks by ID.
// May return nil, and values may also be nil.
func (n *Root) GetSubBlocks() map[uint32]block.SubBlock {
	return map[uint32]block.SubBlock{
		1: namedsbset.NewNamedSubBlockSet(&n.Databases, nil),
	}
}

// GetSubBlockCtor returns a function which creates or returns the existing
// sub-block at reference id. Can return nil to indicate invalid reference id.
func (n *Root) GetSubBlockCtor(id uint32) block.SubBlockCtor {
	switch id {
	case 1:
		return func(create bool) block.SubBlock {
			return namedsbset.NewNamedSubBlockSet(&n.Databases, nil)
		}
	}
	return nil
}

// GetRootDbSet returns the root db set sub-block.
//
// bcs is optional. A read-only transaction gets a set of its own for each call
// and leaves the cursor as it was, so its callers may share the transaction.
func (n *Root) GetRootDbSet(bcs *block.Cursor) *namedsbset.NamedSubBlockSet {
	// Build a set without a cursor when there is none to follow.
	if bcs == nil {
		return namedsbset.NewNamedSubBlockSet(&n.Databases, nil)
	}
	bcs = bcs.FollowSubBlock(1)
	if bcs.GetTransaction().IsReadOnly() {
		return namedsbset.NewNamedSubBlockSet(&n.Databases, bcs)
	}

	// Keep one set at the cursor of a write transaction.
	b, _ := bcs.GetBlock()
	nrs, ok := b.(*namedsbset.NamedSubBlockSet)
	if !ok || nrs.GetCursor() == nil {
		nrs = namedsbset.NewNamedSubBlockSet(&n.Databases, bcs)
		bcs.SetBlock(nrs, true)
	}
	return nrs
}

// InsertDatabase inserts a new database. Caller should check if it doesn't exist before calling.
//
// Returns new cursor located at *RootDb, added.
// bcs can be nil, or should be located at root of db.
func (n *Root) InsertDatabase(name string, ref *block.BlockRef, bcs *block.Cursor) (*RootDb, *block.Cursor) {
	// Insert the named database record and sort the root catalog.
	set := n.GetRootDbSet(bcs)
	rd := &RootDb{Name: name, Ref: ref}
	n.Databases = append(n.Databases, rd)
	set.SortNamedRefs()

	// Locate the inserted database cursor when a root cursor is available.
	var ebcs *block.Cursor
	if bcs != nil {
		_, ebcs, _ = set.LookupByName(name)
	}
	return rd, ebcs
}

// _ is a type assertion
var (
	_ block.Block                     = (*Root)(nil)
	_ block.BlockWithSubBlocks        = (*Root)(nil)
	_ block.DecodedBlockCacheable     = (*Root)(nil)
	_ block.DecodedBlockReadShareable = (*Root)(nil)
)
