package provider_spacewave

import (
	"bytes"
	"context"
	"slices"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/kvtx"
)

// readConfigHistory resolves a bounded suffix from retained verified cloud
// history. Retained entries are immutable and written with the state that
// accepted them, so the traversal reads them without the acceptance lock.
func (h *cloudSOHost) readConfigHistory(ctx context.Context, soID string, base, target []byte) ([]*sobject.SOConfigChange, error) {
	return sobject.ReadConfigSuffix(ctx, base, target, func(ctx context.Context, hash []byte) (*sobject.SOConfigChange, error) {
		return h.readConfigEntry(ctx, soID, hash)
	})
}

// readConfigEntry resolves one entry from retained verified cloud history,
// returning nil when the entry is not retained.
func (h *cloudSOHost) readConfigEntry(ctx context.Context, _ string, hash []byte) (*sobject.SOConfigChange, error) {
	if h.readRetainedConfigChange == nil {
		return nil, nil
	}
	return h.readRetainedConfigChange(ctx, hash)
}

// stateWithVerifiedConfig preserves the accepted checkpoint and operations
// under the verified configuration, keeping key grants only for participants
// that can still read.
func (h *cloudSOHost) stateWithVerifiedConfig(state *sobject.SOState, config *sobject.SharedObjectConfig) *sobject.SOState {
	// A nil state stays nil.
	if state == nil {
		return nil
	}

	// Clone the state and compute read access for each participant.
	next := state.Clone()
	next.Config = config.CloneVT()
	participants := config.GetParticipants()
	readable := make(map[string]bool, len(participants))
	for _, participant := range participants {
		readable[participant.GetPeerId()] = sobject.CanReadState(participant.GetRole())
	}

	// Local revocation fences all content capabilities before notification.
	if !readable[h.peerID.String()] {
		next.KeyEpochs = nil
		next.Ops = nil
		return next
	}

	// Retain only the grants of readers.
	for _, epoch := range next.GetKeyEpochs() {
		epoch.Grants = slices.DeleteFunc(epoch.Grants, func(grant *sobject.SOGrant) bool {
			return !readable[grant.GetPeerId()]
		})
	}
	return next
}

// capturePeerState retains the held authority, its phase, its durability
// position and its acceptance version under the broadcast lock, never waiting
// for acceptMu. A writer publishes before its release replaces the version, so
// a capture that overlaps a write is always compared stale at commit. A host
// holding a verified anchor captures it without a cloud pull; a host holding
// nothing resolves its initial state first.
func (h *cloudSOHost) capturePeerState(ctx context.Context, _ string) (*sobject.SOStateCapture, error) {
	// Resolve initial authority before capturing.
	if h.heldCtr.GetValue() == nil {
		if err := h.ensureInitialState(ctx, SeedReasonColdSeed); err != nil {
			return nil, err
		}
	}
	capture := &sobject.SOStateCapture{Release: func() {}}
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		held := h.heldCtr.GetValue()
		capture.State, capture.Version, capture.Durability = held.GetState(), h.acceptVersion, h.position
		if held != nil {
			capture.Phase = held.Phase
		}
	})
	return capture, nil
}

