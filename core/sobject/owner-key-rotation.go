package sobject

import (
	"context"
	"encoding/binary"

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
//   - One epoch number carries one key: the cloud server admits one epoch per
//     number. A local host commits the epoch only onto the state it planned
//     from, and only as the one owner that may issue under that config: the
//     sole owner, else the owner that signed the config, else its
//     checkpointer. The hosting device's own Sessions are owners too, but no
//     code signs a local epoch with a Session key, so a config that names a
//     Session leaves the epoch to the storage identity of the device that
//     holds the Session's key (OwnerKeyRotation.tla). Owners whose configs
//     forked number from the config hash, and a reader refuses a second key
//     for a held number (SOHost.checkIncomingEpochs).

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
	// ErrKeyEpochsUsedUp is returned when the held config of a local shared
	// object has no key epoch number left. The next config change brings more.
	ErrKeyEpochsUsedUp = errors.New("no key epoch number is left under this space config")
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

// maxRotationAttempts bounds how often a rotation plans again after another
// writer moved the state it planned from.
const maxRotationAttempts = 5

// epochNumbersPerConfig is how many key epoch numbers each config of a local
// Space has. A config with sequence number n has the numbers from n times it.
const epochNumbersPerConfig = 1 << 16

// priorLocalEpoch returns the number before the next key epoch of state in a
// local Space. The first epoch issued under a config starts at the config's
// range plus the low 16 bits of its hash, in network order, so owners who
// changed the config apart rarely pick one number. A later one follows the
// newest epoch. It returns ErrKeyEpochsUsedUp rather than leave the range,
// where another config could issue the number.
func priorLocalEpoch(state *SOState) (uint64, error) {
	// Find the range of the held config. Genesis has no fork to avoid.
	cfg := state.GetConfig()
	seqno, hash := cfg.GetConfigChainSeqno(), cfg.GetConfigChainHash()
	if seqno >= 1<<48-1 {
		return 0, ErrKeyEpochsUsedUp
	}
	base := seqno * epochNumbersPerConfig
	next := base
	if seqno != 0 && len(hash) >= 2 {
		next += uint64(binary.BigEndian.Uint16(hash[len(hash)-2:]))
	}

	// Follow the newest epoch within the range.
	current := state.CurrentKeyEpoch().GetEpoch()
	if current >= base+epochNumbersPerConfig-1 {
		return 0, ErrKeyEpochsUsedUp
	}
	return max(next, current+1) - 1, nil
}

// checkKeyIssuer returns nil when only this device may issue a key epoch under
// cfg: self is its sole owner, or headIssuer names self or a Session in own.
// Every other owner reads the same issuer and leaves the config to this
// device, so two paired Devices can each replace the key after a removal of
// their own. own holds the Sessions whose keys this device holds.
func checkKeyIssuer(cfg *SharedObjectConfig, self string, own map[string]struct{}, headIssuer func() (string, error)) error {
	// Find another peer that could issue an epoch.
	if !isConfigOwner(cfg, self) {
		return ErrNotOwner
	}
	var other string
	for _, p := range cfg.GetParticipants() {
		if _, ok := own[p.GetPeerId()]; ok || p.GetPeerId() == self {
			continue
		}
		if cfg.VotingWeight(p.GetPeerId()) != 0 {
			return errors.Wrapf(ErrKeyRotationShared, "peer %s", p.GetPeerId())
		}
		if other == "" && IsOwner(p.GetRole()) {
			other = p.GetPeerId()
		}
	}
	if other == "" {
		return nil
	}

	// The issuer of the held config is this device, or another one.
	issuer, err := headIssuer()
	if err != nil {
		return err
	}
	if issuer == "" {
		return errors.Wrapf(ErrKeyRotationShared, "peer %s", other)
	}
	if _, ok := own[issuer]; ok || issuer == self {
		return nil
	}
	return errors.Wrapf(ErrKeyRotationShared, "peer %s", issuer)
}

// configHeadIssuer returns the one owner of cfg that issues its key epochs:
// the signer of the record that produced cfg, or the checkpointer when no
// single owner of cfg signed it. A group, a recovery key, an enrolling peer
// and an owner that signed its own departure leave such a record. Every owner
// that retains the record finds the same issuer. It returns an empty string
// without the record, since another owner may read a signer from it.
func configHeadIssuer(ctx context.Context, host *SOHost, cfg *SharedObjectConfig) (string, error) {
	// Read the head's record.
	entry, err := host.ReadConfigEntry(ctx, cfg.GetConfigChainHash())
	if errors.Is(err, ErrConfigHistoryUnavailable) {
		return "", nil
	}
	if err != nil {
		return "", err
	}

	// Prefer its one signer. A group's record carries a commit instead.
	if len(entry.GetSignatures()) == 1 {
		_, signer, err := entry.GetSignatures()[0].Signer()
		if err != nil {
			return "", err
		}
		if isConfigOwner(cfg, signer.String()) {
			return signer.String(), nil
		}
	}
	return cfg.Checkpointer(), nil
}

// RotateSOHostKeyEpoch rotates the key of a shared object this device hosts,
// such as a local provider Space, as the owner privKey. It plans the epoch
// outside the host lock, commits it only onto the state it planned from, and
// plans again when another writer moved that state.
//
// ownSessions are the Sessions whose keys this device holds. Hosting enrolls
// them as owners, but only the storage identity privKey issues epochs, so they
// do not make the Space shared. The caller lists them from its own keys and
// never from what a peer says of itself.
func RotateSOHostKeyEpoch(ctx context.Context, host *SOHost, privKey crypto.PrivKey, ownSessions ...peer.ID) (*SOKeyEpoch, error) {
	for attempt := 1; ; attempt++ {
		epoch, err := tryRotateSOHostKeyEpoch(ctx, host, privKey, ownSessions)
		if !errors.Is(err, ErrKeyRotationRaced) || attempt == maxRotationAttempts {
			return epoch, err
		}
	}
}

// tryRotateSOHostKeyEpoch makes one attempt at RotateSOHostKeyEpoch. It
// returns ErrKeyRotationRaced when the state moved after planning.
func tryRotateSOHostKeyEpoch(ctx context.Context, host *SOHost, privKey crypto.PrivKey, ownSessions []peer.ID) (*SOKeyEpoch, error) {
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
	// since two keys under one number would split its readers.
	self, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return nil, err
	}
	own := make(map[string]struct{}, len(ownSessions))
	for _, id := range ownSessions {
		own[id.String()] = struct{}{}
	}
	if err := checkKeyIssuer(cfg, self.String(), own, func() (string, error) {
		return configHeadIssuer(ctx, host, cfg)
	}); err != nil {
		return nil, err
	}

	// Seal and check the next epoch outside the host lock.
	soID := host.GetSharedObjectID()
	epoch, err := planLocalEpoch(soID, state, privKey, resolver)
	if err != nil {
		return nil, err
	}

	// Commit the epoch onto the planned state. Epoch 0 and no epoch read
	// alike as number 0, so compare presence and count too.
	mark, heldEpochs := markKey(state), len(state.GetKeyEpochs())
	err = host.UpdateSOState(ctx, func(next *SOState) error {
		if markKey(next) != mark || len(next.GetKeyEpochs()) != heldEpochs {
			return ErrKeyRotationRaced
		}
		return addLocalEpoch(soID, next, epoch)
	})
	if err != nil {
		return nil, err
	}
	return epoch, nil
}

