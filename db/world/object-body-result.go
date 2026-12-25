package world

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
)

// ObjectBodyResult contains a typed body or a missing marker for one object
// key.
type ObjectBodyResult[T block.Block] struct {
	// ObjectKey is the requested object key.
	ObjectKey string
	// Body is the decoded object body when the object exists.
	Body T
	// Exists reports whether the object key exists.
	Exists bool
	// MissingRoot is the object's root block ref when the object exists but
	// storage no longer holds that block. Body is then nil.
	MissingRoot *block.BlockRef
}

// LookupObjectBodies looks up and unmarshals object bodies for the given keys.
// Results preserve the requested key order and include a zero Body with
// Exists=false for missing objects, and a nil Body with MissingRoot set for
// an object whose root block is lost.
func LookupObjectBodies[T any, PT block.Ptr[T]](
	ctx context.Context,
	ws WorldState,
	objKeys []string,
) ([]*ObjectBodyResult[PT], error) {
	// Decode the bodies in process when the state can, so the decoded-block
	// cache answers repeats. Otherwise fetch serialized bodies in key order.
	ctor := func() block.Block { return PT(new(T)) }
	bodies, decoded, err := DecodeObjectBodies(ctx, ws, objKeys, ctor)
	if err == nil && !decoded {
		bodies, err = GetObjectBodiesBatch(ctx, ws, objKeys)
	}
	if err != nil {
		return nil, err
	}

	// Decode existing object bodies while retaining missing markers.
	results := make([]*ObjectBodyResult[PT], len(bodies))
	for i, body := range bodies {
		result := &ObjectBodyResult[PT]{
			ObjectKey:   body.ObjectKey,
			Exists:      body.Exists,
			MissingRoot: body.MissingRoot,
		}
		if body.decoded != nil {
			out, ok := body.decoded.(PT)
			if !ok {
				return nil, block.ErrUnexpectedType
			}
			result.Body = out
			results[i] = result
			continue
		}
		if body.Exists && body.MissingRoot == nil {
			result.Body = PT(new(T))
		}
		if body.Exists && body.Body != nil {
			if err := result.Body.UnmarshalVT(body.Body); err != nil {
				return nil, err
			}
			body.keepDecoded(ctx, result.Body)
		}
		results[i] = result
	}
	return results, nil
}
