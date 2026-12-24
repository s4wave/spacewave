package sobject

import (
	"bytes"
	"context"

	"github.com/pkg/errors"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// Owner key rotation issues a shared object's next key epoch on its owner's
// request, so every reader holds a grant sealed with the current derivation
// instead of one only the blake3legacy fallback opens.
//
// Invariants:
//   - Only an owner of the held config rotates: PlanOwnerKeyRotation refuses
//     any other signer with ErrNotOwner before sealing anything.
//   - The roster is unchanged: the rotation writes no config change, and the
//     new epoch grants exactly the readers of the held config, each once.
//   - Every grant is current: grants are sealed through the KEM key a
//     verified bundle supplies, or the current Curve25519 derivation, never
//     blake3legacy. The owner's own grant must open without the fallback.
//   - It fails closed: when any reader's key cannot be sealed or a grant does
//     not check, no epoch is published, so no member is locked out of a
//     partial epoch.
//   - History stays readable: earlier epochs and their grants are kept.
//   - One epoch number carries one key: a local host commits the epoch only
//     onto the state it planned from, and only when no other peer could also
//     issue that epoch; the cloud server admits one epoch per number. The
//     hosting device's own Sessions are owners too, but no code signs a local
//     epoch with a Session key, so they do not count (OwnerKeyRotation.tla).

var (
	// ErrNotOwner is returned when a peer that does not own the shared
	// object asks to rotate its key.
	ErrNotOwner = errors.New("only an owner of the space can rotate its key")
	// ErrKeyRotationRaced is returned when the held state changed between
	// planning a rotation and committing it.
	ErrKeyRotationRaced = errors.New("space key or config changed during rotation; retry")
	// ErrKeyRotationShared is returned when another peer could issue the same
	// key epoch of a locally hosted shared object.
	ErrKeyRotationShared = errors.New("another owner or voter can issue key epochs of this local space")
)

// KeyEpochRotator is implemented by a SharedObject whose owner can rotate its
// key on request, publishing the epoch through the object's own host.
type KeyEpochRotator interface {
	// RotateKeyEpoch issues and publishes the key epoch after the newest one,
	// granting it to every reader of the held config. It returns the
	// published epoch.
	RotateKeyEpoch(ctx context.Context) (*SOKeyEpoch, error)
}

// PlanOwnerKeyRotation seals the key epoch after currentEpoch for every reader
// of cfg, signed by privKey, which must belong to an owner of cfg. It seals
// through resolver's KEM keys when present; resolver may be nil. It checks the
// epoch before returning it and publishes nothing.
func PlanOwnerKeyRotation(
	privKey crypto.PrivKey,
	resolver peer.KeyResolver,
	sharedObjectID string,
	cfg *SharedObjectConfig,
	currentEpoch uint64,
) (*block_transform.Config, *SOKeyEpoch, error) {
	// Refuse a signer that does not own the shared object.
	self, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return nil, nil, err
	}
	if !isConfigOwner(cfg, self.String()) {
		return nil, nil, ErrNotOwner
	}

	// List each reader once, keeping the config's order.
	readers := make([]*SOParticipantConfig, 0, len(cfg.GetParticipants()))
	listed := make(map[string]struct{}, len(cfg.GetParticipants()))
	for _, p := range cfg.GetParticipants() {
		if _, dup := listed[p.GetPeerId()]; dup || !CanReadState(p.GetRole()) {
			continue
		}
		listed[p.GetPeerId()] = struct{}{}
		readers = append(readers, p)
	}

	// Seal the next epoch, failing on any reader whose key cannot be sealed.
	if resolver == nil {
		resolver = peer.NewMemoryKeyResolver()
	}
	conf, epoch, err := RotateTransformKeyWithResolver(privKey, resolver, sharedObjectID, readers, currentEpoch, cfg.GetConfigChainSeqno())
	if err != nil {
		return nil, nil, err
	}
	if err := checkRotatedEpoch(privKey, self.String(), sharedObjectID, cfg, conf, epoch); err != nil {
		return nil, nil, errors.Wrap(err, "check rotated key epoch")
	}
	return conf, epoch, nil
}