// planLocalEpoch seals the key epoch after those of state in a local Space
// for every reader of its config, signed by privKey.
func planLocalEpoch(sharedObjectID string, state *SOState, privKey crypto.PrivKey, resolver peer.KeyResolver) (*SOKeyEpoch, error) {
	prior, err := priorLocalEpoch(state)
	if err != nil {
		return nil, err
	}
	_, epoch, err := PlanOwnerKeyRotation(privKey, resolver, sharedObjectID, state.GetConfig(), prior)
	return epoch, err
}

// addLocalEpoch adds epoch to state and requires state to keep every grant.
func addLocalEpoch(sharedObjectID string, state *SOState, epoch *SOKeyEpoch) error {
	if err := state.MergeKeyEpochs(sharedObjectID, []*SOKeyEpoch{epoch}); err != nil {
		return err
	}
	if len(state.GetKeyEpoch(epoch.GetEpoch()).GetGrants()) != len(epoch.GetGrants()) {
		return errors.New("host refused a grant of the rotated key epoch")
	}
	return nil
}

// replaceRemovedKey returns the step that adds a fresh key epoch to the state
// in which signer removes participants, so the removal and the new key commit
// in one write. state is the state before the removal.
//
// The step leaves the key alone on a server ordered Space, under group
// control, and when signer is not the identity that issues this device's
// epochs. It also does when no epoch can be sealed or stored: refusing the
// removal would leave the reader in. The key then stays exposed, which holds
// writes, and the mount reports why.
//
// Cost: one lineage read before the lock, and one sealed grant for each
// reader under it.
func replaceRemovedKey(ctx context.Context, host *SOHost, state *SOState, signer crypto.PrivKey) func(*SOState) {
	// Only the storage identity of a local Space issues epochs.
	authority := host.syncFuncs.LocalAuthority
	if authority == nil || !authority.PrivKey.Equals(signer) {
		return func(*SOState) {}
	}

	// Seal nothing without the lineage's KEM keys.
	resolver, err := readConfigChainResolver(ctx, host, state)
	if err != nil {
		return func(*SOState) {}
	}
	return func(next *SOState) {
		// Seal the epoch for the readers that remain.
		if next.CurrentKeyEpoch() == nil || next.GetConfig().IsGroupControl() {
			return
		}
		epoch, err := planLocalEpoch(host.GetSharedObjectID(), next, signer, resolver)
		if err != nil {
			return
		}

		// Add it, or leave the epochs as they were.
		held := next.KeyEpochs
		if err := addLocalEpoch(host.GetSharedObjectID(), next, epoch); err != nil {
			next.KeyEpochs = held
		}
	}
}
