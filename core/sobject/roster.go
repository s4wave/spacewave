package sobject

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// RosterHost is an optional interface on SharedObject implementations whose
// local peer can sign changes to the trimming roster as an owner.
type RosterHost interface {
	// SetRosterDropped drops exactly the writers in dropped from the trimming
	// roster. It reports false when the roster already drops them.
	SetRosterDropped(ctx context.Context, dropped []string) (bool, error)
	// OrdersConfigChanges reports whether a server accepts one of two
	// conflicting config changes before either is published. Without one, two
	// owners apart could each drop the other and checkpoint alone.
	OrdersConfigChanges() bool
}

// ErrRosterTakeover is returned when an owner of a local Space would become
// its checkpointer while the held one still participates.
var ErrRosterTakeover = errors.New("only the checkpointing owner of a local space can hand its checkpoints over")

// checkCheckpointerHandover returns ErrRosterTakeover when entry, a verified
// change of a local Space from prev to next, moves the checkpointer without
// its signature. The other owners cannot tell a checkpointer that left from
// one that is offline and still signs, and two checkpointers split the history
// for good. Removing the checkpointer remains a way out: it is a person's
// decision that the device is gone. Under group control the voters checkpoint.
func (s *SOHost) checkCheckpointerHandover(prev, next *SharedObjectConfig, entry *SOConfigChange) error {
	// Allow a change that keeps the checkpointer, or removes it.
	held := s.displacedCheckpointer(prev, next)
	if held == "" {
		return nil
	}

	// Require its signature.
	for _, sig := range entry.GetSignatures() {
		_, signer, err := sig.Signer()
		if err != nil {
			return err
		}
		if signer.String() == held {
			return nil
		}
	}
	return errors.Wrapf(ErrRosterTakeover, "checkpointer %s", held)
}

// displacedCheckpointer returns the checkpointer of prev when next, a config
// of a local Space, gives the checkpoints to another owner while it still
// participates. Otherwise it returns an empty string.
func (s *SOHost) displacedCheckpointer(prev, next *SharedObjectConfig) string {
	held := prev.Checkpointer()
	if s.syncFuncs.LocalAuthority == nil || held == "" || next.Checkpointer() == held || next.IsGroupControl() {
		return ""
	}
	if !slices.ContainsFunc(next.GetParticipants(), func(p *SOParticipantConfig) bool { return p.GetPeerId() == held }) {
		return ""
	}
	return held
}

// keepCheckpointer keeps the checkpoints of a local Space with the
// checkpointer of prev when signer, another owner, raises participants listed
// before it in next. It drops them from the trimming roster of next, so the
// host accepts the promotion. The checkpointer returns each to the roster once
// it has caught up (MaintainRoster), which hands the checkpoints over under
// its own signature.
func (s *SOHost) keepCheckpointer(prev, next *SharedObjectConfig, signer crypto.PrivKey) error {
	// Leave a promotion alone that the checkpointer signs or keeps its place in.
	held := s.displacedCheckpointer(prev, next)
	if held == "" || !isConfigOwner(next, held) {
		return nil
	}
	self, err := peer.IDFromPrivateKey(signer)
	if err != nil {
		return err
	}
	if self.String() == held {
		return nil
	}

	// Keep its place in the promotion of another owner.
	pinCheckpointer(next, held)
	return nil
}

// pinCheckpointer makes held, an owner of cfg, its checkpointer: it returns
// held to the trimming roster and drops each owner listed before it.
func pinCheckpointer(cfg *SharedObjectConfig, held string) {
	// Return held, then drop the owners ahead of it.
	dropped := slices.DeleteFunc(slices.Clone(cfg.GetRosterDroppedPeerIds()), func(id string) bool { return id == held })
	for _, p := range cfg.GetParticipants() {
		if p.GetPeerId() == held {
			break
		}
		if IsOwner(p.GetRole()) {
			dropped = append(dropped, p.GetPeerId())
		}
	}

	// Keep the list sorted and unique, as the config requires.
	slices.Sort(dropped)
	cfg.RosterDroppedPeerIds = slices.Compact(dropped)
}

// SetSORoster signs, as the owner of signer, one configuration change that
// drops exactly the writers in dropped from the trimming roster. Peers that
// cannot write are ignored. It reports false without a change when the roster
// already drops them. Under group control signer, a voter, agrees to the
// change and it returns ErrAwaitingGroup.
func SetSORoster(ctx context.Context, host *SOHost, dropped []string, signer crypto.PrivKey) (bool, error) {
	return changeSORoster(ctx, host, []crypto.PrivKey{signer}, func([]string) []string {
		return dropped
	})
}

// DropFromSORoster signs, as the owner of signer, one configuration change
// that adds the writers in peers to those the trimming roster drops. It keeps
// a writer that never writes an operation, such as a Session whose storage
// identity writes for it, from holding the stable point at zero. Peers that
// cannot write are ignored. It reports false without a change when the roster
// already drops them, and a concurrent local change of the config does not
// fail it. Under group control it returns ErrAwaitingGroup.
//
// others are further owner keys of this device. The one that belongs to the
// checkpointer signs instead of signer, since a local Space takes a change
// that hands its checkpoints over from no other key.
func DropFromSORoster(ctx context.Context, host *SOHost, peers []string, signer crypto.PrivKey, others ...crypto.PrivKey) (bool, error) {
	signers := append([]crypto.PrivKey{signer}, others...)
	return retryConfigChange(ctx, host, func() (bool, error) {
		return changeSORoster(ctx, host, signers, func(dropped []string) []string {
			return slices.Concat(dropped, peers)
		})
	})
}