// checkRotatedEpoch checks that epoch grants each reader of cfg exactly once
// under an authorized signature, and that self's grant opens to conf through
// the current derivation.
func checkRotatedEpoch(
	privKey crypto.PrivKey,
	self string,
	sharedObjectID string,
	cfg *SharedObjectConfig,
	conf *block_transform.Config,
	epoch *SOKeyEpoch,
) error {
	// Index the readers the epoch must grant.
	granted := make(map[string]bool, len(cfg.GetParticipants()))
	for _, p := range cfg.GetParticipants() {
		if CanReadState(p.GetRole()) {
			granted[p.GetPeerId()] = false
		}
	}

	// Accept each grant once, for a reader, under an authorized signature.
	for _, grant := range epoch.GetGrants() {
		done, reader := granted[grant.GetPeerId()]
		if !reader {
			return errors.Errorf("grant for %s, who does not read", grant.GetPeerId())
		}
		if done {
			return errors.Errorf("second grant for %s", grant.GetPeerId())
		}
		if err := grant.ValidateSignature(sharedObjectID, cfg); err != nil {
			return errors.Wrapf(err, "grant for %s", grant.GetPeerId())
		}
		granted[grant.GetPeerId()] = true
	}

	// Require a grant for every reader.
	for peerID, done := range granted {
		if !done {
			return errors.Errorf("no grant for reader %s", peerID)
		}
	}

	// Open the owner's own grant without the legacy fallback.
	own := epoch.FindGrant(self)
	inner, legacy, err := own.OpenInnerData(privKey, nil, sharedObjectID)
	if err != nil {
		return errors.Wrap(err, "open own grant")
	}
	if legacy {
		return errors.New("own grant opened only through blake3legacy")
	}
	if !inner.GetTransformConf().EqualVT(conf) {
		return errors.New("own grant holds another key")
	}
	return nil
}

// isConfigOwner reports whether peerID is an owner of cfg.
func isConfigOwner(cfg *SharedObjectConfig, peerID string) bool {
	for _, p := range cfg.GetParticipants() {
		if p.GetPeerId() == peerID && IsOwner(p.GetRole()) {
			return true
		}
	}
	return false
}

// RotateSOHostKeyEpoch rotates the key of a shared object this device hosts,
// such as a local provider Space, as the owner privKey. It plans the epoch
// outside the host lock and commits it only onto the state it planned from.
//
// ownSessions are the Sessions whose keys this device holds. Hosting enrolls
// them as owners, but only the storage identity privKey issues epochs, so they
// do not make the Space shared. The caller lists them from its own keys and
// never from what a peer says of itself.
func RotateSOHostKeyEpoch(ctx context.Context, host *SOHost, privKey crypto.PrivKey, ownSessions ...peer.ID) (*SOKeyEpoch, error) {
	// Read the held state and the key bundles its config lineage carries.
	state, err := host.GetHostState(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "get shared object state")
	}
	cfg := state.GetConfig()
	resolver, err := readConfigChainResolver(ctx, host, state)
	if err != nil {
		return nil, err
	}

	// Refuse a Space where another peer could issue the same epoch number,
	// since two keys under one number would split its readers. This device's
	// own Sessions issue none.
	self, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return nil, err
	}
	if !isConfigOwner(cfg, self.String()) {
		return nil, ErrNotOwner
	}
	own := map[string]struct{}{self.String(): {}}
	for _, id := range ownSessions {
		own[id.String()] = struct{}{}
	}
	for _, p := range cfg.GetParticipants() {
		if _, ok := own[p.GetPeerId()]; !ok && (IsOwner(p.GetRole()) || cfg.VotingWeight(p.GetPeerId()) != 0) {
			return nil, errors.Wrapf(ErrKeyRotationShared, "peer %s", p.GetPeerId())
		}
	}

	// Seal and check the next epoch outside the host lock.
	currentEpoch := state.CurrentKeyEpoch().GetEpoch()
	heldEpoch := state.CurrentKeyEpoch() != nil
	heldEpochs := len(state.GetKeyEpochs())
	_, epoch, err := PlanOwnerKeyRotation(privKey, resolver, host.GetSharedObjectID(), cfg, currentEpoch)
	if err != nil {
		return nil, err
	}

	// Commit the epoch onto the planned state, keeping every grant of it.
	soID := host.GetSharedObjectID()
	err = host.UpdateSOState(ctx, func(next *SOState) error {
		// Refuse a state another writer moved since planning. Epoch 0 and no
		// epoch read alike as number 0, so compare presence and count too.
		if next.CurrentKeyEpoch().GetEpoch() != currentEpoch ||
			(next.CurrentKeyEpoch() != nil) != heldEpoch ||
			len(next.GetKeyEpochs()) != heldEpochs ||
			!bytes.Equal(next.GetConfig().GetConfigChainHash(), cfg.GetConfigChainHash()) {
			return ErrKeyRotationRaced
		}

		// Merge the epoch and require the host kept every grant of it.
		if err := next.MergeKeyEpochs(soID, []*SOKeyEpoch{epoch}); err != nil {
			return err
		}
		if len(next.GetKeyEpoch(epoch.GetEpoch()).GetGrants()) != len(epoch.GetGrants()) {
			return errors.New("host refused a grant of the rotated key epoch")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return epoch, nil
}
