package sobject

import (
	"bytes"
	"context"
	"slices"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// A local Space has no server that replaces its key after a removal, so its
// host decides from retained config records whether a removed reader still
// holds the current key epoch.
//
// Invariants:
//   - No content is encrypted with an exposed key: a local write waits, and a
//     checkpoint is skipped, until an owner commits an epoch issued under a
//     config without the removed reader. The host checks again under the state
//     lock, so work that started before the removal is caught too.
//   - The answer comes from the records alone, so a restart does not lose it.
//   - One epoch number carries one key: an import that brings another key for
//     a held number is refused whole, and the held state stays as it was.

// ErrKeyEpochConflict is returned when a peer's state holds another key under
// the number of a held key epoch. Two owners issued the number while apart.
var ErrKeyEpochConflict = errors.New("peer holds another key for a held key epoch")

// SOLocalAuthority is set on a host whose Space no server orders, so its
// owners replace the key themselves.
type SOLocalAuthority struct {
	// PrivKey is the storage identity, which signs this device's key epochs
	// and opens its grants.
	PrivKey crypto.PrivKey
	// Lifetime ends with the mount, which ends a write waiting for a key.
	Lifetime context.Context
}

// SOKeyExposure tells whether a removed reader may hold the current key.
type SOKeyExposure int

const (
	// SOKeyFresh means every reader since the epoch was issued still reads.
	SOKeyFresh SOKeyExposure = iota
	// SOKeyUnproven means the retained records do not reach the config the
	// epoch was issued under.
	SOKeyUnproven
	// SOKeyExposed means a reader of the epoch was removed.
	SOKeyExposed
)

// keyMark identifies what decides the exposure of a state's current key.
type keyMark struct {
	// head is the config chain hash.
	head string
	// held is set when the state has a key epoch.
	held bool
	// epoch is the number of the current epoch.
	epoch uint64
	// since is the sequence number of the config it was issued under.
	since uint64
}

// markKey returns the mark of state.
func markKey(state *SOState) keyMark {
	epoch := state.CurrentKeyEpoch()
	return keyMark{
		head:  string(state.GetConfig().GetConfigChainHash()),
		held:  epoch != nil,
		epoch: epoch.GetEpoch(),
		since: epoch.GetConfigChainSeqno(),
	}
}

// keyExposureMemo remembers the last exposure a host computed.
type keyExposureMemo struct {
	// mtx guards the fields below.
	mtx sync.Mutex
	// known is set once mark and exposure hold an answer.
	known bool
	// mark is the state the answer is for.
	mark keyMark
	// exposure is the answer.
	exposure SOKeyExposure
	// clean is the mark last found fresh.
	clean keyMark
	// cleanConfig is the config of clean. A later check of the same epoch
	// reads the records back only to it.
	cleanConfig *SharedObjectConfig
}

// get returns the answer for mark when the memo holds it.
func (m *keyExposureMemo) get(mark keyMark) (SOKeyExposure, bool) {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	return m.exposure, m.known && m.mark == mark
}

// cleanFor returns the config last found fresh for mark's epoch, or nil.
func (m *keyExposureMemo) cleanFor(mark keyMark) *SharedObjectConfig {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	if m.clean.epoch != mark.epoch || m.clean.since != mark.since {
		return nil
	}
	return m.cleanConfig
}

// set remembers the answer for mark, whose state has cfg.
func (m *keyExposureMemo) set(mark keyMark, exposure SOKeyExposure, cfg *SharedObjectConfig) {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	m.known, m.mark, m.exposure = true, mark, exposure
	if exposure == SOKeyFresh {
		m.clean, m.cleanConfig = mark, cfg.CloneVT()
	}
}

// keyCheckApplies reports whether the host checks the exposure of state's
// key. A server replaces the key of a host without a SOLocalAuthority, and no
// member can replace the key of a local Space under group control.
func (s *SOHost) keyCheckApplies(state *SOState) bool {
	return s.syncFuncs.LocalAuthority != nil && state.CurrentKeyEpoch() != nil && !state.GetConfig().IsGroupControl()
}

// KeyExposure reports whether a removed reader may hold state's current key.
// It is fresh wherever the host does not check it: on a server ordered Space
// and under group control. The caller must not hold the state lock.
//
// It remembers the last answer. A new config head reads one retained record
// for each config change since the last fresh answer for the same epoch, or
// since the epoch was issued, within the bounds of one peer catch-up.
func (s *SOHost) KeyExposure(ctx context.Context, state *SOState) (SOKeyExposure, error) {
	// Answer from the memo.
	if !s.keyCheckApplies(state) {
		return SOKeyFresh, nil
	}
	mark := markKey(state)
	if exposure, ok := s.exposure.get(mark); ok {
		return exposure, nil
	}

	// Read the records and remember the answer.
	exposure, err := s.readKeyExposure(ctx, state.GetConfig(), mark.since, s.exposure.cleanFor(mark))
	if err != nil {
		return SOKeyUnproven, errors.Wrap(err, "check whether a removed reader holds the key")
	}
	s.exposure.set(mark, exposure, state.GetConfig())
	return exposure, nil
}

// readKeyExposure walks the config records back from cfg to the config with
// sequence number since, or to clean, and looks for a reader cfg lacks. The
// records a merge absorbs count too, since the current epoch may come from
// either branch.
func (s *SOHost) readKeyExposure(ctx context.Context, cfg *SharedObjectConfig, since uint64, clean *SharedObjectConfig) (SOKeyExposure, error) {
	// An epoch issued under cfg grants only its readers.
	switch seqno := cfg.GetConfigChainSeqno(); {
	case seqno == since:
		return SOKeyFresh, nil
	case seqno < since:
		return SOKeyUnproven, nil
	}

	// Find a config that lets a peer read who no longer does.
	readers := make(map[string]struct{}, len(cfg.GetParticipants()))
	for _, p := range cfg.GetParticipants() {
		if CanReadState(p.GetRole()) {
			readers[p.GetPeerId()] = struct{}{}
		}
	}
	lostReader := func(c *SharedObjectConfig) bool {
		return slices.ContainsFunc(c.GetParticipants(), func(p *SOParticipantConfig) bool {
			_, ok := readers[p.GetPeerId()]
			return !ok && CanReadState(p.GetRole())
		})
	}

	// Compare each config from the head back to the epoch's.
	hash := cfg.GetConfigChainHash()
	size := 0
	for range MaxConfigSuffixEntries {
		// Stop at the config an earlier check found fresh.
		if clean != nil && bytes.Equal(hash, clean.GetConfigChainHash()) {
			if lostReader(clean) {
				return SOKeyExposed, nil
			}
			return SOKeyFresh, nil
		}

		// Read the record, whose loss leaves the question open.
		entry, err := s.ReadConfigEntry(ctx, hash)
		if errors.Is(err, ErrConfigHistoryUnavailable) {
			return SOKeyUnproven, nil
		}
		if err != nil {
			return SOKeyUnproven, err
		}

		// Compare its config and those of a branch it absorbs.
		if lostReader(entry.GetConfig()) {
			return SOKeyExposed, nil
		}
		for _, absorbed := range AbsorbedConfigChanges([]*SOConfigChange{entry}) {
			if absorbed.GetConfigSeqno() >= since && lostReader(absorbed.GetConfig()) {
				return SOKeyExposed, nil
			}
		}

		// Stop at the epoch's config, or at the bounds.
		if entry.GetConfigSeqno() <= since {
			return SOKeyFresh, nil
		}
		if size += entry.SizeVT(); size > MaxConfigSuffixBytes {
			break
		}
		hash = entry.GetPreviousHash()
	}
	return SOKeyUnproven, nil
}

// mayEncrypt reports whether the current key of state, read under the state
// lock, may encrypt new content. It is false until KeyExposure has answered
// for state, since the records are not read under the lock.
func (s *SOHost) mayEncrypt(state *SOState) bool {
	if !s.keyCheckApplies(state) {
		return true
	}
	exposure, known := s.exposure.get(markKey(state))
	return known && exposure != SOKeyExposed
}

// keyExposed reports whether a removed reader holds the key the host's
// current state encrypts with.
func (s *SOHost) keyExposed(ctx context.Context) (bool, error) {
	// Copy no state for a host that checks no key.
	if s.syncFuncs.LocalAuthority == nil {
		return false, nil
	}

	// Check the current state.
	state, err := s.GetHostState(ctx)
	if err != nil {
		return false, err
	}
	exposure, err := s.KeyExposure(ctx, state)
	return exposure == SOKeyExposed, err
}

// lockToEncrypt locks the state once its current key may encrypt new content.
// It waits rather than refusing, because the World pipeline drops a refused
// write. A wait that outlives the mount returns ErrMountReloading, with
// nothing written.
func (s *SOHost) lockToEncrypt(ctx context.Context) (SOStateLock, error) {
	for {
		// Take the lock, and keep it when the held key is safe.
		lk, err := s.lockFn(ctx, s.sharedObjectID)
		if err != nil {
			return nil, err
		}
		state := lk.GetSOState()
		if s.mayEncrypt(state) {
			return lk, nil
		}
		lk.Release()

		// Read the records outside the lock, then wait out an exposed key.
		exposure, err := s.KeyExposure(ctx, state)
		if err != nil {
			return nil, err
		}
		if exposure != SOKeyExposed {
			continue
		}
		if err := s.waitKeyMarkChange(ctx, markKey(state)); err != nil {
			return nil, err
		}
	}
}

// waitKeyMarkChange waits until the host's state has another config head or
// key epoch than mark. It ends with the mount.
func (s *SOHost) waitKeyMarkChange(ctx context.Context, mark keyMark) error {
	// End the wait with the mount, whose end wakes no watch.
	lifetime := s.syncFuncs.LocalAuthority.Lifetime
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(lifetime, cancel)
	defer stop()

	// Watch for a state with another mark.
	states, release, err := s.GetSOStateCtr(waitCtx, nil)
	if err == nil {
		defer release()
		_, err = states.WaitValueWithValidator(waitCtx, func(state *SOState) (bool, error) {
			return state != nil && markKey(state) != mark, nil
		}, nil)
	}

	// Name the end that stopped the wait.
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case lifetime.Err() != nil:
		return ErrMountReloading
	}
	return err
}

