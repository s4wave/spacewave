package bldr_manifest_world

import (
	"context"

	"github.com/pkg/errors"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// ExStoreManifestOp stores a manifest to an object key and links it from
// linkObjKeys. A ManifestRef carrying a release authorization is stored as a
// ManifestRef object, any other as a Manifest object. ExStoreManifestOp applies
// no operation when the World already holds both.
func ExStoreManifestOp(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	objectKey string,
	linkObjKeys []string,
	manifestRef *manifest.ManifestRef,
) error {
	// Skip the World write when the manifest and its links are already stored.
	op := NewStoreManifestOp(
		objectKey,
		linkObjKeys,
		manifestRef,
	)
	changes, err := op.ChangesWorld(ctx, ws)
	if err != nil || !changes {
		return err
	}

	// Store the manifest and link it.
	_, _, err = ws.ApplyWorldOp(ctx, op, sender)
	return err
}

// ChangesWorld reports whether applying the op would change ws. It reads ws
// only, so a store of an already stored manifest needs no write transaction.
func (o *StoreManifestOp) ChangesWorld(ctx context.Context, ws world.WorldState) (bool, error) {
	// Check the manifest object and its root ref.
	ref, err := o.resolveManifestRef(ctx, ws)
	if err != nil {
		return false, err
	}
	if ref.GetReleaseAuthorization().SizeVT() != 0 {
		stored, err := checkManifestRefStored(ctx, ws, o.GetObjectKey(), ref)
		if err != nil || !stored {
			return !stored, err
		}
	} else {
		obj, objOk, err := ws.GetObject(ctx, o.GetObjectKey())
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return false, err
		}
		if !objOk {
			return true, nil
		}
		replace, err := manifestObjectReplaces(ctx, ws, o.GetObjectKey(), obj, ref.GetManifestRef())
		if err != nil || replace {
			return replace, err
		}
	}

	// Check each link from a linked object to the manifest.
	manifestID := o.GetManifestRef().GetMeta().GetManifestId()
	for _, objKey := range o.GetLinkObjectKeys() {
		quads, err := ws.LookupGraphQuads(ctx, NewManifestQuad(objKey, o.GetObjectKey(), manifestID), 1)
		if err != nil {
			return false, err
		}
		if len(quads) == 0 {
			return true, nil
		}
	}
	return false, nil
}

// NewStoreManifestOp constructs a new StoreManifestOp block.
func NewStoreManifestOp(
	objectKey string,
	linkObjectKeys []string,
	manifestRef *manifest.ManifestRef,
) *StoreManifestOp {
	return &StoreManifestOp{
		ObjectKey:      objectKey,
		LinkObjectKeys: linkObjectKeys,
		ManifestRef:    manifestRef.CloneVT(),
	}
}

// Validate performs cursory checks on the op.
func (o *StoreManifestOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.NewOpRefusedError(world.ErrEmptyObjectKey)
	}
	if err := o.GetManifestRef().Validate(); err != nil {
		return world.NewOpRefusedError(err)
	}
	return nil
}