// preparePeerCommit prepares an immutable cache delta, then compares the captured
// acceptance version before committing state, lineage and obligations together.
func (h *cloudSOHost) preparePeerCommit(
	ctx context.Context,
	_ string,
	capture *sobject.SOStateCapture,
	held *sobject.SOHeld,
	changes []*sobject.SOConfigChange,
) (func(context.Context) error, error) {
	// Commit the result's state; nil commits nothing. A result without content
	// advances only the anchor: the config, its head and the retained lineage.
	next := held.GetState()
	content := held.HasContent()

	// Pair provider obligations with the captured version under the broadcast
	// lock; encoding, verification and storage reads hold neither lock.
	var cache *api.VerifiedSOStateCache
	var stale bool
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		stale = h.acceptVersion != capture.Version
		if !stale {
			cache = h.verifiedStateCacheLocked()
		}
	})
	if stale {
		return nil, sobject.ErrPreparedStateStale
	}
	cache = cloneVerifiedStateCache(cache)
	var err error
	if cache == nil || h.persistVerifiedStateCache == nil {
		return nil, sobject.ErrConfigHistoryUnavailable
	}

	// Prepare the cache's state, lineage and storage delta before acceptance.
	var persist func(context.Context) error
	if next != nil {
		cache.CurrentConfig = next.GetConfig().CloneVT()
		cache.VerifiedConfigChainHash = bytes.Clone(next.GetConfig().GetConfigChainHash())
		cache.VerifiedConfigChainSeqno = next.GetConfig().GetConfigChainSeqno()
		if content {
			cache.PeerState = next.Clone()
		}
		if h.prepareVerifiedStateCache != nil {
			persist, err = h.prepareVerifiedStateCache(ctx, cache, changes)
			if err != nil {
				return nil, err
			}
		} else {
			// Hosts supplied only a synchronous persistence callback retain its contract.
			persist = func(ctx context.Context) error { return h.persistVerifiedStateCache(ctx, cache, changes) }
		}
	}

	// Compare before persistence and publish only after the atomic write succeeds.
	return func(ctx context.Context) error {
		// Take acceptance and discard a result whose captured version was
		// replaced. A stale, cancelled or no-op commit writes nothing, so it
		// keeps the version and never makes a concurrent import stale.
		release, err := h.lockAcceptKeepVersion(ctx)
		if err != nil {
			return err
		}
		defer release()
		if h.acceptVersion != capture.Version {
			return sobject.ErrPreparedStateStale
		}

		// Store nothing once cancelled; a no-op import stops at the comparison.
		if err := ctx.Err(); err != nil {
			return err
		}
		if next == nil {
			return nil
		}

		// Persist atomically; an uncertain outcome retires the mount. Any
		// persist attempt may change stored acceptance, so it replaces the
		// version after publishing, before acceptance is released.
		defer h.replaceAcceptVersion()
		commitCtx, receipt := kvtx.WithDurabilityReceipt(ctx)
		if err := persist(commitCtx); err != nil {
			if errors.Is(err, sobject.ErrPreparedStateStale) {
				return err
			}
			return h.persistUnknown(err)
		}
		if h.prepareVerifiedStateCache != nil {
			h.lastPersistPosition = receipt.Position()
		}

		// Publish the accepted state with its durability position.
		h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			// Replace verified metadata and state, then wake watchers once.
			h.verifiedConfig = cache.CurrentConfig
			h.lastConfigChainHash = cache.VerifiedConfigChainHash
			h.verifiedConfigChainSeqno = cache.VerifiedConfigChainSeqno
			if content {
				h.peerState = cache.PeerState
				h.setAcceptedState(next)
			} else {
				h.heldCtr.SetValue(&sobject.SOHeld{State: next, Phase: sobject.SOHeldAnchorOnly})
			}
			broadcast()
		})
		return nil
	}, nil
}

// setAcceptedState publishes state and its fixed durability prefix together,
// and holds it as hydrated authority. The caller holds acceptance and the
// broadcast lock, or is initializing h.
func (h *cloudSOHost) setAcceptedState(state *sobject.SOState) {
	h.position = h.lastPersistPosition
	h.stateCtr.SetValue(state)
	if held := h.heldCtr.GetValue(); held.GetState() != state || (state != nil && !held.HasContent()) {
		held = nil
		if state != nil {
			held = &sobject.SOHeld{State: state}
		}
		h.heldCtr.SetValue(held)
	}
}

// anchorState returns the authority a verified anchor grants without content:
// the verified config and the key epochs, keeping grants only for readers.
// The caller holds the broadcast lock or is initializing h.
func (h *cloudSOHost) anchorState() *sobject.SOState {
	return h.stateWithVerifiedConfig(&sobject.SOState{KeyEpochs: h.keyEpochs}, h.verifiedConfig)
}

// refreshAnchorLocked re-derives the held anchor from the verified fields
// after a cloud acceptance advanced them while the host holds no content, so
// peer admission never runs under a config the cloud has replaced. The caller
// holds acceptance and the broadcast lock.
func (h *cloudSOHost) refreshAnchorLocked() {
	if held := h.heldCtr.GetValue(); held != nil && held.Phase == sobject.SOHeldAnchorOnly && h.stateCtr.GetValue() == nil {
		h.heldCtr.SetValue(&sobject.SOHeld{State: h.anchorState(), Phase: sobject.SOHeldAnchorOnly})
	}
}