// checkIncomingEpochs returns candidate with only the key epochs that can
// merge into held. It returns ErrKeyEpochConflict when an epoch carries
// another key than the held epoch of its number, and leaves out one whose key
// the local peer cannot compare. Grants are sealed at random, so equal keys
// are found by an identical grant or by opening the local peer's grants. A
// host without a SOLocalAuthority takes every epoch, since its server admits
// one per number.
func (s *SOHost) checkIncomingEpochs(held, candidate *SOState) (*SOState, error) {
	// Require one ascending entry for each number.
	authority := s.syncFuncs.LocalAuthority
	if authority == nil {
		return candidate, nil
	}
	epochs := candidate.GetKeyEpochs()
	for i := 1; i < len(epochs); i++ {
		if epochs[i-1].GetEpoch() >= epochs[i].GetEpoch() {
			return nil, errors.Wrapf(ErrKeyEpochConflict, "key epoch %d repeats", epochs[i].GetEpoch())
		}
	}

	// Compare the key of each number both states hold.
	self, err := peer.IDFromPrivateKey(authority.PrivKey)
	if err != nil {
		return nil, err
	}
	kept := make([]*SOKeyEpoch, 0, len(epochs))
	for _, epoch := range epochs {
		same, known, err := s.compareEpochKeys(held.GetKeyEpoch(epoch.GetEpoch()), epoch, authority.PrivKey, self.String())
		if err != nil {
			return nil, err
		}
		if known && !same {
			return nil, errors.Wrapf(ErrKeyEpochConflict, "key epoch %d", epoch.GetEpoch())
		}
		if known {
			kept = append(kept, epoch)
		}
	}
	if len(kept) == len(epochs) {
		return candidate, nil
	}

	// Copy the candidate around the kept epochs. The copy shares the rest.
	next := *candidate
	next.KeyEpochs = kept
	return &next, nil
}

