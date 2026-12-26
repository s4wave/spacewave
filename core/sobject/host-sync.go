package sobject

import (
	"bytes"
	"context"
	"slices"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/kvtx"
)

// MaxConfigSuffixEntries bounds one peer catch-up transaction.
const MaxConfigSuffixEntries = 4096

// MaxConfigSuffixBytes bounds serialized configuration history held during catch-up.
const MaxConfigSuffixBytes = 8 * 1024 * 1024

// ErrConfigHistoryUnavailable requires a trusted recovery source instead of peer catch-up.
var ErrConfigHistoryUnavailable = errors.New("shared object configuration history requires recovery")

// ErrParticipantRevoked reports a committed removal of local readable participation.
var ErrParticipantRevoked = errors.New("shared object participant access revoked")

// ErrPreparedStateStale asks the host to prepare again against the accepted version.
var ErrPreparedStateStale = errors.New("prepared shared object state is stale")

// ErrPeerImportStarved reports that concurrent writes made every bounded
// preparation attempt stale. The import stored nothing; the caller keeps the
// candidate and retries it later instead of waiting on the writer.
var ErrPeerImportStarved = errors.New("peer import preparation starved by concurrent writes")

// SOHostSyncFuncs supplies provider persistence for authenticated peer import.
// Configure these callbacks when constructing the host, before publishing it.
type SOHostSyncFuncs struct {
	// LocalAuthority is set by a provider whose Space no server orders. The
	// host then keeps writes off a key that a removed reader holds, and
	// replaces the key with a removal. It is nil when a server does both.
	LocalAuthority *SOLocalAuthority
	// Reload stops this mount's writes and restarts it without blocking, so the
	// next mount reads what storage holds. It is nil when the provider has none.
	Reload func()
	// CaptureDurability captures a conservative prefix for a state loaded on mount.
	CaptureDurability func() kvtx.DurabilityPosition
	// Capture retains an immutable accepted version without retaining the writer.
	Capture func(context.Context, string) (*SOStateCapture, error)
	// PrepareCommit encodes storage mutations outside the writer and returns a
	// commit that compares the complete captured version under that writer.
	// next is nil when the import changes nothing. Its phase says whether
	// the result is content to publish or authority alone to persist.
	PrepareCommit func(context.Context, string, *SOStateCapture, *SOHeld, []*SOConfigChange) (func(context.Context) error, error)
	// Held is the provider's authority watch, set when the provider can hold
	// authority without content (SOHeldAnchorOnly). Its hydrated value holds
	// the same state as the content watch. When nil, the authority watch is
	// the content watch.
	Held ccontainer.Watchable[*SOHeld]

	// CheckpointLock atomically installs an externally authenticated
	// invitation checkpoint. The changes written with it are the verified
	// lineage of the state's config, oldest first. The first change
	// produced the new history base. CheckpointLock is never used for peer
	// synchronization or an unauthenticated recovery candidate.
	CheckpointLock SOStateLockFunc
	// History returns a bounded oldest-first suffix between two exact head hashes.
	// It returns ErrConfigHistoryUnavailable for missing or divergent history.
	History func(context.Context, string, []byte, []byte) ([]*SOConfigChange, error)
	// Entry returns the retained configuration change addressed by its hash, or
	// nil when it is not retained.
	Entry func(context.Context, string, []byte) (*SOConfigChange, error)
	// WaitDurable waits, without forcing a flush, until every state write
	// completed before the call is durable. When nil, state writes are durable
	// when they return.
	WaitDurable func(context.Context) error
	// SubmitConfig queues a signed configuration change for the provider's
	// decision. ApplyConfigChange calls it holding the state lock, with the
	// state read under the lock and that state after the change, and
	// releases the lock before it calls the returned wait. wait returns once
	// the provider accepted or refused the change: nil when the accepted
	// state holds it, ErrConfigChainHeadMismatch when another change of its
	// base won. When nil, ApplyConfigChange commits through WriteSOState
	// under the lock.
	SubmitConfig func(ctx context.Context, sharedObjectID string, base, next *SOState, entry *SOConfigChange) (wait func(context.Context) error, err error)
}

