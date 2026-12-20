package world_block

import (
	"context"

	"github.com/s4wave/spacewave/db/world"
	"golang.org/x/sync/errgroup"
)

// GetObjectRootRefsBatch returns object root refs for object keys.
// A read-only state overlaps up to objectBodyLookahead lookups concurrently,
// while a write state reads sequentially so uncommitted mutations stay safe.
func (t *WorldState) GetObjectRootRefsBatch(ctx context.Context, keys []string) ([]*world.ObjectRootRef, error) {
	// Reject discarded world states before reading.
	if err := t.discardErr(); err != nil {
		return nil, err
	}

	// Read sequentially for write transactions or single-key requests.
	out := make([]*world.ObjectRootRef, len(keys))
	if t.write || len(keys) <= 1 {
		for i, key := range keys {
			ref, err := t.readObjectRootRef(ctx, key)
			if err != nil {
				return nil, err
			}
			out[i] = ref
		}
		return out, nil
	}

	// Overlap read-only tree lookups so cold s4db reads run in parallel.
	group, gctx := errgroup.WithContext(ctx)
	group.SetLimit(objectBodyLookahead)
	for i, key := range keys {
		group.Go(func() error {
			ref, err := t.readObjectRootRef(gctx, key)
			if err != nil {
				return err
			}
			out[i] = ref
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

// readObjectRootRef reads and projects one object's root metadata.
func (t *WorldState) readObjectRootRef(ctx context.Context, key string) (*world.ObjectRootRef, error) {
	// Read the object entry from the object tree.
	ref := &world.ObjectRootRef{ObjectKey: key}
	obj, exists, err := t.getObjectRootRef(ctx, key)
	if err != nil {
		return nil, err
	}
	ref.Exists = exists
	if !exists {
		return ref, nil
	}

	// Project the object's root reference, revision, and modification seqno.
	ref.RootRef = t.externalObjectRef(obj.GetRootRef())
	ref.Rev = obj.GetRev()
	ref.ModSeqno = obj.GetModSeqno()
	return ref, nil
}

func (t *WorldState) getObjectRootRef(ctx context.Context, key string) (*Object, bool, error) {
	// Read the object block at the key and return it.
	ot := t.objTree
	k := []byte(objectKeyPrefix + key)
	bcs, err := ot.GetCursorAtKey(ctx, k)
	if err != nil || bcs == nil {
		return nil, false, err
	}
	obj, err := UnmarshalObject(ctx, bcs)
	if err != nil || obj == nil {
		return nil, false, err
	}
	return obj, true, nil
}

// _ is a type assertion.
var _ world.ObjectRootRefBatcher = (*WorldState)(nil)
