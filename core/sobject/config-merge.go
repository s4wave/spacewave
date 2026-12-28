package sobject

import (
	"bytes"
	"context"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// BuildSOConfigMerge builds and signs a MERGE record on head that absorbs
// branch, the records after fork on a concurrent branch, oldest first. The
// signer must be an OWNER of head.
func BuildSOConfigMerge(
	sharedObjectID string,
	head *SharedObjectConfig,
	fork *SOConfigChange,
	branch []*SOConfigChange,
	signerPrivKey crypto.PrivKey,
) (*SOConfigChange, error) {
	// Compute the config the branch yields on head.
	merge := &SOConfigMerge{Fork: fork.CloneVT(), Branch: make([]*SOConfigChange, len(branch))}
	for i, change := range branch {
		merge.Branch[i] = change.CloneVT()
	}
	next, err := mergeConfigBranch(sharedObjectID, head, merge)
	if err != nil {
		return nil, err
	}

	// Link the record to head and sign it.
	entry := newSOConfigChange(sharedObjectID, head, next, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_MERGE)
	entry.Merge = merge
	if err := signSOConfigChange(entry, signerPrivKey); err != nil {
		return nil, err
	}
	return entry, nil
}

// verifyConfigMerge checks that a MERGE record's config is the one its branch
// yields on current, and that only MERGE records carry a branch.
func verifyConfigMerge(sharedObjectID string, current *SharedObjectConfig, entry *SOConfigChange) error {
	// Only a MERGE record carries a branch.
	if entry.GetChangeType() != SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_MERGE {
		if entry.GetMerge().SizeVT() != 0 {
			return errors.New("only a merge record may carry a merge branch")
		}
		return nil
	}

	// Recompute the merged config and require the record to carry it.
	expected, err := mergeConfigBranch(sharedObjectID, current, entry.GetMerge())
	if err != nil {
		return errors.Wrap(err, "merge record")
	}
	if !EqualSOConfigs(entry.GetConfig(), expected) {
		return errors.New("merge record config differs from its merged branch")
	}
	return nil
}

// mergeConfigBranch returns the config merge yields on head. Each branch record
// must follow the one before it, and the first must follow the fork. Records
// decided under group control carry no owner signature and are dropped.
//
// The checkpoints stay with the checkpointer of head unless an absorbed record
// itself moved them from it, as a handover it signed or its removal does. The
// fields alone can move them: one branch raises a dropped writer listed before
// the checkpointer, the other returns that writer to the roster, and together
// they name a checkpointer neither branch had. The owner that signs the merge
// cannot consent for the checkpointer, which would go on signing beside the new
// one (CheckpointerMerge.tla). The merge drops that owner from the roster
// instead, and the checkpointer returns it under its own signature.
func mergeConfigBranch(sharedObjectID string, head *SharedObjectConfig, merge *SOConfigMerge) (*SharedObjectConfig, error) {
	// An owner signs a merge alone, so the head must be under owner control.
	if head.IsGroupControl() {
		return nil, errors.New("merge requires owner control")
	}
	fork := merge.GetFork()
	if fork == nil || len(merge.GetBranch()) == 0 {
		return nil, errors.New("merge requires a fork and a branch")
	}
	parent, err := appliedConfig(fork)
	if err != nil {
		return nil, err
	}

	// Apply the fields each record changed, while its signers still own.
	result, checkpointer := head.CloneVT(), head.Checkpointer()
	for i, change := range merge.GetBranch() {
		if !isPeerConfigChange(change.GetChangeType()) {
			return nil, errors.Errorf("branch[%d]: unsupported merged config change %s", i, change.GetChangeType())
		}
		next, err := VerifyConfigChange(sharedObjectID, parent, change)
		if err != nil {
			return nil, errors.Wrapf(err, "branch[%d]", i)
		}
		if signedByOwners(change, result) {
			// The merge keeps every skip both branches wrote, so a union past
			// the bound fails the merge rather than drop one.
			candidate := applyConfigDelta(result, parent, next)
			if n := len(candidate.GetSkippedOperations()); n > MaxSkippedOperations {
				return nil, errors.Errorf("branch[%d]: merged config skips %d operations, more than %d", i, n, MaxSkippedOperations)
			}
			if candidate.Validate() == nil {
				result = candidate
				if moved := next.Checkpointer(); moved != checkpointer && parent.Checkpointer() == checkpointer {
					checkpointer = moved
				}
			}
		}
		parent = next
	}

	// Keep the checkpoints where the branches left them. A group's voters
	// checkpoint together.
	if result.Checkpointer() != checkpointer && !result.IsGroupControl() && isConfigOwner(result, checkpointer) {
		pinCheckpointer(result, checkpointer)
	}
	return result, nil
}

// signedByOwners reports whether entry carries signatures and every signer is
// an OWNER of cfg. The caller has verified the signatures.
func signedByOwners(entry *SOConfigChange, cfg *SharedObjectConfig) bool {
	sigs := entry.GetSignatures()
	if len(sigs) == 0 {
		return false
	}
	for _, sig := range sigs {
		_, id, err := sig.Signer()
		if err != nil || !isOwnerPeer(cfg, id.String()) {
			return false
		}
	}
	return true
}

// buildPeerMerge builds and signs the MERGE record that absorbs ours, the
// records after fork up to held, into target, the head theirs leads to from
// fork. In a local Space it leaves the checkpoints with the peer the newest
// handover gave them to. The merge record alone cannot tell that peer: a branch
// can hold a handover that target absorbed before and a later one reversed
// (CheckpointerMerge.tla). The owner that merges holds both chains. When the
// rule of mergeConfigBranch would name another checkpointer, it signs roster
// changes at the end of its branch that lead the rule to the right one, so
// every replica verifies the merge as before. It returns nil when localKey may
// not sign them, which leaves the merge to another owner. When no other owner
// can merge, the branches stay apart until a later config change.
func (s *SOHost) buildPeerMerge(
	ctx context.Context,
	held, target *SharedObjectConfig,
	fork *SOConfigChange,
	ours, theirs []*SOConfigChange,
	localKey crypto.PrivKey,
) (*SOConfigChange, error) {
	// Take the merge as the rule makes it when it keeps the checkpointer both
	// heads name.
	merge, err := BuildSOConfigMerge(s.sharedObjectID, target, fork, ours, localKey)
	if err != nil {
		return nil, err
	}
	cur, holder := merge.GetConfig().Checkpointer(), target.Checkpointer()
	if s.syncFuncs.LocalAuthority == nil || held.IsGroupControl() || (held.Checkpointer() == holder && cur == holder) {
		return merge, nil
	}

	// Otherwise find the peer the newest handover named. The rule decides when
	// both branches hold a new one, or when that peer is no longer an owner.
	if held.Checkpointer() != holder {
		if holder, err = s.newestCheckpointer(ctx, held, target, fork, ours, theirs); err != nil {
			return nil, err
		}
	}
	if holder == "" || cur == holder || !isConfigOwner(merge.GetConfig(), holder) {
		return merge, nil
	}
	localPeer, err := peer.IDFromPrivateKey(localKey)
	if err != nil {
		return nil, err
	}
	if !isConfigOwner(held, localPeer.String()) {
		return nil, nil
	}

	// The rule left the checkpoints with cur. Name that peer on the branch, if
	// the branch does not end with it, then the holder. A change the
	// checkpointer before it signs is a handover, which a later merge would take
	// for the newest one, so the local peer never signs one in that place.
	keep := []string{cur, holder}
	if cur == held.Checkpointer() {
		keep = keep[1:]
	}
	branch := slices.Clone(ours)
	for _, id := range keep {
		if held.Checkpointer() == localPeer.String() || !isConfigOwner(held, id) {
			return nil, nil
		}
		next := held.CloneVT()
		pinCheckpointer(next, id)
		entry := newSOConfigChange(s.sharedObjectID, held, next, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_SET_ROSTER)
		if err := signSOConfigChange(entry, localKey); err != nil {
			return nil, err
		}
		if held, err = VerifyConfigChange(s.sharedObjectID, held, entry); err != nil {
			return nil, err
		}
		branch = append(branch, entry)
	}

	// Never sign a merge that still names another checkpointer.
	merge, err = BuildSOConfigMerge(s.sharedObjectID, target, fork, branch, localKey)
	if err != nil || merge.GetConfig().Checkpointer() != holder {
		return nil, err
	}
	return merge, nil
}

// newestCheckpointer returns the checkpointer of held or target, whichever the
// newest handover named. Each handover is signed by the peer the one before it
// named, so of two chains only one can hold a handover the other lacks. It
// returns an empty string when both do, as when an owner removed the
// checkpointer on one of them.
func (s *SOHost) newestCheckpointer(
	ctx context.Context,
	held, target *SharedObjectConfig,
	fork *SOConfigChange,
	ours, theirs []*SOConfigChange,
) (string, error) {
	// Read the records both chains share. A merge on either chain can absorb a
	// record that one of them absorbed before.
	forkHash, err := HashSOConfigChange(fork)
	if err != nil {
		return "", err
	}
	shared, err := s.ReadConfigLineage(ctx, forkHash)
	if err != nil {
		return "", err
	}

	// Look for a handover on each branch that the other chain does not hold.
	oursNew, err := hasNewHandover(fork, ours, shared, theirs)
	if err != nil {
		return "", err
	}
	theirsNew, err := hasNewHandover(fork, theirs, shared, ours)
	if err != nil {
		return "", err
	}
	switch {
	case !oursNew:
		return target.Checkpointer(), nil
	case !theirsNew:
		return held.Checkpointer(), nil
	default:
		return "", nil
	}
}

// hasNewHandover reports whether branch, the records after fork, or a branch it
// absorbed holds a handover of the checkpoints that known does not hold.
func hasNewHandover(fork *SOConfigChange, branch []*SOConfigChange, known ...[]*SOConfigChange) (bool, error) {
	// Index the known records and those they absorbed.
	seen := make(map[string]struct{})
	for _, records := range known {
		for _, change := range slices.Concat(records, AbsorbedConfigChanges(records)) {
			hash, err := HashSOConfigChange(change)
			if err != nil {
				return false, err
			}
			seen[string(hash)] = struct{}{}
		}
	}

	// Look each handover of the branch up.
	for _, change := range configHandovers(fork, branch) {
		hash, err := HashSOConfigChange(change)
		if err != nil {
			return false, err
		}
		if _, ok := seen[string(hash)]; !ok {
			return true, nil
		}
	}
	return false, nil
}

// configHandovers returns the records of branch, which follows fork, that moved
// the checkpoints with consent: those the checkpointer signed and those that
// removed it, including the ones merges in branch absorbed. A move without
// consent is one buildPeerMerge signed to end a branch, not a handover.
func configHandovers(fork *SOConfigChange, branch []*SOConfigChange) []*SOConfigChange {
	// A merge only carries the moves of the branch it absorbed.
	var out []*SOConfigChange
	parent := fork.GetConfig()
	for _, change := range branch {
		next, from := change.GetConfig(), parent.Checkpointer()
		if merge := change.GetMerge(); change.GetChangeType() == SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_MERGE {
			out = append(out, configHandovers(merge.GetFork(), merge.GetBranch())...)
		} else if next.Checkpointer() != from && (signedByPeer(change, from) || !isConfigOwner(next, from)) {
			out = append(out, change)
		}
		parent = next
	}
	return out
}

// signedByPeer reports whether peerID signed entry. The caller has verified the
// signatures.
func signedByPeer(entry *SOConfigChange, peerID string) bool {
	return slices.ContainsFunc(entry.GetSignatures(), func(sig *peer.Signature) bool {
		_, id, err := sig.Signer()
		return err == nil && id.String() == peerID
	})
}

// applyConfigDelta returns target with each field that next changed from
// parent set to its value in next. Participants and removed authors merge by
// peer ID, skipped operations by op hash, and dropped roster peers merge as a
// set. The chain head fields keep target's values. A new SharedObjectConfig
// field must be merged here.
func applyConfigDelta(target, parent, next *SharedObjectConfig) *SharedObjectConfig {
	// Merge the keyed lists by peer ID.
	out := target.CloneVT()
	out.Participants = mergeByKey(
		out.GetParticipants(), parent.GetParticipants(), next.GetParticipants(),
		(*SOParticipantConfig).GetPeerId, (*SOParticipantConfig).EqualVT, (*SOParticipantConfig).CloneVT,
	)
	out.RemovedAuthors = mergeByKey(
		out.GetRemovedAuthors(), parent.GetRemovedAuthors(), next.GetRemovedAuthors(),
		(*SOOperationPosition).GetPeerId, (*SOOperationPosition).EqualVT, (*SOOperationPosition).CloneVT,
	)
	slices.SortFunc(out.RemovedAuthors, func(a, b *SOOperationPosition) int {
		return strings.Compare(a.GetPeerId(), b.GetPeerId())
	})
	out.SkippedOperations = mergeByKey(
		out.GetSkippedOperations(), parent.GetSkippedOperations(), next.GetSkippedOperations(),
		func(s *SOSkippedOperation) string { return string(s.GetPosition().GetOpHash()) },
		(*SOSkippedOperation).EqualVT, (*SOSkippedOperation).CloneVT,
	)
	sortSkippedOperations(out.SkippedOperations)
	out.RosterDroppedPeerIds = mergeByKey(
		out.GetRosterDroppedPeerIds(), parent.GetRosterDroppedPeerIds(), next.GetRosterDroppedPeerIds(),
		func(id string) string { return id }, func(a, b string) bool { return a == b }, func(id string) string { return id },
	)
	slices.Sort(out.RosterDroppedPeerIds)

	// Take each single field the record changed.
	if !parent.GetSequencer().EqualVT(next.GetSequencer()) {
		out.Sequencer = next.GetSequencer().CloneVT()
	}
	if parent.GetControl() != next.GetControl() {
		out.Control = next.GetControl()
	}
	if !parent.GetSealedCheckpoint().EqualVT(next.GetSealedCheckpoint()) {
		out.SealedCheckpoint = next.GetSealedCheckpoint().CloneVT()
	}

	// Take a replaced recovery envelope whole. Its shares open no other, so
	// dropping it would leave the owner with shares that do nothing.
	if !parent.GetQuorumRecovery().EqualVT(next.GetQuorumRecovery()) {
		out.QuorumRecovery = next.GetQuorumRecovery().CloneVT()
	}
	return out
}

// mergeByKey applies the change from parent to next onto target, matching
// items by key: an item next added or changed replaces or joins target's, and
// an item next removed leaves target. Target keeps its order, and new items
// follow.
func mergeByKey[T any](target, parent, next []T, key func(T) string, equal func(T, T) bool, clone func(T) T) []T {
	// Index the parent's items by key.
	before := make(map[string]T, len(parent))
	for _, item := range parent {
		before[key(item)] = item
	}
	after := make(map[string]struct{}, len(next))
	for _, item := range next {
		after[key(item)] = struct{}{}
	}

	// Drop removed items, then add or replace changed ones.
	out := slices.DeleteFunc(slices.Clone(target), func(item T) bool {
		_, held := before[key(item)]
		_, kept := after[key(item)]
		return held && !kept
	})
	outIndex := make(map[string]int, len(out))
	for i, existing := range out {
		outIndex[key(existing)] = i
	}
	for _, item := range next {
		k := key(item)
		if prev, ok := before[k]; ok && equal(prev, item) {
			continue
		}
		if i, ok := outIndex[k]; ok {
			out[i] = clone(item)
		} else {
			outIndex[k] = len(out)
			out = append(out, clone(item))
		}
	}
	return out
}

// AbsorbedFork returns the fork of the merge in entry that absorbs the record
// hashed head, searching merges nested in absorbed branches, or nil when entry
// absorbs no such record.
func AbsorbedFork(head []byte, entry *SOConfigChange) *SOConfigChange {
	merge := entry.GetMerge()
	if entry.GetChangeType() != SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_MERGE || len(head) == 0 {
		return nil
	}
	for _, change := range merge.GetBranch() {
		hash, err := HashSOConfigChange(change)
		if err != nil {
			return nil
		}
		if bytes.Equal(hash, head) {
			return merge.GetFork()
		}
		if fork := AbsorbedFork(head, change); fork != nil {
			return fork
		}
	}
	return nil
}

// AbsorbedConfigChanges returns every record merge records in changes absorb,
// including those of nested merges, so a replica retains the configs that
// operations signed on an absorbed branch reference.
func AbsorbedConfigChanges(changes []*SOConfigChange) []*SOConfigChange {
	var out []*SOConfigChange
	for _, change := range changes {
		branch := change.GetMerge().GetBranch()
		out = append(out, branch...)
		out = append(out, AbsorbedConfigChanges(branch)...)
	}
	return out
}

// ConfigSuffixBase returns the config a suffix of changes starts from, given
// the held config current. A suffix that does not follow current must contain
// a merge that absorbs current's head and starts at that merge's fork. The
// absorbed records link the fork to current's head by hash, so current's head
// authenticates the fork. Verifying the suffix checks those links.
func ConfigSuffixBase(current *SharedObjectConfig, changes []*SOConfigChange) (*SharedObjectConfig, error) {
	// A suffix that follows the held head starts there.
	head := current.GetConfigChainHash()
	if len(changes) == 0 || bytes.Equal(changes[0].GetPreviousHash(), head) {
		return current, nil
	}

	// Otherwise start at the fork of the merge that absorbs the held head.
	for _, change := range changes {
		fork := AbsorbedFork(head, change)
		if fork == nil {
			continue
		}
		forkHash, err := HashSOConfigChange(fork)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(forkHash, changes[0].GetPreviousHash()) {
			return nil, ErrConfigChainHeadMismatch
		}
		return configWithAppliedConfigChainHead(fork.GetConfig(), fork.GetConfigSeqno(), forkHash), nil
	}
	return nil, ErrConfigChainHeadMismatch
}

// MergeWins reports whether the config head (seqno, hash) is chosen over
// (otherSeqno, otherHash) when two branches merge: the higher sequence number
// wins, and a tie goes to the lower hash.
func MergeWins(seqno uint64, hash []byte, otherSeqno uint64, otherHash []byte) bool {
	if seqno != otherSeqno {
		return seqno > otherSeqno
	}
	return bytes.Compare(hash, otherHash) < 0
}
