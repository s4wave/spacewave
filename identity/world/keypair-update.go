package identity_world

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// NewKeypairUpdateOp constructs a new KeypairUpdateOp block.
func NewKeypairUpdateOp(keypairRef *bucket.ObjectRef) *KeypairUpdateOp {
	return &KeypairUpdateOp{
		KeypairRef: keypairRef,
	}
}

// StoreKeypair stores a keypair to a object using KeypairUpdate.
// If !overwrite, returns if already exists.
// Returns seqno, sysErr, error.
func StoreKeypair(
	ctx context.Context,
	w world.WorldState,
	sender peer.ID,
	kp *identity.Keypair,
	overwrite bool,
) (uint64, bool, error) {
	// Read the keypair peer ID before choosing its object key.
	pid, err := kp.ParsePeerID()
	if err != nil {
		return 0, false, err
	}

	// Preserve an existing keypair when overwriting is disabled.
	key := NewKeypairKey(pid.String())
	if !overwrite {
		existing, err := LookupKeypairBody(ctx, w, key)
		if err != nil {
			return 0, false, err
		}
		if existing != nil {
			seqno, err := w.GetSeqno(ctx)
			return seqno, false, err
		}
	}

	return storeBlockUpdate(ctx, w, sender, key, kp, func(ref *bucket.ObjectRef) world.Operation {
		return NewKeypairUpdateOp(ref)
	})
}

// LookupOrStoreKeypair looks up the keypair with peer ID or stores a new keypair.
// Returns an error if storing keypair and cannot extract pubkey from peer id.
func LookupOrStoreKeypair(
	ctx context.Context,
	w world.WorldState,
	sender peer.ID,
	keypairPeer peer.ID,
	authMethodID string,
	authMethodParams []byte,
) (*identity.Keypair, string, error) {
	// Require a valid peer ID before finding or creating its keypair.
	keypairPeerStr := keypairPeer.String()
	if keypairPeer == "" {
		return nil, "", peer.ErrEmptyPeerID
	}
	if err := keypairPeer.Validate(); err != nil {
		return nil, "", err
	}

	// Find the stored keypair or create it from the peer public key.
	kpKey := NewKeypairKey(keypairPeerStr)
	kp, err := LookupKeypairBody(ctx, w, kpKey)
	if err != nil {
		return nil, "", err
	}
	if kp == nil {
		pubKey, err := peer.ResolveSigningKey(nil, keypairPeer)
		if err != nil {
			return nil, "", errors.Wrap(err, "peer_id: resolve public key to create keypair")
		}
		kp, err = identity.NewKeypair(pubKey, authMethodID, authMethodParams)
		if err != nil {
			return nil, "", err
		}
		_, _, err = StoreKeypair(ctx, w, sender, kp, false)
		if err != nil {
			return nil, "", err
		}
	}

	return kp, kpKey, nil
}

// EnsureBundledKeypairExists stores the keypair of peerID from its key bundle,
// unless the World already has one. It refuses a bundle of another peer.
func EnsureBundledKeypairExists(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	peerID peer.ID,
	bundle *peer.PeerKeyBundle,
) error {
	// Verify the bundle and require that it names the peer.
	kp, err := identity.NewKeypairWithBundle(bundle, "", nil)
	if err != nil {
		return world.NewOpRefusedError(err)
	}
	if kp.GetPeerId() != peerID.String() {
		return world.NewOpRefusedError(errors.Errorf("key bundle belongs to %s, not %s", kp.GetPeerId(), peerID.String()))
	}

	// Store the keypair, keeping one that the World already has.
	_, _, err = StoreKeypair(ctx, ws, sender, kp, false)
	return err
}

// EnsureKeypairsExist ensures keypairs are written to storage and returns
// their object keys. A duplicate in the list is refused.
func EnsureKeypairsExist(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	kps []*identity.Keypair,
	overwrite bool,
) ([]string, error) {
	// Prepare the duplicate tracking and object keys for the keypair batch.
	createdKp := make(map[string]struct{})
	kpObjectKeys := make([]string, len(kps))

	// Resolve object keys and reject duplicate keypair identities.
	for nki, nkp := range kps {
		pid, err := nkp.ParsePeerID()
		if err != nil {
			return nil, world.NewOpRefusedError(errors.Errorf("keypairs[%d]: parse peer id", nki))
		}

		objKey := NewKeypairKey(pid.String())
		kpObjectKeys[nki] = objKey
		if _, dupe := createdKp[objKey]; dupe {
			return nil, world.NewOpRefusedError(errors.Errorf("keypairs[%d]: duplicate: %s", nki, pid.String()))
		}
		createdKp[objKey] = struct{}{}
	}

	// Persist each validated keypair.
	for _, kp := range kps {
		_, _, err := StoreKeypair(ctx, ws, sender, kp, overwrite)
		if err != nil {
			return nil, err
		}
	}
	return kpObjectKeys, nil
}

// Validate checks the operation cursorily.
// Should not block.
func (o *KeypairUpdateOp) Validate() error {
	if err := o.GetKeypairRef().Validate(); err != nil {
		return err
	}
	return nil
}

// ApplyWorldOp applies the operation as a world operation.
func (o *KeypairUpdateOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	worldHandle world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	kpRef := o.GetKeypairRef()

	resolve := func(ctx context.Context) (string, func() error, error) {
		// Resolve the referenced keypair and its validation for the update.
		kp, err := FollowKeypair(ctx, worldHandle.AccessWorldState, kpRef)
		if err != nil {
			return "", nil, err
		}
		validate := func() error {
			if kp.GetPeerId() == "" {
				return world.NewOpRefusedError(errors.New("keypair cannot be empty"))
			}
			return world.NewOpRefusedError(kp.Validate())
		}
		pid, err := kp.ParsePeerID()
		if err != nil {
			return "", nil, world.NewOpRefusedError(err)
		}
		return NewKeypairKey(pid.String()), validate, nil
	}

	if _, err := applyRefUpdate(ctx, worldHandle, kpRef, KeypairTypeID, resolve); err != nil {
		return false, err
	}
	return false, nil
}

// ApplyWorldObjectOp applies the operation to a world object handle.
func (o *KeypairUpdateOp) ApplyWorldObjectOp(
	ctx context.Context,
	le *logrus.Entry,
	objectHandle world.ObjectState,
	sender peer.ID,
) (sysErr bool, err error) {
	// Verify the referenced keypair before updating the object root.
	keypairRef := o.GetKeypairRef()
	_, err = FollowKeypair(ctx, objectHandle.AccessWorldState, keypairRef)
	if err != nil {
		return false, err
	}

	// Replace the object's root reference with the validated keypair.
	base, _, err := objectHandle.GetRootRef(ctx)
	if err != nil {
		return false, err
	}
	_, err = objectHandle.SetRootRef(ctx, keypairRef, world.ObjectRootExpectation(base))
	return false, err
}

// _ is a type assertion
var _ world.Operation = (*KeypairUpdateOp)(nil)
