package block

import "testing"

// TestFollowSubBlockLeavesSharedParent checks that following a missing
// sub-block of a shared decoded block creates it in the cursor's private copy,
// in read-only and writable transactions, and that a present sub-block of a
// shared block is followed without copying the parent.
func TestFollowSubBlockLeavesSharedParent(t *testing.T) {
	for _, readOnly := range []bool{true, false} {
		// Attach a shared parent whose sub-block is missing.
		tx, root := NewTransaction(nil, nil, nil, nil)
		if readOnly {
			tx.SetReadOnly()
		}
		shared := &sharedParentBlock{}
		root.SetSharedBlock(shared)

		// Following the sub-block must leave the shared parent unchanged.
		sub := root.FollowSubBlock(1)
		if sub == nil {
			t.Fatalf("read-only=%v: follow returned no cursor", readOnly)
		}
		if shared.child != nil {
			t.Fatalf("read-only=%v: follow wrote into the shared parent", readOnly)
		}
		if blk, _ := root.GetBlock(); blk == shared {
			t.Fatalf("read-only=%v: cursor kept the shared parent", readOnly)
		}
	}

	// A present sub-block of a shared parent is read in place.
	tx, root := NewTransaction(nil, nil, nil, nil)
	tx.SetReadOnly()
	child := &sharedChildBlock{}
	shared := &sharedParentBlock{child: child}
	root.SetSharedBlock(shared)
	sub := root.FollowSubBlock(1)
	if blk, _ := sub.GetBlock(); blk != child {
		t.Fatal("read-only follow copied a present sub-block")
	}
	if blk, _ := root.GetBlock(); blk != shared {
		t.Fatal("read-only follow copied the parent of a present sub-block")
	}
}

// sharedParentBlock is a block with one optional sub-block.
type sharedParentBlock struct {
	child *sharedChildBlock
}

func (b *sharedParentBlock) MarshalVT() ([]byte, error) {
	return nil, nil
}

func (b *sharedParentBlock) UnmarshalVT([]byte) error {
	return nil
}

func (b *sharedParentBlock) CloneBlock() (Block, error) {
	return &sharedParentBlock{child: b.child}, nil
}

func (b *sharedParentBlock) ApplySubBlock(id uint32, next SubBlock) error {
	return ApplySubBlock(&b.child, next)
}

func (b *sharedParentBlock) GetSubBlocks() map[uint32]SubBlock {
	return map[uint32]SubBlock{1: b.child}
}

func (b *sharedParentBlock) GetSubBlockCtor(id uint32) SubBlockCtor {
	if id != 1 {
		return nil
	}
	return NewSubBlockCtor(&b.child, func() *sharedChildBlock {
		return &sharedChildBlock{}
	})
}

// sharedChildBlock is the sub-block of sharedParentBlock.
type sharedChildBlock struct {
	alias AliasIdentityToken
}

func (c *sharedChildBlock) BlockAliasIdentity() *AliasIdentityToken {
	return &c.alias
}

func (c *sharedChildBlock) IsNil() bool {
	return c == nil
}