// compareEpochKeys reports whether held and epoch, which have one number,
// carry one key. known is false when self cannot compare the keys: it opens
// only one of them, or holds no grant and epoch repeats none that held has. A
// number that held lacks, or whose grant to self does not open, has no key to
// protect, so epoch counts as the same.
func (s *SOHost) compareEpochKeys(held, epoch *SOKeyEpoch, privKey crypto.PrivKey, self string) (same, known bool, err error) {
	// Only an epoch of the same key holds an identical grant.
	if held == nil || slices.ContainsFunc(epoch.GetGrants(), func(grant *SOGrant) bool {
		return held.FindGrant(grant.GetPeerId()).EqualVT(grant)
	}) {
		return true, true, nil
	}
	own := held.FindGrant(self)
	if own == nil {
		return false, false, nil
	}

	// Open both grants to self. An unreadable grant is not an error here.
	heldKey, openErr := s.keyring.Inner(own, privKey)
	if openErr != nil {
		return true, true, nil
	}
	theirs := epoch.FindGrant(self)
	if theirs == nil {
		return false, false, nil
	}
	key, openErr := theirs.DecryptInnerData(privKey, s.sharedObjectID)
	if openErr != nil {
		return false, false, nil
	}
	return key.GetTransformConf().EqualVT(heldKey.GetTransformConf()), true, nil
}