// changeSORoster makes one attempt to drop the writers that next returns,
// given those the config the host holds drops. The checkpointer signs when its
// key is in signers, else the first of them does.
func changeSORoster(ctx context.Context, host *SOHost, signers []crypto.PrivKey, next func(dropped []string) []string) (bool, error) {
	// Read the current config.
	state, err := host.GetHostState(ctx)
	if err != nil {
		return false, errors.Wrap(err, "get current SO state")
	}
	current := state.GetConfig()

	// Keep the writers in peer ID order.
	writers := make(map[string]bool)
	for _, peerID := range current.Writers() {
		writers[peerID] = true
	}
	dropped := slices.DeleteFunc(slices.Clone(next(current.GetRosterDroppedPeerIds())), func(peerID string) bool {
		return !writers[peerID]
	})
	slices.Sort(dropped)
	dropped = slices.Compact(dropped)
	if slices.Equal(dropped, current.GetRosterDroppedPeerIds()) {
		return false, nil
	}

	// Select the signer.
	signer, checkpointer := signers[0], current.Checkpointer()
	for _, key := range signers[1:] {
		id, err := peer.IDFromPrivateKey(key)
		if err != nil {
			return false, err
		}
		if id.String() == checkpointer {
			signer = key
		}
	}

	// Sign and apply the change.
	nextCfg := current.CloneVT()
	nextCfg.RosterDroppedPeerIds = dropped
	if err := ChangeSOConfig(ctx, host, state, nextCfg, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SET_ROSTER, signer, nil, nil); err != nil {
		return false, err
	}
	return true, nil
}

// MaintainRoster keeps the trimming roster current while the local peer is the
// checkpointer, or the owner that takes over from a stalled one. It returns
// each dropped device to the roster once it has written under the config that
// drops it, or has built on the local peer's latest operation. A dropped writer
// acknowledges that config (Acknowledge), so a device that returns and only
// reads still comes back, and a checkpoint that covers the local peer's
// operations first does not keep it out. Once the
// operations above the checkpoint reach RosterDropBytes it drops the members
// that have not built on the local peer's latest operation, so a device that
// stays offline cannot hold the state past what a peer can sync. That includes
// an offline checkpointer where a server orders the config changes: the first
// owner whose predecessors on the roster have all fallen behind it drops them
// and becomes the checkpointer. In a local Space the other owners keep every
// operation until the checkpointer returns, or a person removes it. It
// watches the state and returns when ctx ends or a change fails. A change that
// another one overtook does not fail it: the next state decides again.
func MaintainRoster(ctx context.Context, so SharedObject, host RosterHost) error {
	return watchStates(ctx, so, func(snap SharedObjectStateSnapshot, cfg *SharedObjectConfig, peerID string) error {
		// A group changes its roster only by decision.
		if cfg.IsGroupControl() || !isOwnerPeer(cfg, peerID) {
			return nil
		}
		set, err := snap.GetOperationSet(ctx)
		if err != nil {
			return err
		}
		next := nextRosterDropped(cfg, set, peerID, host.OrdersConfigChanges())
		if slices.Equal(next, cfg.GetRosterDroppedPeerIds()) {
			return nil
		}

		// Wait for the state of the change that overtook this one.
		_, err = host.SetRosterDropped(ctx, next)
		if errors.Is(err, ErrConfigChainHeadMismatch) {
			return nil
		}
		return err
	})
}

// nextRosterDropped returns the writers the owner self should drop from the
// trimming roster, in peer ID order. Only the checkpointer, or with takeover a
// successor whose owners ahead on the roster all lag behind it once the operations reach
// RosterDropBytes, changes the roster: it keeps the dropped writers that have
// neither built on its latest operation nor written under cfg, plus, past the
// budget, the roster members that have not built on it. Past the budget writing
// under cfg does not count, since a member that returned and still lags would
// be dropped again at once. Any other owner returns the dropped writers
// unchanged.
func nextRosterDropped(cfg *SharedObjectConfig, set *SOOperationSet, self string, takeover bool) []string {
	// Act only as the checkpointer, or past the budget as its successor.
	dropped := cfg.GetRosterDroppedPeerIds()
	overBudget := set.Size() >= RosterDropBytes
	for _, member := range cfg.TrimRoster() {
		if member == self {
			break
		}
		if !isOwnerPeer(cfg, member) {
			continue
		}
		if !takeover || !overBudget || set.BuiltOnLatest(member, self) {
			return dropped
		}
	}

	// Keep the dropped writers that have not come back. An operation under cfg
	// proves its author knows it was dropped, and a checkpoint that covers
	// self's operations does not undo that. Building on self's latest operation
	// proves it only while self has one above the checkpoint: without one, the
	// last operations of a peer that never came back would pass.
	nonce, _ := set.AuthorHead(self)
	wrote := nonce != 0 && !set.Covers(self, nonce)
	next := slices.DeleteFunc(slices.Clone(dropped), func(device string) bool {
		return wrote && set.BuiltOnLatest(device, self) || !overBudget && set.WroteUnder(device, cfg.GetConfigChainHash())
	})

	// Drop the lagging members of an operation set that outgrew the budget.
	if overBudget {
		for _, member := range cfg.TrimRoster() {
			if member != self && !set.BuiltOnLatest(member, self) {
				next = append(next, member)
			}
		}
		slices.Sort(next)
	}
	return next
}
