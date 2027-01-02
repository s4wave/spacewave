// Package track_spacekeys supplies track frame keys from the SOKeyEpochs of a
// Space's SharedObject, following each key rotation.
package track_spacekeys

import (
	"bytes"
	"context"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/media/track"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// RetainEpochs is how many of the newest SOKeyEpochs a keyring holds, so
// frames sealed shortly before a rotation still open after it.
const RetainEpochs = 4

// ErrNoKeyHost reports a SharedObject that holds no local state host and
// participant key to decrypt its grants with.
var ErrNoKeyHost = errors.New("shared object holds no local key epochs")

// ErrSharedObjectReleased reports that the mounted SharedObject went away.
var ErrSharedObjectReleased = errors.New("space shared object released")

// KeyHost is a mounted SharedObject that holds its state on this device with
// the local participant's key, as the local and spacewave providers do.
type KeyHost interface {
	// GetPeerID returns the local participant peer ID.
	GetPeerID() peer.ID
	// GetSOHost returns the host holding the SharedObject state.
	GetSOHost() *sobject.SOHost
	// GetPrivKey returns the local participant's private key.
	GetPrivKey() crypto.PrivKey
}

// heldGrant identifies one retained epoch's local grant, to skip state
// changes that leave the retained grants unchanged.
type heldGrant struct {
	// epoch is the SOKeyEpoch number.
	epoch uint64
	// innerData is the sealed grant body.
	innerData []byte
}

// Watch publishes the local peer's keys of the newest RetainEpochs
// SOKeyEpochs of host into ring until ctx ends or the state watch fails. The
// newest epoch is current; while the local peer holds no readable grant in
// it, publishers wait rather than seal with an older key.
func Watch(ctx context.Context, host *sobject.SOHost, localPeer peer.ID, privKey crypto.PrivKey, ring *track.EpochKeyring) error {
	// Follow the host's state container, ending when it becomes invalid.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	states, release, err := host.GetSOStateCtr(ctx, func() { cancel(ErrSharedObjectReleased) })
	if err != nil {
		return err
	}
	defer release()

	// Decrypt the retained grants whenever the current epoch or a local grant changes.
	var state *sobject.SOState
	var held []heldGrant
	var prevCurrent uint64
	published := false
	for {
		state, err = states.WaitValueChange(ctx, state, nil)
		if err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			return err
		}
		current, grants, next := retainedGrants(state, localPeer)
		if published && current == prevCurrent && slices.EqualFunc(held, next, equalHeldGrant) {
			continue
		}
		ring.SetEpochs(current, decryptGrants(host.GetGrantKeyring(), privKey, grants))
		held, prevCurrent, published = next, current, true
	}
}

// retainedGrants returns the newest epoch number and the local peer's grants
// in the newest RetainEpochs epochs of state.
func retainedGrants(state *sobject.SOState, localPeer peer.ID) (uint64, map[uint64]*sobject.SOGrant, []heldGrant) {
	// Select the newest epochs; a nil state holds none.
	epochs := state.GetKeyEpochs()
	if len(epochs) == 0 {
		return 0, nil, nil
	}
	current := epochs[len(epochs)-1].GetEpoch()
	epochs = epochs[max(0, len(epochs)-RetainEpochs):]

	// Collect the local peer's grant in each retained epoch.
	localID := localPeer.String()
	grants := make(map[uint64]*sobject.SOGrant, len(epochs))
	held := make([]heldGrant, 0, len(epochs))
	for _, epoch := range epochs {
		grant := epoch.FindGrant(localID)
		if grant == nil {
			continue
		}
		grants[epoch.GetEpoch()] = grant
		held = append(held, heldGrant{epoch: epoch.GetEpoch(), innerData: grant.GetInnerData()})
	}
	return current, grants, held
}

// decryptGrants returns the block-encryption key of each grant it can open,
// skipping an unreadable grant so the other epochs stay usable.
func decryptGrants(keyring *sobject.SOGrantKeyring, privKey crypto.PrivKey, grants map[uint64]*sobject.SOGrant) map[uint64][]byte {
	keys := make(map[uint64][]byte, len(grants))
	for epoch, grant := range grants {
		inner, err := keyring.Inner(grant, privKey)
		if err != nil {
			continue
		}
		if key := inner.BlockEncKey(); key != nil {
			keys[epoch] = key
		}
	}
	return keys
}

// equalHeldGrant reports whether a and b are the same epoch's same grant.
func equalHeldGrant(a, b heldGrant) bool {
	return a.epoch == b.epoch && bytes.Equal(a.innerData, b.innerData)
}

// Start follows the key epochs of the mounted SharedObject so into a new
// keyring until release is called or ctx ends, closing the keyring then.
func Start(ctx context.Context, so sobject.SharedObject) (*track.EpochKeyring, func(), error) {
	// Require a SharedObject holding its state and the participant key here.
	host, ok := so.(KeyHost)
	if !ok || host.GetSOHost() == nil {
		return nil, nil, ErrNoKeyHost
	}

	// Run the watch until release, failing lookups once it stops.
	ctx, cancel := context.WithCancel(ctx)
	ring := track.NewEpochKeyring()
	go func() {
		ring.Close(Watch(ctx, host.GetSOHost(), host.GetPeerID(), host.GetPrivKey(), ring))
	}()
	return ring, cancel, nil
}

// MountSpace mounts on b the Space SharedObject behind the Space world engine
// engineID and follows its key epochs. It returns the Space ID frames bind
// to. The keyring closes when release is called, ctx ends, or the mount goes
// away.
func MountSpace(ctx context.Context, b bus.Bus, engineID string) (string, track.KeyProvider, func(), error) {
	// Rebuild the Space's SharedObjectRef from its engine ID.
	ref, ok := space.SharedObjectRefFromEngineId(engineID)
	if !ok {
		return "", nil, nil, errors.Errorf("not a space world engine id: %q", engineID)
	}

	// Mount the Space, ending the key watch if the mount goes away.
	ctx, cancel := context.WithCancel(ctx)
	so, soRef, err := sobject.ExMountSharedObject(ctx, b, ref, true, cancel)
	if err != nil {
		cancel()
		return "", nil, nil, err
	}
	if so == nil {
		if soRef != nil {
			soRef.Release()
		}
		cancel()
		return "", nil, nil, errors.Wrapf(sobject.ErrSharedObjectNotFound, "space %s", ref.GetProviderResourceRef().GetId())
	}

	// Follow the mounted Space's key epochs until release.
	ring, stop, err := Start(ctx, so)
	if err != nil {
		soRef.Release()
		cancel()
		return "", nil, nil, err
	}
	return ref.GetProviderResourceRef().GetId(), ring, func() {
		stop()
		soRef.Release()
		cancel()
	}, nil
}