// ReadConfigSuffix follows retained hash-addressed entries from target to base.
// When a merge on the way absorbs base, the suffix continues to that merge's
// fork instead, which ConfigSuffixBase recovers from the suffix. The caller
// provides one consistent read scope. Missing history fails closed. Returned
// entries remain untrusted until VerifyConfigChainSuffix accepts them.
func ReadConfigSuffix(ctx context.Context, base, target []byte, read func(context.Context, []byte) (*SOConfigChange, error)) ([]*SOConfigChange, error) {
	// An empty receiver head cannot supply a trust anchor.
	if len(base) == 0 || len(target) == 0 {
		return nil, ErrConfigHistoryUnavailable
	}

	// Bound both traversal work and retained bytes, including cyclic corrupt history.
	var entries []*SOConfigChange
	var size int
	for !bytes.Equal(base, target) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(entries) == MaxConfigSuffixEntries || len(target) == 0 {
			return nil, ErrConfigHistoryUnavailable
		}
		entry, err := read(ctx, target)
		if err != nil {
			return nil, err
		}
		if entry == nil {
			return nil, ErrConfigHistoryUnavailable
		}
		data, err := entry.MarshalVT()
		if err != nil {
			return nil, err
		}
		size += len(data)
		if size > MaxConfigSuffixBytes {
			return nil, ErrConfigHistoryUnavailable
		}
		hash, err := HashSOConfigChange(entry)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(hash, target) {
			return nil, ErrConfigHistoryUnavailable
		}
		if fork := AbsorbedFork(base, entry); fork != nil {
			if base, err = HashSOConfigChange(fork); err != nil {
				return nil, err
			}
		}
		entries = append(entries, entry)
		target = entry.GetPreviousHash()
	}

	// Verification and transmission consume transitions in causal order.
	slices.Reverse(entries)
	return entries, nil
}

// ReadConfigBranch follows retained hash-addressed entries back from target
// while their sequence number exceeds floor. It returns the hash before the
// oldest one, which identifies the record at floor, and the entries oldest
// first. Missing history or a branch past the suffix bounds fails closed.
func ReadConfigBranch(ctx context.Context, target []byte, floor uint64, read func(context.Context, []byte) (*SOConfigChange, error)) ([]byte, []*SOConfigChange, error) {
	// Walk back from target to the entry after floor.
	var entries []*SOConfigChange
	var size int
	for len(target) != 0 {
		entry, err := read(ctx, target)
		if err != nil {
			return nil, nil, err
		}
		if entry == nil {
			return nil, nil, ErrConfigHistoryUnavailable
		}
		if entry.GetConfigSeqno() <= floor {
			break
		}
		size += entry.SizeVT()
		if len(entries) == MaxConfigSuffixEntries || size > MaxConfigSuffixBytes {
			return nil, nil, ErrConfigHistoryUnavailable
		}
		entries = append(entries, entry)
		target = entry.GetPreviousHash()
		if entry.GetConfigSeqno() == floor+1 {
			break
		}
	}

	// Verification and transmission consume transitions in causal order.
	slices.Reverse(entries)
	return target, entries, nil
}

// ReadConfigLineage follows retained hash-addressed entries back from target,
// through genesis or the oldest entry read holds, and returns them oldest
// first. A replica sends the lineage so the receiver can resolve the config of
// every operation it holds. Past the suffix bounds ReadConfigLineage
// keeps the newest entries.
func ReadConfigLineage(ctx context.Context, target []byte, read func(context.Context, []byte) (*SOConfigChange, error)) ([]*SOConfigChange, error) {
	// Walk back from target while the entries fit the suffix bounds.
	var entries []*SOConfigChange
	var size int
	for len(target) != 0 && len(entries) < MaxConfigSuffixEntries {
		// Stop at the first entry this replica does not hold.
		entry, err := read(ctx, target)
		if errors.Is(err, ErrConfigHistoryUnavailable) {
			break
		}
		if err != nil {
			return nil, err
		}
		if entry == nil {
			break
		}
		size += entry.SizeVT()
		if size > MaxConfigSuffixBytes {
			break
		}
		entries = append(entries, entry)
		target = entry.GetPreviousHash()
	}

	// Verification and transmission consume transitions in causal order.
	slices.Reverse(entries)
	return entries, nil
}
