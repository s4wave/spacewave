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
}

// LookupObjectBodies looks up and unmarshals object bodies for the given keys.
// Results preserve the requested key order and include a zero Body with
// Exists=false for missing objects.
func LookupObjectBodies[T any, PT block.Ptr[T]](
	ctx context.Context,
	ws WorldState,
	objKeys []string,
) ([]*ObjectBodyResult[PT], error) {
	// Fetch serialized object bodies in the requested key order.
	bodies, err := GetObjectBodiesBatch(ctx, ws, objKeys)
	if err != nil {
		return nil, err
	}

	// Decode existing object bodies while retaining missing markers.
	results := make([]*ObjectBodyResult[PT], len(bodies))
	for i, body := range bodies {
		result := &ObjectBodyResult[PT]{
			ObjectKey: body.ObjectKey,
			Exists:    body.Exists,
		}
		if body.Exists {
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
