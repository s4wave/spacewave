package sobject

import (
	"bytes"
	"context"
	"slices"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/refcount"
	"github.com/pkg/errors"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// SOStateWatchFunc is a function to watch the SOState for changes.
type SOStateWatchFunc = func(ctx context.Context, sharedObjectID string, released func()) (ccontainer.Watchable[*SOState], func(), error)

// SOStateLockFunc is a function to lock and load the SOState.
type SOStateLockFunc = func(ctx context.Context, sharedObjectID string) (SOStateLock, error)

// SOHost is the implementation of the shared object host logic for a SOState container.
type SOHost struct {
	// watchFn is the function to call to watch the SOState.
	watchFn SOStateWatchFunc
	// lockFn is the function to call to lock and load the SOState.
	lockFn SOStateLockFunc
	// syncFuncs supplies provider-specific peer import and history reads.
	syncFuncs SOHostSyncFuncs
	// sharedObjectID is the id of the shared object.
	sharedObjectID string
	// verifier builds the operation sets of the states of the shared object.
	verifier *SOOperationVerifier
	// keyring decrypts the local peer's grants in the states of the shared object.
	keyring *SOGrantKeyring
	// soRc contains the shared object refcount instance.
	soRc *refcount.RefCount[ccontainer.Watchable[*SOState]]
	// peerSnapshot memoizes the last captured state's PeerSnapshot.
	peerSnapshot peerSnapshotMemo
	// exposure memoizes the last KeyExposure answer.
	exposure keyExposureMemo
	// transferSnapshot memoizes the last captured state's TransferSnapshot.
	transferSnapshot peerSnapshotMemo
}

// NewSOHost constructs a new shared object host.
//
// ctx can be nil.
func NewSOHost(ctx context.Context, watchFn SOStateWatchFunc, lockFn SOStateLockFunc, sharedObjectID string, syncFuncs ...*SOHostSyncFuncs) *SOHost {
	h := &SOHost{
		watchFn:        watchFn,
		lockFn:         lockFn,
		sharedObjectID: sharedObjectID,
		verifier:       NewSOOperationVerifier(sharedObjectID),
		keyring:        NewSOGrantKeyring(sharedObjectID),
	}
	if len(syncFuncs) != 0 && syncFuncs[0] != nil {
		h.syncFuncs = *syncFuncs[0]
	}
	h.soRc = refcount.NewRefCount(ctx, false, nil, nil, func(ctx context.Context, released func()) (ccontainer.Watchable[*SOState], func(), error) {
		return watchFn(ctx, sharedObjectID, released)
	})
	return h
}

// SetContext updates the context on the refcount.
//
// Returns if the context was updated.
func (s *SOHost) SetContext(ctx context.Context) bool {
	return s.soRc.SetContext(ctx)
}

// ClearContext clears the context and shuts down all routines.
func (s *SOHost) ClearContext() {
	s.soRc.ClearContext()
}

// GetSharedObjectID returns the sharedObjectID for the SOHost.
func (s *SOHost) GetSharedObjectID() string {
	return s.sharedObjectID
}

// OperationSet returns the verified operations above state's checkpoint through
// the host's shared cache, checking only operations not held unchanged last time.
func (s *SOHost) OperationSet(state *SOState) (*SOOperationSet, error) {
	return s.verifier.OperationSet(state)
}

// AdoptCheckpoint adopts next into state through the host's shared verification
// cache. The caller holds state for mutation, as with SOState.AdoptCheckpoint.
func (s *SOHost) AdoptCheckpoint(state *SOState, next *SOCheckpoint) error {
	return s.verifier.AdoptCheckpoint(state, next)
}

// NewStateParticipantHandle returns a participant snapshot of state whose
// verification and grant caches are shared with the host's other snapshots.
func (s *SOHost) NewStateParticipantHandle(
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	state *SOState,
	privKey crypto.PrivKey,
	localPeerID peer.ID,
) *SOStateParticipantHandle {
	return NewSOStateParticipantHandle(le, sfs, s.sharedObjectID, state, privKey, localPeerID).
		WithOperationVerifier(s.verifier).
		WithGrantKeyring(s.keyring)
}

// GetGrantKeyring returns the keyring of the local peer's grants. Snapshots of
// the host's states share it, so a new state decrypts only a new grant.
func (s *SOHost) GetGrantKeyring() *SOGrantKeyring {
	return s.keyring
}

// GetSOStateCtr watches the shared object state with the refcount container.
func (s *SOHost) GetSOStateCtr(ctx context.Context, released func()) (ccontainer.Watchable[*SOState], func(), error) {
	return s.soRc.ResolveWithReleased(ctx, released)
}

// GetHostState returns a snapshot of the current SOState.
// Its signed operations are immutable and shared with the held state.
func (s *SOHost) GetHostState(ctx context.Context) (*SOState, error) {
	// Retain the watched state until its snapshot has been copied.
	watchable, rel, err := s.soRc.Resolve(ctx)
	if err != nil {
		return nil, err
	}
	defer rel()

	// Return an independent snapshot once the state becomes available.
	st, err := watchable.WaitValue(ctx, nil)
	if err != nil {
		return nil, err
	}
	return st.Clone(), nil
}

// GetHeldCtr watches the authority the host holds. Unlike GetSOStateCtr, its
// value can be authority without content (SOHeldAnchorOnly), which peer
// synchronization admits and imports against but never advertises.
func (s *SOHost) GetHeldCtr(ctx context.Context, released func()) (ccontainer.Watchable[*SOHeld], func(), error) {
	// Retain the host for the watch's lifetime.
	states, rel, err := s.soRc.ResolveWithReleased(ctx, released)
	if err != nil {
		return nil, nil, err
	}

	// Prefer the provider's authority watch.
	if s.syncFuncs.Held != nil {
		return s.syncFuncs.Held, rel, nil
	}
	return &hydratedWatchable{states: states}, rel, nil
}

// GetHeldState returns the authority the host holds once it holds any. Its
// state is a snapshot, as GetHostState returns.
func (s *SOHost) GetHeldState(ctx context.Context) (*SOHeld, error) {
	// Retain the watch until the snapshot has been copied.
	helds, rel, err := s.GetHeldCtr(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer rel()

	// Return an independent snapshot once authority is held.
	held, err := helds.WaitValue(ctx, nil)
	if err != nil {
		return nil, err
	}
	return &SOHeld{State: held.GetState().Clone(), Phase: held.Phase}, nil
}

// UpdateSOState locks the SO state, clones it, calls the provided function
// to mutate the clone, then writes the updated state with changes, the config
// changes it commits. fn may edit the state's fields and operation slice, but
// not signed operations.
func (s *SOHost) UpdateSOState(ctx context.Context, fn func(state *SOState) error, changes ...*SOConfigChange) error {
	// Hold the provider lock through mutation and persistence.
	lk, err := s.lockFn(ctx, s.sharedObjectID)
	if err != nil {
		return err
	}
	defer lk.Release()

	// Apply the mutation to an independent state and commit on success.
	nextState := lk.GetSOState().Clone()
	if err := fn(nextState); err != nil {
		return err
	}
	return lk.WriteSOState(ctx, nextState, changes...)
}

// WaitDurable waits until every state write completed before the call is
// durable. Callers that send state off the machine capture it, call
// WaitDurable, then send, so no peer sees a state a power loss could undo.
func (s *SOHost) WaitDurable(ctx context.Context) error {
	if s.syncFuncs.WaitDurable == nil {
		return nil
	}
	return s.syncFuncs.WaitDurable(ctx)
}

// ReadConfigHistory returns retained transitions between exact configuration heads.
func (s *SOHost) ReadConfigHistory(ctx context.Context, base, target []byte) ([]*SOConfigChange, error) {
	if bytes.Equal(base, target) && len(base) != 0 {
		return nil, nil
	}
	if s.syncFuncs.History == nil {
		return nil, ErrConfigHistoryUnavailable
	}
	return s.syncFuncs.History(ctx, s.sharedObjectID, base, target)
}

// unappliedConfigChanges drops the proof prefix through the held checkpoint's
// head when the proof does not already link to it. Ordinary sync can apply part
// of a peer's proof while the proof is in flight. The remaining changes must
// still link to that head.
func unappliedConfigChanges(head []byte, changes []*SOConfigChange) ([]*SOConfigChange, error) {
	if len(changes) == 0 || bytes.Equal(changes[0].GetPreviousHash(), head) {
		return changes, nil
	}
	for i, change := range changes {
		hash, err := HashSOConfigChange(change)
		if err != nil {
			return nil, err
		}
		if bytes.Equal(hash, head) {
			return changes[i+1:], nil
		}
	}
	return changes, nil
}

// ReadConfigEntry returns the retained transition that produced an exact head.
func (s *SOHost) ReadConfigEntry(ctx context.Context, head []byte) (*SOConfigChange, error) {
	// Read the entry the head identifies.
	if s.syncFuncs.Entry == nil || len(head) == 0 {
		return nil, ErrConfigHistoryUnavailable
	}
	entry, err := s.syncFuncs.Entry(ctx, s.sharedObjectID, head)
	if err != nil {
		return nil, err
	}
	if entry == nil {
		return nil, ErrConfigHistoryUnavailable
	}
	hash, err := HashSOConfigChange(entry)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(hash, head) {
		return nil, ErrConfigHistoryUnavailable
	}
	return entry, nil
}

// ReadConfigLineage returns the retained changes that lead to the config head
// target, oldest first. See ReadConfigLineage.
func (s *SOHost) ReadConfigLineage(ctx context.Context, target []byte) ([]*SOConfigChange, error) {
	if s.syncFuncs.Entry == nil {
		return nil, nil
	}
	return ReadConfigLineage(ctx, target, s.ReadConfigEntry)
}

// ImportPeerSnapshot verifies a candidate against held authority and commits it
// with its lineage. Verification and access validation run outside the provider
// writer against a captured accepted version. A committed local removal returns ErrParticipantRevoked.
func (s *SOHost) ImportPeerSnapshot(
	ctx context.Context,
	candidate *SOState,
	changes []*SOConfigChange,
	localPeer peer.ID,
	validateAccess func(context.Context, *SOState) error,
) error {
	return s.preparePeerImport(ctx, candidate, changes, true, func(lock SOStateLock, phase SOHeldPhase) error {
		// Authenticate the exact configuration using the checkpoint held by this lock.
		previous := lock.GetSOState()
		changes, err := unappliedConfigChanges(previous.GetConfig().GetConfigChainHash(), changes)
		if err != nil {
			return err
		}
		if err := s.checkMergeFloor(ctx, previous, changes); err != nil {
			return err
		}
		if err := VerifyConfigChainSuffix(s.sharedObjectID, previous.GetConfig(), candidate.GetConfig(), changes); err != nil {
			return errors.Wrap(err, "peer snapshot configuration authority")
		}
		return s.mergePeerSnapshot(ctx, lock, candidate, changes, localPeer, validateAccess, phase == SOHeldAnchorOnly)
	})
}

// ImportPeerConfig adopts the changes that follow the held config head, each
// authorized by the config before it, without adopting any other state. It
// serves a participant whose config predates the key of a peer that holds a
// newer one, so it accepts only changes that extend the held head, never a
// branch to merge. It returns the number of changes adopted, and zero when
// changes do not extend the held head. A committed local removal returns
// ErrParticipantRevoked.
func (s *SOHost) ImportPeerConfig(
	ctx context.Context,
	changes []*SOConfigChange,
	localPeer peer.ID,
	validateAccess func(context.Context, *SOState) error,
) (int, error) {
	var adopted int
	err := s.preparePeerImport(ctx, &SOState{}, changes, false, func(lock SOStateLock, _ SOHeldPhase) error {
		// Count from zero on each preparation attempt.
		adopted = 0

		// Keep only the changes after the held head, matched by hash before any
		// signature is checked.
		previous := lock.GetSOState()
		head := previous.GetConfig().GetConfigChainHash()
		changes, err := unappliedConfigChanges(head, changes)
		if err != nil {
			return err
		}
		if len(head) == 0 || len(changes) == 0 || !bytes.Equal(changes[0].GetPreviousHash(), head) {
			return nil
		}

		// Authenticate each change against the config before it.
		config := previous.GetConfig()
		for i, change := range changes {
			if !isPeerConfigChange(change.GetChangeType()) {
				return errors.Errorf("peer config change[%d]: unsupported change %s", i, change.GetChangeType())
			}
			config, err = VerifyConfigChange(s.sharedObjectID, config, change)
			if err != nil {
				return errors.Wrapf(err, "peer config change[%d]", i)
			}
		}

		// Commit the config alone, as a snapshot that carries nothing else.
		if err := s.mergePeerSnapshot(ctx, lock, &SOState{Config: config}, changes, localPeer, validateAccess, false); err != nil {
			return err
		}
		adopted = len(changes)
		return nil
	})
	return adopted, err
}

// mergePeerSnapshot records the candidate merge against captured state.
// lock is an in-memory preparation recorder, never a provider writer. The caller
// authenticated the candidate configuration against this captured state.
// hydrate records the merge even when it equals the captured state, because
// the captured state is authority alone and the merge is the first content.
// That content must carry a signed checkpoint: a state without one claims the
// object was never written, which no signature backs, so only the cloud may
// make that claim.
func (s *SOHost) mergePeerSnapshot(
	ctx context.Context,
	lock SOStateLock,
	candidate *SOState,
	changes []*SOConfigChange,
	localPeer peer.ID,
	validateAccess func(context.Context, *SOState) error,
	hydrate bool,
) error {
	// Find whether the local peer can still read the candidate.
	previous := lock.GetSOState()
	readable := false
	for _, participant := range candidate.GetConfig().GetParticipants() {
		if participant.GetPeerId() == localPeer.String() && CanReadState(participant.GetRole()) {
			readable = true
			break
		}
	}

	// Apply proven revocation independently of access to new keys.
	if !readable {
		if len(changes) == 0 {
			return ErrParticipantRevoked
		}
		next := previous.Clone()
		next.Config = candidate.GetConfig().CloneVT()
		next.KeyEpochs = nil
		next.Ops = nil
		next.ControlMessages = nil
		if err := lock.WriteSOState(ctx, next, changes...); err != nil {
			return err
		}
		return ErrParticipantRevoked
	}

	// Merge the candidate into the held state. Invitations stay locally
	// administered.
	candidate, err := s.checkIncomingEpochs(previous, candidate)
	if err != nil {
		return err
	}
	next := previous.Clone()
	if err := next.mergeSnapshot(s.sharedObjectID, s.verifier, candidate, localPeer.String()); err != nil {
		return err
	}

	// Check the merged state, reusing previously verified operations and
	// sequences. mergeSnapshotOps enforced the byte caps on each operation it
	// took, and the held state may keep this replica's own writes above them.
	if err := s.verifier.ValidateStored(next); err != nil {
		return errors.Wrap(err, "peer snapshot state")
	}
	if validateAccess != nil {
		if err := validateAccess(ctx, next); err != nil {
			return errors.Wrap(err, "inaccessible peer snapshot")
		}
	}

	// Hydrate only from signed content.
	if hydrate && next.GetCheckpoint().SizeVT() == 0 {
		return errors.New("peer snapshot has no checkpoint to hydrate from")
	}

	// Avoid publishing unchanged snapshots back through watches or provider writes.
	if !hydrate && next.EqualVT(previous) {
		return nil
	}
	return lock.WriteSOState(ctx, next, changes...)
}

// mergeSnapshot adopts the config and checkpoint of a candidate whose config
// the caller authenticated, then merges its grants, operations, sequence and
// control messages. The state keeps its own operations and invitations.
// localPeer is this replica's peer ID, whose own writes do not count against
// the byte caps of the merged operations, or empty to count every author.
func (s *SOState) mergeSnapshot(sharedObjectID string, v *SOOperationVerifier, candidate *SOState, localPeer string) error {
	// Adopt the verified config and any newer candidate checkpoint.
	s.Config = candidate.GetConfig().CloneVT()
	s.pruneControlMessages()
	if checkpoint := candidate.GetCheckpoint(); checkpoint.SizeVT() != 0 && !s.GetCheckpoint().EqualVT(checkpoint) {
		var err error
		if v != nil {
			err = v.AdoptCheckpoint(s, checkpoint)
		} else {
			err = s.AdoptCheckpoint(sharedObjectID, checkpoint)
		}
		if err != nil {
			return errors.Wrap(err, "peer snapshot checkpoint")
		}
	}

	// Merge key epochs, operations, sequence positions, and control messages.
	if err := s.MergeKeyEpochs(sharedObjectID, candidate.GetKeyEpochs()); err != nil {
		return errors.Wrap(err, "peer snapshot key epochs")
	}
	if err := s.mergeSnapshotOps(sharedObjectID, candidate.GetOps(), localPeer); err != nil {
		return err
	}
	if err := s.mergeSnapshotSequence(sharedObjectID, candidate.GetSequence()); err != nil {
		return err
	}
	s.MergeControlMessages(sharedObjectID, candidate.GetControlMessages())
	return nil
}

// mergeSnapshotOps adds only operations from candidateOps not already held by s,
// avoiding O(N log N) SHA-256 re-hashing on unchanged or delta peer snapshots.
//
// The new operations are admitted parent first across authors
// (PendingByteCap.tla Merges, parentFirst): one becomes a candidate only once
// the state holds, or the checkpoint covers, its author's previous operation
// and every parent it links to, and the byte caps admit candidates until they
// refuse one. A refused or missing operation's descendants are skipped, as is
// every later operation of a refused author, so the state never holds an
// operation without the operations it links to, and the caps fill with
// operations the receiver can order instead of stalling behind another
// author's refused one. The operations of localPeer, this replica's own
// writes, count toward neither cap and are never refused. MaxOperations stops
// the merge at the first operation it refuses. A refusal does not fail the
// merge: the source keeps the refused operations, and its next snapshot
// carries them once a checkpoint frees room, so a writer whose unordered
// operations exceed the caps still has them ordered one prefix at a time.
// Each call reads every held and candidate operation once, parses and hashes
// each new one once, hashes only the held operations a new one links to, and
// orders the new ones on a heap.
func (s *SOState) mergeSnapshotOps(sharedObjectID string, candidateOps []*SOOperation, localPeer string) error {
	// Fast path: identical sorted slices need no hashing or merging.
	if len(candidateOps) == 0 || slices.EqualFunc(s.Ops, candidateOps, (*SOOperation).EqualVT) {
		return nil
	}

	// Index held operations by their signed body bytes, which uniquely
	// determine Hash(), and by author position, and count their pending
	// bytes once.
	held := make(map[string]struct{}, len(s.Ops))
	heldAt := make(map[soAuthorSeq][]*SOOperation, len(s.Ops))
	tally := &pendingTally{exempt: localPeer, authors: make(map[string]uint64)}
	for _, op := range s.Ops {
		peerID, nonce, err := operationPosition(op)
		if err != nil {
			return err
		}
		pos := soAuthorSeq{author: string(peerID), nonce: nonce}
		held[string(op.GetInner())] = struct{}{}
		heldAt[pos] = append(heldAt[pos], op)
		tally.add(pos.author, operationByteSize(op))
	}

	// Collect the new operations the checkpoint does not cover, refusing the
	// snapshot when an operation body does not parse.
	checkpoint, err := s.GetCheckpointInner()
	if err != nil {
		return err
	}
	covered := NewSOOperationSet(sharedObjectID, checkpoint)
	var added []admitNode
	for _, op := range candidateOps {
		if _, ok := held[string(op.GetInner())]; ok {
			continue
		}
		inner := &SOOperationInner{}
		if err := inner.UnmarshalVT(op.GetInner()); err != nil {
			return errors.Wrap(err, "peer snapshot operation")
		}
		if covered.Covers(inner.GetPeerId(), inner.GetNonce()) {
			continue
		}
		added = append(added, admitNode{op: op, inner: inner, hash: string(op.Hash())})
	}

	// Hash only the held operations linked by added operations and order them parent first.
	q := newParentFirstForAdded(added, heldAt, covered)

	// Add the candidates parent first until the caps refuse each author, and
	// stop at the operation count limit.
	refused := make(map[string]struct{})
	for i, more := q.next(); more; i, more = q.next() {
		n := &added[i]
		author := n.inner.GetPeerId()
		if _, ok := refused[author]; ok {
			continue
		}
		size := operationByteSize(n.op)
		if err := tally.check(author, size); err != nil {
			refused[author] = struct{}{}
			continue
		}
		ok, err := s.AddAcceptedOperation(sharedObjectID, n.op)
		if errors.Is(err, ErrMaxCountExceeded) {
			return nil
		}
		if err != nil {
			return errors.Wrap(err, "peer snapshot operation")
		}
		if ok {
			tally.add(author, size)
		}
		q.take(i)
	}
	return nil
}

// mergeSnapshotSequence adds only sequence records from candidateSeq not
// already held by s, avoiding redundant SHA-256 hashing on peer snapshots.
func (s *SOState) mergeSnapshotSequence(sharedObjectID string, candidateSeq []*SOSequence) error {
	// Fast path: identical sorted slices need no hashing or merging.
	if len(candidateSeq) == 0 || slices.EqualFunc(s.Sequence, candidateSeq, (*SOSequence).EqualVT) {
		return nil
	}

	// Index held sequence records by their signed body bytes.
	held := make(map[string]struct{}, len(s.Sequence))
	for _, rec := range s.Sequence {
		held[string(rec.GetInner())] = struct{}{}
	}
	for _, record := range candidateSeq {
		if _, ok := held[string(record.GetInner())]; ok {
			continue
		}
		if _, err := s.AddSequence(sharedObjectID, record); err != nil {
			return errors.Wrap(err, "peer snapshot sequence")
		}
	}
	return nil
}

// InstallInviteSnapshot installs an explicit, externally authenticated
// invitation result with lineage, the inviter's retained changes leading to
// its config, oldest first. The lineage lets this replica resolve the config
// of every operation the candidate holds. The caller must have authenticated
// the invitation owner and its response before calling this operation.
//
// The invitation replaces the held state, so the caller must hold no state it
// needs: a replica that holds the object calls MergeInviteSnapshot instead.
// Ordinary peer synchronization must use ImportPeerSnapshot.
func (s *SOHost) InstallInviteSnapshot(ctx context.Context, candidate *SOState, lineage []*SOConfigChange) error {
	return s.writeInviteSnapshot(ctx, candidate, lineage, func(*SOState) (*SOState, error) {
		return candidate.Clone(), nil
	})
}

// MergeInviteSnapshot merges an invitation result into the state this replica
// holds. The lineage must extend the held config, which authorizes every
// change, so the replica keeps its own operations and invitations. A stale
// invitation, one from an unrelated chain, or one beyond the retained lineage
// is refused, because installing it would roll back or replace the authority
// the replica holds. See InstallInviteSnapshot for the arguments.
func (s *SOHost) MergeInviteSnapshot(ctx context.Context, candidate *SOState, lineage []*SOConfigChange) error {
	return s.writeInviteSnapshot(ctx, candidate, lineage, func(held *SOState) (*SOState, error) {
		return s.mergeInvitation(held, candidate, lineage)
	})
}

// writeInviteSnapshot validates an invitation, then commits the state next
// derives from the held state with the invitation's lineage. It settles the
// candidate's grants from before a removal (SOState.SettleServedGrants), so the
// candidate must not be shared.
func (s *SOHost) writeInviteSnapshot(
	ctx context.Context,
	candidate *SOState,
	lineage []*SOConfigChange,
	next func(held *SOState) (*SOState, error),
) error {
	// Validate the new checkpoint and lineage before opening the provider's
	// replacement boundary.
	if s.syncFuncs.CheckpointLock == nil || len(candidate.GetConfig().GetConfigChainHash()) == 0 {
		return ErrConfigHistoryUnavailable
	}
	if err := candidate.SettleServedGrants(nil); err != nil {
		return errors.Wrap(err, "settle invitation grants")
	}
	if err := candidate.Validate(s.sharedObjectID); err != nil {
		return err
	}
	if err := candidate.ValidateAuthority(s.sharedObjectID); err != nil {
		return err
	}
	if _, err := VerifyConfigLineage(s.sharedObjectID, candidate.GetConfig(), lineage); err != nil {
		return errors.Wrap(err, "invitation config lineage")
	}

	// Commit state, its checkpoint and its lineage under one provider lock.
	lock, err := s.syncFuncs.CheckpointLock(ctx, s.sharedObjectID)
	if err != nil {
		return err
	}
	defer lock.Release()
	state, err := next(lock.GetSOState())
	if err != nil {
		return err
	}
	return lock.WriteSOState(ctx, state, lineage...)
}

// mergeInvitation returns the held state advanced to the invitation's config,
// which the lineage must reach from the held config head. The held state keeps
// its operations and invitations. The invitation's invites replace the held
// invites of the same ID.
func (s *SOHost) mergeInvitation(held, candidate *SOState, lineage []*SOConfigChange) (*SOState, error) {
	// Authenticate the invitation as an extension of the held config.
	suffix, err := unappliedConfigChanges(held.GetConfig().GetConfigChainHash(), lineage)
	if err != nil {
		return nil, err
	}
	if err := VerifyConfigChainSuffix(s.sharedObjectID, held.GetConfig(), candidate.GetConfig(), suffix); err != nil {
		return nil, errors.Wrap(err, "invitation configuration authority")
	}

	// Merge the invitation into a copy of the held state.
	merging, err := s.checkIncomingEpochs(held, candidate)
	if err != nil {
		return nil, err
	}
	next := held.Clone()
	if err := next.mergeSnapshot(s.sharedObjectID, s.verifier, merging, ""); err != nil {
		return nil, err
	}

	// Replace held invites by ID and append new ones.
	byID := make(map[string]int, len(next.Invites))
	for i, invite := range next.Invites {
		byID[invite.GetInviteId()] = i
	}
	for _, invite := range candidate.Clone().GetInvites() {
		if idx, ok := byID[invite.GetInviteId()]; ok {
			next.Invites[idx] = invite
			continue
		}
		byID[invite.GetInviteId()] = len(next.Invites)
		next.Invites = append(next.Invites, invite)
	}

	// Check the merged state. writeInviteSnapshot checked the invitation
	// against the byte caps, and mergeSnapshotOps capped each operation it
	// took, while the held state may keep this replica's own writes above
	// them.
	if err := next.ValidateStored(s.sharedObjectID); err != nil {
		return nil, errors.Wrap(err, "invitation state")
	}
	return next, nil
}

// ApplyConfigChange applies a signed SOConfigChange to the shared object state.
//
// Verifies chain integrity (previous_hash matches current config_chain_hash,
// authorization from the current config), then replaces the config with the
// entry's config and updates the config_chain_hash. In a local Space a change
// that takes over the checkpoints returns ErrRosterTakeover.
//
// If fn is non-nil it is called after the config is applied but before the
// state is written, allowing additional atomic mutations (e.g. grant issuance).
func (s *SOHost) ApplyConfigChange(ctx context.Context, entry *SOConfigChange, fn func(state *SOState) error) error {
	// Reject absent input before acquiring provider resources.
	if entry == nil {
		return errors.New("config change entry is nil")
	}
	entry = entry.CloneVT()

	// An owner handing over signs nothing more on the transfer head.
	if err := s.refuseDepartingSigners(ctx, entry); err != nil {
		return err
	}

	// Build the transition the provider writes under the lock.
	apply := func(next *SOState) error {
		// Verify it against the configuration held under the lock.
		config, err := VerifyConfigChange(s.sharedObjectID, next.GetConfig(), entry)
		if err != nil {
			return err
		}
		if err := s.checkCheckpointerHandover(next.GetConfig(), config, entry); err != nil {
			return err
		}
		next.Config = config
		next.pruneControlMessages()

		// Include the caller's associated state changes, which may grant
		// the key epochs to a reader, and refuse a result whose key epochs
		// no longer fit a snapshot.
		if fn == nil {
			return nil
		}
		if err := fn(next); err != nil {
			return err
		}
		if KeyEpochsSize(next.GetKeyEpochs()) > MaxKeyEpochsBytes {
			return errors.Wrap(ErrMaxSizeExceeded, "key epochs")
		}
		return nil
	}

	// Commit the change and its associated state in one provider write.
	if s.syncFuncs.SubmitConfig == nil {
		return s.UpdateSOState(ctx, apply, entry)
	}

	// Or queue it under the lock and wait for the provider's decision
	// after releasing it.
	wait, err := s.submitConfigChange(ctx, entry, apply)
	if err != nil {
		return err
	}
	return wait(ctx)
}

// submitConfigChange queues entry with the state apply derives under the
// state lock, and returns the wait for the provider's decision. The lock is
// released when it returns.
func (s *SOHost) submitConfigChange(ctx context.Context, entry *SOConfigChange, apply func(*SOState) error) (func(context.Context) error, error) {
	// Hold the provider lock through the provider's enqueue.
	lk, err := s.lockFn(ctx, s.sharedObjectID)
	if err != nil {
		return nil, err
	}
	defer lk.Release()

	// Apply the change to an independent state and submit both.
	base := lk.GetSOState()
	next := base.Clone()
	if err := apply(next); err != nil {
		return nil, err
	}
	return s.syncFuncs.SubmitConfig(ctx, s.sharedObjectID, base, next, entry)
}

// retryConfigChange runs change, which reads the config and signs a change of
// it, until no concurrent writer moves the config head between that read and
// the apply. Each retry waits for the host to publish a state other than the
// one held before the failed attempt.
func retryConfigChange[T any](ctx context.Context, host *SOHost, change func() (T, error)) (T, error) {
	// Watch the state so a retry follows the head that invalidated the change.
	var zero T
	states, release, err := host.GetSOStateCtr(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer release()

	// Run the change until it applies or fails for another reason.
	for {
		held := states.GetValue()
		out, err := change()
		if !errors.Is(err, ErrConfigChainHeadMismatch) {
			return out, err
		}
		if _, err := states.WaitValueChange(ctx, held, nil); err != nil {
			return zero, err
		}
	}
}

// AddLocalOperation signs opData as the owner of privKey and adds it to the
// operation set, encoded with the key of the epoch the operation selects. It
// returns the operation's local ID and its position in the peer's chain once
// the state holding it is written. Empty opData writes an acknowledgment. A
// write whose outcome cannot be settled returns ErrStateWriteUnknown: the state
// may hold the operation, so a caller looks for it before adding it again. In a
// local Space, data waits while a removed reader holds the current key.
func (s *SOHost) AddLocalOperation(
	ctx context.Context,
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	privKey crypto.PrivKey,
	opData []byte,
) (string, *SOOperationPosition, error) {
	return s.AddLocalOperationWithReceipt(ctx, le, sfs, privKey, opData, nil)
}

// AddLocalOperationWithReceipt is AddLocalOperation with an optional receipt.
// The signed position is published before WriteSOState can expose it to replay.
func (s *SOHost) AddLocalOperationWithReceipt(
	ctx context.Context,
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	privKey crypto.PrivKey,
	opData []byte,
	receipt *SignedOperationReceipt,
) (string, *SOOperationPosition, error) {
	// Serialize nonce selection and admission under the provider lock. An
	// acknowledgment encrypts nothing, so it waits for no key.
	peerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return "", nil, err
	}
	lock := s.lockToEncrypt
	if len(opData) == 0 {
		lock = func(ctx context.Context) (SOStateLock, error) { return s.lockFn(ctx, s.sharedObjectID) }
	}
	lk, err := lock(ctx)
	if err != nil {
		return "", nil, err
	}
	defer lk.Release()

	// Encode the data for the head of this peer's chain. An acknowledgment
	// has no data to encode.
	next := lk.GetSOState().Clone()
	set, err := s.verifier.OperationSet(next)
	if err != nil {
		return "", nil, err
	}
	link := next.NextOperationLink(set, peerID.String())
	var opDataEnc []byte
	if len(opData) != 0 {
		handle := NewSOStateParticipantHandle(le, sfs, s.sharedObjectID, next, privKey, peerID).WithGrantKeyring(s.keyring)
		xfrm, err := handle.epochTransformer(link.KeyEpoch)
		if err != nil {
			return "", nil, err
		}
		opDataEnc, err = xfrm.EncodeBlock(opData)
		if err != nil {
			return "", nil, err
		}
	}

	// Sign the operation and add it to the next state.
	localID := NewSOOperationLocalID()
	op, err := BuildSOOperation(s.sharedObjectID, privKey, opDataEnc, link, localID)
	if err != nil {
		return "", nil, err
	}

	// A local write is never refused for the byte caps: nothing has ordered
	// it yet, and the World turn pipeline drops a refused write. The caps
	// apply where another replica accepts it.
	if _, err := next.AddAcceptedOperation(s.sharedObjectID, op); err != nil {
		return "", nil, err
	}

	// Place it in the same write when this peer is the sequencer, so the
	// sequencer never takes the lock again for its own operations.
	if _, err := next.sequenceOperations(s.verifier, privKey); err != nil {
		return "", nil, err
	}

	// Publish the immutable identity before any reader can see this operation.
	position := &SOOperationPosition{PeerId: peerID.String(), Nonce: link.Nonce, OpHash: op.Hash()}
	if receipt != nil && !receipt.Publish(position) {
		return "", nil, errors.New("cannot publish signed operation receipt")
	}
	if err := lk.WriteSOState(ctx, next); err != nil {
		return "", nil, err
	}
	return localID, position, nil
}

// newParentFirstForAdded hashes held operations at the author positions linked
// by added operations and returns a parent-first queue over added.
func newParentFirstForAdded(added []admitNode, heldAt map[soAuthorSeq][]*SOOperation, covered *SOOperationSet) *parentFirst {
	heldHash := make(map[string]struct{})
	for _, n := range added {
		for _, link := range links(n.inner) {
			pos := soAuthorSeq{author: link.GetPeerId(), nonce: link.GetNonce()}
			for _, op := range heldAt[pos] {
				heldHash[string(op.Hash())] = struct{}{}
			}
			delete(heldAt, pos)
		}
	}
	return newParentFirst(added, func(link *SOOperationPosition) bool {
		if covered.Covers(link.GetPeerId(), link.GetNonce()) {
			return true
		}
		_, ok := heldHash[string(link.GetOpHash())]
		return ok
	})
}
