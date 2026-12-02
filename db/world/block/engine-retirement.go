package world_block

import (
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
)

// engineRetirement is an obsolete resource set detached from Engine publication.
// The Engine drains it after unlocking so cleanup can reenter Engine state.
type engineRetirement struct {
	// head is a replaced root and its shared read transaction.
	head *engineHead
	// pub is the Engine's reference to a replaced published head.
	pub *publishedHead
	// store is the write store pub pins through if a reader holds it long,
	// read under bcast with pub.
	store block.StoreOps
	// readTx is a detached caller-owned read snapshot.
	readTx *Tx
	// readHead is the head that snapshot held for its object reads.
	readHead *heldHead
	// writeTx is the detached mutable transaction.
	writeTx *Tx
	// turn is the detached writer's Authority turn, released after the
	// transaction drains.
	turn world.Turn
	// base is a detached writer's cursor at an unpublished base, released
	// after the transaction drains.
	base *bucket_lookup.Cursor
	// writeTxRel releases the local writer lock after the transaction drains.
	writeTxRel func()
	// closing marks the retirement of a closing engine, whose replaced head
	// takes no reader pin.
	closing bool
}

// end records err as the error the detached transactions report once the
// drain discards them.
func (r engineRetirement) end(err error) {
	for _, t := range []*Tx{r.readTx, r.writeTx} {
		if t != nil {
			t.end(err)
		}
	}
	if r.head != nil && r.head.readTx != nil {
		r.head.readTx.end(err)
	}
}

// empty reports whether there are no detached resources to drain.
func (r engineRetirement) empty() bool {
	return r.head == nil &&
		r.pub == nil &&
		r.readTx == nil &&
		r.readHead == nil &&
		r.writeTx == nil &&
		r.turn == nil &&
		r.base == nil &&
		r.writeTxRel == nil
}
