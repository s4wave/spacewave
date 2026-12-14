package world_block

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
)

// deleteObjectsEntry is one object a batch delete found in the object tree.
type deleteObjectsEntry struct {
	// key is the object key.
	key string
	// bcs is the cursor to the object's record, which the deletion change
	// links as DeleteObject's does.
	bcs *block.Cursor
}

// DeleteObjects deletes a batch of objects and their graph quads in one
// sorted pass. It reads the quads of every found key in one graph lookup,
// removes every object-tree entry in one ApplyWriteBatch, and then queues
// each key's graph and object deletion changes in the order DeleteObject on
// each distinct key in ascending order queues them, so the changelog, seqno
// and type counts match that sequence and a replica replaying one
// TxDeleteObject per removed key reaches the same World.
func (t *WorldState) DeleteObjects(ctx context.Context, keys []string) ([]bool, error) {
	// Require an active writer before resolving or removing any object.
	if !t.write {
		return nil, tx.ErrNotWrite
	}
	if err := t.discardErr(); err != nil {
		return nil, err
	}

	// Resolve the record cursor of each distinct key, skipping absent keys.
	found, err := t.resolveDeleteObjects(ctx, world.SortDeleteObjectKeys(keys))
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return make([]bool, len(keys)), nil
	}

	// Read the outgoing and incoming quads of every found key at once.
	filters := make([]world.GraphQuad, 0, 2*len(found))
	for _, obj := range found {
		value := world.KeyToGraphValue(obj.key).String()
		filters = append(filters,
			world.NewGraphQuad(value, "", "", ""),
			world.NewGraphQuad("", "", value, ""),
		)
	}
	quads, err := t.LookupGraphQuadsBatch(ctx, filters, 0)
	if err != nil {
		return nil, err
	}

	// Remove every object-tree entry in one sorted batch write.
	if err := t.deleteObjectEntries(ctx, found); err != nil {
		return nil, t.failWrite(err)
	}

	// Queue each key's graph and object deletions in DeleteObject's order,
	// skipping a quad an earlier key in the batch already removed.
	removed := make(map[string]struct{}, len(found))
	seen := make(map[[4]string]struct{})
	for i, obj := range found {
		if err := t.deleteBatchObjectQuads(ctx, seen, quads[2*i], quads[2*i+1]); err != nil {
			return nil, t.failWrite(err)
		}
		if err := t.queueObjectDelete(ctx, obj); err != nil {
			return nil, t.failWrite(err)
		}
		removed[obj.key] = struct{}{}
	}

	// Report one flag per input key.
	return world.DeleteObjectsResult(keys, removed), nil
}

// resolveDeleteObjects returns the record cursor of each sorted key the
// object tree holds, in key order. It reads tree pages only, not records.
func (t *WorldState) resolveDeleteObjects(ctx context.Context, sorted []string) ([]deleteObjectsEntry, error) {
	found := make([]deleteObjectsEntry, 0, len(sorted))
	for _, key := range sorted {
		bcs, err := t.objTree.GetCursorAtKey(ctx, []byte(objectKeyPrefix+key))
		if err != nil {
			return nil, err
		}
		if bcs != nil {
			found = append(found, deleteObjectsEntry{key: key, bcs: bcs})
		}
	}
	return found, nil
}

// deleteObjectEntries removes the found keys from the object tree, through one
// ApplyWriteBatch when the tree supports it, and forgets their memo entries.
func (t *WorldState) deleteObjectEntries(ctx context.Context, found []deleteObjectsEntry) error {
	// Delete every key in one batch write, or one at a time otherwise.
	if batch, ok := t.objTree.(kvtx.WriteBatchTxOps); ok {
		entries := make([]kvtx.WriteBatchEntry, len(found))
		for i, obj := range found {
			entries[i] = kvtx.WriteBatchEntry{Key: []byte(objectKeyPrefix + obj.key), Delete: true}
		}
		if err := batch.ApplyWriteBatch(ctx, entries); err != nil {
			return err
		}
	} else {
		for _, obj := range found {
			if err := t.objTree.Delete(ctx, []byte(objectKeyPrefix+obj.key)); err != nil {
				return err
			}
		}
	}

	// Drop the deleted keys from the transaction's object memos.
	for _, obj := range found {
		t.forgetObjectWritten(obj.key)
		t.forgetSetRoot(obj.key)
		t.forgetObject(obj.key)
	}
	return nil
}

// deleteBatchObjectQuads removes one key's outgoing then incoming quads, as
// deleteGraphObject does, skipping quads already in seen and adding the rest.
func (t *WorldState) deleteBatchObjectQuads(ctx context.Context, seen map[[4]string]struct{}, subjQuads, objQuads []world.GraphQuad) error {
	for _, quads := range [2][]world.GraphQuad{subjQuads, objQuads} {
		for _, q := range quads {
			id := [4]string{q.GetSubject(), q.GetPredicate(), q.GetObj(), q.GetLabel()}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			if err := t.deleteGraphQuad(ctx, q, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// queueObjectDelete records one object's deletion in the World changelog,
// linking its record as DeleteObject does.
func (t *WorldState) queueObjectDelete(ctx context.Context, obj deleteObjectsEntry) error {
	// Queue the deletion change.
	changeBcs, err := t.queueWorldChange(ctx, &WorldChange{
		Key:        obj.key,
		ChangeType: WorldChangeType_WorldChange_OBJECT_DELETE,
	})
	if err != nil {
		return err
	}

	// Link the deleted record from the change.
	if changeBcs != nil {
		changeBcs.SetRef(6, obj.bcs)
	}
	return nil
}
