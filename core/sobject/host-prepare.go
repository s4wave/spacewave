package sobject

import (
	"context"
	stderrors "errors"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/kvtx"
)

// maxPeerImportAttempts bounds the preparations one import makes before it
// reports ErrPeerImportStarved. Each attempt verifies the whole candidate, so
// the bound caps the work local writes can make an import repeat.
const maxPeerImportAttempts = 3

// starvedRetryBase and starvedRetryMax bound the backoff between retries of
// an import that returned ErrPeerImportStarved.
const (
	starvedRetryBase = 50 * time.Millisecond
	starvedRetryMax  = 2 * time.Second
)

// StarvedRetryDelay returns the delay before retry n, counted from zero, of
// an import that returned ErrPeerImportStarved. It doubles from 50ms up to a
// 2s cap and is drawn from the upper half of that delay, so peers starved by
// the same writes do not retry in step.
func StarvedRetryDelay(n int) time.Duration {
	delay := min(starvedRetryBase<<min(max(n, 0), 8), starvedRetryMax)
	return delay/2 + rand.N(delay/2) //nolint:gosec // jitter spreads retries; it guards no secret.
}

// RetryStarvedImport runs importFn until it returns anything but
// ErrPeerImportStarved, waiting StarvedRetryDelay between attempts, or until
// ctx ends. A caller whose person waits on the import itself uses it, so
// contention delays the import instead of failing it. The retries prepare
// outside the provider writer, so local writes never wait on them. When ctx
// ends during a backoff it returns ErrPeerImportStarved joined with the cause.
func RetryStarvedImport(ctx context.Context, importFn func(context.Context) error) error {
	for n := 0; ; n++ {
		// Return any outcome other than starvation.
		err := importFn(ctx)
		if !errors.Is(err, ErrPeerImportStarved) {
			return err
		}

		// Back off within the caller's context, then retry.
		timer := time.NewTimer(StarvedRetryDelay(n))
		select {
		case <-ctx.Done():
			timer.Stop()
			return stderrors.Join(err, context.Cause(ctx))
		case <-timer.C:
		}
	}
}

// preparePeerImport verifies and encodes against a retained version, then
// conditionally commits. A stale result is discarded and prepared again, at
// most maxPeerImportAttempts times in all, then the import reports
// ErrPeerImportStarved. It never prepares under the provider writer, so local
// writes never wait on it. The mutation lock below records a result in
// memory; it never owns a provider writer. prepare receives the captured
// phase. content says whether a recorded result is content, which hydrates
// a host that held authority alone; a config-only result keeps its phase.
func (s *SOHost) preparePeerImport(ctx context.Context, candidate *SOState, changes []*SOConfigChange, content bool, prepare func(SOStateLock, SOHeldPhase) error) error {
	// Bound untrusted work before capturing provider state.
	if candidate.SizeVT() > MaxStateBytes || len(changes) > MaxConfigSuffixEntries {
		return ErrConfigHistoryUnavailable
	}
	size := 0
	for _, change := range changes {
		size += change.SizeVT()
		if size > MaxConfigSuffixBytes {
			return ErrConfigHistoryUnavailable
		}
	}

	// Retry only a comparison failure; a possibly committed write is never retried.
	for range maxPeerImportAttempts {
		if err := ctx.Err(); err != nil {
			return err
		}
		capture, err := s.capturePeerState(ctx)
		if err != nil {
			return err
		}
		prepared, err := s.prepareCapturedPeer(ctx, capture, content, prepare)
		if err == nil {
			err = prepared.Commit(ctx)
		}
		capture.Release()
		if errors.Is(err, ErrStateWriteUnknown) || !errors.Is(err, ErrPreparedStateStale) {
			return err
		}
	}

	// Every attempt went stale; report starvation with nothing stored.
	return ErrPeerImportStarved
}

// capturePeerState retains a provider's complete accepted version. Hosts whose
// writes are synchronous and whose only state is SOState use the lock adapter.
func (s *SOHost) capturePeerState(ctx context.Context) (*SOStateCapture, error) {
	// Prefer the provider's versioned capture.
	if s.syncFuncs.Capture != nil {
		return s.syncFuncs.Capture(ctx, s.sharedObjectID)
	}

	// Otherwise read the state once under the lock adapter.
	lock, err := s.lockFn(ctx, s.sharedObjectID)
	if err != nil {
		return nil, err
	}
	state := lock.GetSOState()
	lock.Release()
	return &SOStateCapture{State: state, Release: func() {}}, nil
}