// ApplyWorldOp applies the operation as a world operation.
func (o *StoreManifestOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// Store the manifest object, or the authorized reference to it.
	ref, err := o.resolveManifestRef(ctx, ws)
	if err != nil {
		return false, err
	}
	var changed bool
	if ref.GetReleaseAuthorization().SizeVT() != 0 {
		changed, err = SetManifestRef(ctx, ws, o.GetObjectKey(), ref)
	} else {
		_, changed, err = SetManifest(ctx, ws, sender, o.GetObjectKey(), ref.GetManifestRef())
	}
	if err != nil {
		return false, err
	}

	// Link each LinkObjectKey, noting the links this op adds. A graph quad
	// does not revise the objects it references, so a scheduler watching its
	// host object would otherwise miss a link to an already stored manifest.
	linked := make(map[string]bool, len(o.GetLinkObjectKeys()))
	for _, objKey := range o.GetLinkObjectKeys() {
		quad := NewManifestQuad(objKey, o.GetObjectKey(), o.GetManifestRef().GetMeta().GetManifestId())
		quads, err := ws.LookupGraphQuads(ctx, quad, 1)
		if err != nil {
			return false, err
		}
		if len(quads) != 0 {
			continue
		}
		if err := ws.SetGraphQuad(ctx, quad); err != nil {
			return false, world.RefuseStateError(err)
		}
		linked[objKey] = true
	}

	// Revise each linked object once if the manifest changed or its link is new.
	for _, objKey := range o.GetLinkObjectKeys() {
		if changed || linked[objKey] {
			// get the object with objKey
			obj, err := world.MustGetObject(ctx, ws, objKey)
			if err != nil {
				world.ReleaseObjectState(obj)
				if err == context.Canceled {
					return false, err
				}
				return false, errors.Wrap(world.RefuseObjectNotFound(err), objKey)
			}

			_, err = obj.IncrementRev(ctx)
			world.ReleaseObjectState(obj)
			if err != nil {
				return false, err
			}
		}
	}

	return false, nil
}

// resolveManifestRef returns the ManifestRef the op stores at its object key.
//
// A release authorization signs the Manifest root, not the location of its
// blocks. When the op carries none and the object already holds an authorized
// ManifestRef of the same Manifest root, such as when a download relocates the
// manifest into the World bucket, the stored authorization still applies and
// the result keeps it. Symmetrically, when an authorized ref from an external
// bucket arrives for a Manifest root already stored locally in the World
// bucket, the result keeps the local World-bucket location instead of demoting
// the materialized copy back to the external bucket.
func (o *StoreManifestOp) resolveManifestRef(ctx context.Context, ws world.WorldState) (*manifest.ManifestRef, error) {
	// Only an existing ManifestRef object can hold an authorization or local
	// World-bucket copy to preserve across same-executable updates.
	ref := o.GetManifestRef()
	objKey := o.GetObjectKey()
	objType, err := world_types.GetObjectType(ctx, ws, objKey)
	if err != nil || objType != ManifestRefTypeID {
		return ref, err
	}
	curr, _, err := readManifestRefObject(ctx, ws, objKey)
	if err != nil {
		return nil, err
	}
	if !ManifestObjectRefsSameExecutable(curr.GetManifestRef(), ref.GetManifestRef()) {
		return ref, nil
	}

	// Preserve the stored authorization when an unauthorized local copy arrives.
	if ref.GetReleaseAuthorization().SizeVT() == 0 {
		if curr.GetReleaseAuthorization().SizeVT() == 0 {
			return ref, nil
		}
		kept := ref.CloneVT()
		kept.ReleaseAuthorization = curr.GetReleaseAuthorization().CloneVT()
		return kept, nil
	}

	// Preserve the local World-bucket location when an external authorized ref
	// arrives for an already-materialized copy of the same executable.
	if curr.GetManifestRef().GetBucketId() == "" {
		worldBucketID, err := lookupWorldBucketID(ctx, ws)
		if err != nil {
			return nil, err
		}
		incomingBucketID := ref.GetManifestRef().GetBucketId()
		if incomingBucketID != "" && incomingBucketID != worldBucketID {
			kept := ref.CloneVT()
			kept.ManifestRef = curr.GetManifestRef().CloneVT()
			return kept, nil
		}
	}
	return ref, nil
}

// GetPayloadRefs retains the manifest bundle for replay after the World unmounts.
func (o *StoreManifestOp) GetPayloadRefs() []*block.BlockRef {
	return []*block.BlockRef{o.GetManifestRef().GetManifestRef().GetRootRef()}
}

// PayloadRefsVersion identifies what GetPayloadRefs returns.
func (o *StoreManifestOp) PayloadRefsVersion() uint32 {
	return 1
}

// _ is a type assertion
var _ world.PayloadOperation = (*StoreManifestOp)(nil)