// prepareCapturedPeer records the verified result without provider mutation,
// including a revocation that deliberately cannot decrypt the new epoch. A
// revocation is never content: it removes the local reader.
func (s *SOHost) prepareCapturedPeer(
	ctx context.Context,
	capture *SOStateCapture,
	content bool,
	prepare func(SOStateLock, SOHeldPhase) error,
) (*PreparedPeerSnapshot, error) {
	// Record what the existing invitation-independent peer rules would commit.
	var next *SOState
	var changes []*SOConfigChange
	lock := NewSOStateLock(capture.State, func(_ context.Context, state *SOState, lineage ...*SOConfigChange) error {
		next, changes = state, lineage
		return nil
	}, nil)
	result := prepare(lock, capture.Phase)
	if result != nil && !errors.Is(result, ErrParticipantRevoked) {
		return nil, result
	}

	// Content hydrates; config alone or a revocation keeps the captured phase.
	var held *SOHeld
	if next != nil {
		held = &SOHeld{State: next, Phase: capture.Phase}
		if content && result == nil {
			held.Phase = SOHeldHydrated
		}
	}

	// Prepare provider mutations outside its writer. Even an unchanged result
	// compares its version before reporting success or revocation.
	var commit func(context.Context) error
	var err error
	if s.syncFuncs.PrepareCommit != nil {
		commit, err = s.syncFuncs.PrepareCommit(ctx, s.sharedObjectID, capture, held, changes)
	} else {
		commit = func(ctx context.Context) error {
			// Take the writer and compare the state by content.
			lock, err := s.lockFn(ctx, s.sharedObjectID)
			if err != nil {
				return err
			}
			defer lock.Release()
			if !lock.GetSOState().EqualVT(capture.State) {
				return ErrPreparedStateStale
			}

			// Store nothing once cancelled; a no-op import stops at the comparison.
			if err := ctx.Err(); err != nil {
				return err
			}
			if next == nil {
				return nil
			}
			return lock.WriteSOState(ctx, next, changes...)
		}
	}
	if err != nil {
		return nil, err
	}
	return &PreparedPeerSnapshot{commit: commit, result: result}, nil
}

// GetSyncSnapshot returns accepted immutable state paired with the durability
// position captured by its commit, trimmed to what a peer takes
// (SOState.PeerSnapshot), or, for a transfer, to what a transfer carries
// (SOState.TransferSnapshot). A mounted provider retains only its current pair;
// the sync exchange owns the pinned pair until acknowledgment. Calls with the
// same transfer return the same state by pointer while the provider captures
// the same state.
func (s *SOHost) GetSyncSnapshot(ctx context.Context, transfer bool) (*SOState, kvtx.DurabilityPosition, error) {
	// Capture the accepted state with its durability position.
	var state *SOState
	var position kvtx.DurabilityPosition
	if s.syncFuncs.Capture != nil {
		capture, err := s.syncFuncs.Capture(ctx, s.sharedObjectID)
		if err != nil {
			return nil, kvtx.DurabilityPosition{}, err
		}
		defer capture.Release()
		state, position = capture.State, capture.Durability
	} else {
		var err error
		state, err = s.GetHostState(ctx)
		if err != nil {
			return nil, kvtx.DurabilityPosition{}, err
		}
		position = kvtx.NewDurabilityPosition(s.WaitDurable)
	}

	// Trim each author's pending operations to what a peer takes.
	memo, trim := &s.peerSnapshot, (*SOState).PeerSnapshot
	if transfer {
		memo, trim = &s.transferSnapshot, (*SOState).TransferSnapshot
	}
	state, err := memo.get(state, trim)
	if err != nil {
		return nil, kvtx.DurabilityPosition{}, err
	}
	return state, position, nil
}

// peerSnapshotMemo holds one trim, PeerSnapshot or TransferSnapshot, of the last
// state it was asked for. The two trims differ, so each has its own memo.
// Accepted states are immutable, so the pointer identifies the state. Every
// stream of an unchanged object gets one snapshot by pointer, by which the
// streams share its digest and index and skip advertising it again.
type peerSnapshotMemo struct {
	// mtx guards state and snapshot, and holds concurrent callers for one
	// trim.
	mtx sync.Mutex
	// state is the last state trimmed.
	state *SOState
	// snapshot is the trimmed state.
	snapshot *SOState
}

// get returns trim(state), trimming state only when it differs from the last
// state. Every call on one memo passes the same trim.
func (m *peerSnapshotMemo) get(state *SOState, trim func(*SOState) (*SOState, error)) (*SOState, error) {
	// Reuse the snapshot of the same state.
	m.mtx.Lock()
	defer m.mtx.Unlock()
	if state != nil && state == m.state {
		return m.snapshot, nil
	}

	// Trim the new state and remember it.
	snapshot, err := trim(state)
	if err != nil {
		return nil, err
	}
	m.state, m.snapshot = state, snapshot
	return snapshot, nil
}
