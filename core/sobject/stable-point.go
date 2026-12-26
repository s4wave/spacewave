package sobject

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
)

// AcknowledgmentLag is the number of placed edits a roster member may leave
// unacknowledged before it writes an acknowledgment.
const AcknowledgmentLag = 64

// MinCheckpointOperations is the number of stable operations an owner waits
// for before it signs a checkpoint below them, unless they reach
// CheckpointBytes first.
const MinCheckpointOperations = 32

// CheckpointBytes is the encoded size of the stable operations above the
// checkpoint at which an owner signs a checkpoint below them without waiting
// for MinCheckpointOperations. AddOperation refuses an author's write past
// MaxPeerPendingBytes, so a count alone would refuse every run of operations
// averaging more than MaxPeerPendingBytes / MinCheckpointOperations bytes
// before the checkpoint that clears them could start. A quarter of the cap
// starts it early enough that the writes made while it stores fit beneath
// the cap.
const CheckpointBytes = MaxPeerPendingBytes / 4

// CheckpointDeadline is how long the checkpointer of a Space a person edits
// lets its first stable operation above the checkpoint wait before it
// checkpoints below MinCheckpointOperations, so a quiet Space still stores its
// pages.
const CheckpointDeadline = 2 * time.Second

// RosterDropBytes is the encoded size of the operations above the checkpoint
// at which the checkpointer drops the roster members that lag behind it. It is
// a retention policy, not a transfer limit: a lagging member holds the
// operations above the checkpoint, and every replay applies them, so past
// this size the checkpointer stops waiting for it. It is SnapshotOpsBytes, far
// below TransferOpsBytes, so the acknowledgment it waits for always reaches it
// over sobject_sync.TransferProtocolID. A peer that syncs in one frame gets no
// new operation once the ones both hold fill the frame. The frame counts
// signatures and Size does not, so that can happen below this size.
const RosterDropBytes = SnapshotOpsBytes

// Size returns the encoded size in bytes of the operations the set holds above
// the checkpoint.
func (s *SOOperationSet) Size() int {
	var size int
	for _, inner := range s.ops {
		size += inner.SizeVT()
	}
	return size
}

// checkpointReady reports whether prefix, a stable prefix of the set's order,
// is enough to checkpoint below: MinCheckpointOperations operations, or
// CheckpointBytes encoded bytes. The sum stops at CheckpointBytes, so it
// reads at most MinCheckpointOperations operations.
func (s *SOOperationSet) checkpointReady(prefix [][]byte) bool {
	if len(prefix) >= MinCheckpointOperations {
		return true
	}
	var size int
	for _, h := range prefix {
		size += s.Get(h).SizeVT()
		if size >= CheckpointBytes {
			return true
		}
	}
	return false
}

// StablePoint returns the stable prefix of Order. While the sequence is open
// it is the sequenced prefix: the sequencer places every later operation after
// it. Otherwise it is the longest prefix whose operations every member of
// roster has built on. Each later operation of a roster member descends from
// every stable operation, so replay never places a new operation inside the
// stable prefix and a checkpoint may cover it. An empty roster makes the whole
// order stable. StableCheckpoint.tla models the stable point and the
// checkpointer that adopts a checkpoint over it. Callers must not modify the
// result, which shares the set's order.
//
// Cost: one pass over the order and the links of each operation, with a word
// of bits per 64 latest operations of the roster, after the order the set
// computes once.
func (s *SOOperationSet) StablePoint(roster []string) [][]byte {
	// Stop at the sequenced prefix while the sequence is open.
	placed := s.order()
	order := placed.order
	if s.sequence.open {
		return order[:placed.sequenced:placed.sequenced]
	}
	if len(roster) == 0 {
		return order
	}
	n := s.stableLen(order, roster)
	return order[:n:n]
}

// stableLen returns the length of the longest prefix of order whose operations
// every member of roster has built on: each is an ancestor of, or is, every
// latest placed operation of each member, as builtOn defines them. It walks
// order once from the end, giving each operation the set of latest operations
// that descend from it, as bits: an operation's bits are its own and those of
// every placed operation linking to it, and order places every link before the
// operation that references the link. A member with no placed operation has
// built on nothing.
func (s *SOOperationSet) stableLen(order [][]byte, roster []string) int {
	// Find each member's placed operations and the ones a later one of the
	// same member follows.
	members := make(map[string]struct{}, len(roster))
	for _, peerID := range roster {
		members[peerID] = struct{}{}
	}
	index := make(map[string]int, len(order))
	followed := make(map[string]struct{})
	placedBy := make(map[string]int, len(members))
	for i, h := range order {
		index[string(h)] = i
		inner := s.ops[string(h)]
		if _, ok := members[inner.GetPeerId()]; ok {
			placedBy[inner.GetPeerId()]++
			followed[string(inner.GetPrevOpHash())] = struct{}{}
		}
	}
	if len(placedBy) != len(members) {
		return 0
	}

	// Give each latest operation of a member its own bit.
	bit := make(map[int]int)
	for i, h := range order {
		_, own := members[s.ops[string(h)].GetPeerId()]
		if _, later := followed[string(h)]; own && !later {
			bit[i] = len(bit)
		}
	}
	words := (len(bit) + 63) / 64
	masks := make([]uint64, len(order)*words)

	// Carry each operation's bits to the operations it links to, from the
	// last placed one back.
	for i, o := range slices.Backward(order) {
		mask := masks[i*words : (i+1)*words]
		if b, ok := bit[i]; ok {
			mask[b/64] |= 1 << (b % 64)
		}
		for _, link := range links(s.ops[string(o)]) {
			if s.Covers(link.GetPeerId(), link.GetNonce()) {
				continue
			}
			if j, ok := index[string(link.GetOpHash())]; ok {
				for w, m := range mask {
					masks[j*words+w] |= m
				}
			}
		}
	}

	// The stable prefix ends at the first operation some latest operation
	// does not descend from.
	for i := range order {
		mask := masks[i*words : (i+1)*words]
		for w, m := range mask {
			full := ^uint64(0)
			if w == words-1 && len(bit)%64 != 0 {
				full = 1<<(len(bit)%64) - 1
			}
			if m != full {
				return i
			}
		}
	}
	return len(order)
}

// NeedsAcknowledgment reports whether the writer peerID should write an
// acknowledgment. A sequencer makes operations stable without acknowledgments.
// Otherwise every head must be placed, so the acknowledgment peerID would write
// is placed too. The writer then acknowledges when at least lag placed edits
// are not below its own latest operations, or when it has not built on an
// acknowledgment of checkpointer. That acknowledgment asks every member to
// answer at once. Other acknowledgments ask nothing, so members never answer
// each other's answers.
func (s *SOOperationSet) NeedsAcknowledgment(checkpointer, peerID string, lag int) bool {
	// An acknowledgment referencing an unplaced head would itself wait
	// unplaced.
	if s.sequence.sequencer != "" || len(s.UnplacedHeads()) != 0 {
		return false
	}
	return s.lags(checkpointer, peerID, lag)
}

// NeedsRosterReturn reports whether the writer peerID, which cfg drops from the
// trimming roster, should write an acknowledgment under cfg, so the
// checkpointer returns it (MaintainRoster). It should once for each config that
// drops it, which asked reports it did not do yet, and again when a checkpoint
// covered that operation and an edit it has not built on is above it. So a
// checkpointer that returns nobody draws no acknowledgment while the Space is
// quiet. A sequencer changes nothing here: the checkpointer still comes from
// the roster. A group changes its roster only by decision.
func (s *SOOperationSet) NeedsRosterReturn(cfg *SharedObjectConfig, peerID string, asked bool) bool {
	_, dropped := slices.BinarySearch(cfg.GetRosterDroppedPeerIds(), peerID)
	if !dropped || cfg.IsGroupControl() || len(s.UnplacedHeads()) != 0 || s.WroteUnder(peerID, cfg.GetConfigChainHash()) {
		return false
	}
	return !asked || s.lags(cfg.Checkpointer(), peerID, 1)
}

// WroteUnder reports whether peerID has a placed operation above the checkpoint
// that it wrote under the config with head configHash.
func (s *SOOperationSet) WroteUnder(peerID string, configHash []byte) bool {
	return slices.ContainsFunc(s.Order(), func(h []byte) bool {
		inner := s.ops[string(h)]
		return inner.GetPeerId() == peerID && bytes.Equal(inner.GetConfigHash(), configHash)
	})
}

// lags reports whether peerID has not built on an acknowledgment of
// checkpointer, or on at least lag placed edits.
func (s *SOOperationSet) lags(checkpointer, peerID string, lag int) bool {
	// Answer the checkpointer, or count the placed edits peerID has not
	// built on.
	order := s.Order()
	built := s.builtOn(order, peerID)
	n := 0
	for _, h := range order {
		if _, ok := built[string(h)]; ok {
			continue
		}
		inner := s.ops[string(h)]
		switch {
		case !inner.IsAcknowledgment():
			n++
		case inner.GetPeerId() == checkpointer && peerID != checkpointer:
			return true
		}
	}
	return n >= lag
}

// UnplacedHeads returns the heads that replay has not placed and the
// checkpoint does not cover, in hash order. Each waits for an operation it
// references that this set does not hold.
func (s *SOOperationSet) UnplacedHeads() []*SOOperationPosition {
	// Keep the heads outside the order that the checkpoint does not cover.
	placed := make(map[string]struct{}, len(s.ops))
	for _, h := range s.Order() {
		placed[string(h)] = struct{}{}
	}
	var unplaced []*SOOperationPosition
	for _, head := range s.Heads() {
		if _, ok := placed[string(head.GetOpHash())]; !ok && !s.Covers(head.GetPeerId(), head.GetNonce()) {
			unplaced = append(unplaced, head)
		}
	}
	return unplaced
}

// BuiltOnLatest reports whether peerID has built on author's latest operation:
// a placed operation of peerID descends from it, or author has none above the
// checkpoint and peerID has a placed operation.
func (s *SOOperationSet) BuiltOnLatest(peerID, author string) bool {
	// A peer with no placed operation has built on nothing.
	built := s.builtOn(s.Order(), peerID)
	if len(built) == 0 {
		return false
	}

	// Look for author's latest operation above the checkpoint.
	nonce, head := s.AuthorHead(author)
	if nonce == 0 || s.Covers(author, nonce) {
		return true
	}
	_, ok := built[string(head)]
	return ok
}

// builtOn returns the placed operations every later operation of peerID
// descends from: the intersection, over peerID's placed operations that no
// other placed operation of peerID follows, of each one and its ancestors.
// It is empty when peerID has no placed operation.
func (s *SOOperationSet) builtOn(order [][]byte, peerID string) map[string]struct{} {
	// Find peerID's placed operations and the ones a later one follows.
	var own []string
	followed := make(map[string]struct{})
	for _, h := range order {
		inner := s.ops[string(h)]
		if inner.GetPeerId() == peerID {
			own = append(own, string(h))
			followed[string(inner.GetPrevOpHash())] = struct{}{}
		}
	}

	// Intersect the ancestry of each latest operation.
	var built map[string]struct{}
	for _, key := range own {
		if _, ok := followed[key]; ok {
			continue
		}
		ancestors := s.Ancestors([]byte(key))
		ancestors[key] = struct{}{}
		if built == nil {
			built = ancestors
			continue
		}
		maps.DeleteFunc(built, func(k string, _ struct{}) bool {
			_, ok := ancestors[k]
			return !ok
		})
	}
	if built == nil {
		built = make(map[string]struct{})
	}
	return built
}

// cover returns the author heads of a checkpoint covering the operations in
// covered: each author's highest covered operation, sorted by peer ID.
func (s *SOOperationSet) cover(covered [][]byte) []*SOOperationPosition {
	// Raise each author the checkpoint covers to its highest covered operation.
	heads := maps.Clone(s.authors)
	if heads == nil {
		heads = make(map[string]*SOOperationPosition)
	}
	for _, h := range covered {
		inner := s.ops[string(h)]
		if head, ok := heads[inner.GetPeerId()]; !ok || inner.GetNonce() > head.GetNonce() {
			heads[inner.GetPeerId()] = &SOOperationPosition{
				PeerId: inner.GetPeerId(),
				Nonce:  inner.GetNonce(),
				OpHash: slices.Clone(h),
			}
		}
	}
	return slices.SortedFunc(maps.Values(heads), func(a, b *SOOperationPosition) int {
		return strings.Compare(a.GetPeerId(), b.GetPeerId())
	})
}

// BuildStableCheckpoint signs, as the owner of privKey, the checkpoint after
// the held one that covers prefix, a stable prefix of the held operations.
// stateDataEnc is the state after prefix, encrypted with the key of the
// current key epoch.
func (s *SOState) BuildStableCheckpoint(
	sharedObjectID string,
	privKey crypto.PrivKey,
	prefix [][]byte,
	stateDataEnc []byte,
) (*SOCheckpoint, error) {
	set, err := s.OperationSet(sharedObjectID)
	if err != nil {
		return nil, err
	}
	return s.signStableCheckpoint(sharedObjectID, set, privKey, prefix, stateDataEnc, nil)
}

// signStableCheckpoint signs, as the owner of privKey, the checkpoint
// stableCheckpointInner returns, with outcomes. The outcomes parameter is nil
// when the signer records none.
func (s *SOState) signStableCheckpoint(
	sharedObjectID string,
	set *SOOperationSet,
	privKey crypto.PrivKey,
	prefix [][]byte,
	stateDataEnc []byte,
	outcomes *SOCheckpointOutcomes,
) (*SOCheckpoint, error) {
	inner, err := s.stableCheckpointInner(sharedObjectID, set, prefix, stateDataEnc, outcomes)
	if err != nil {
		return nil, err
	}
	return BuildSOCheckpoint(privKey, inner)
}

// outcomes returns the outcomes of covered operations whose hashes are
// refused, each an operation the set holds, in the order given.
func (s *SOOperationSet) outcomes(refused [][]byte) (*SOCheckpointOutcomes, error) {
	out := &SOCheckpointOutcomes{Refused: make([]*SOOperationPosition, 0, len(refused))}
	for _, h := range refused {
		inner := s.Get(h)
		if inner == nil {
			return nil, errors.New("checkpoint refuses an operation the state does not hold")
		}
		out.Refused = append(out.Refused, &SOOperationPosition{PeerId: inner.GetPeerId(), Nonce: inner.GetNonce(), OpHash: slices.Clone(h)})
	}
	return out, nil
}

// stableCheckpointInner returns the body of the checkpoint after the held one
// that covers prefix, a prefix of set, the verified operations s holds, with
// the state data stateDataEnc. A group decides it unsigned. outcomes, nil when
// the signer records none, gains the held checkpoint's Authors as its
// PrevAuthors, and the outcomes carryOutcomes carries past it.
func (s *SOState) stableCheckpointInner(
	sharedObjectID string,
	set *SOOperationSet,
	prefix [][]byte,
	stateDataEnc []byte,
	outcomes *SOCheckpointOutcomes,
) (*SOCheckpointInner, error) {
	// Cover only held operations.
	for _, h := range prefix {
		if set.Get(h) == nil {
			return nil, errors.New("checkpoint covers an operation the state does not hold")
		}
	}

	// Continue the chain from the held checkpoint.
	prev := s.GetCheckpoint()
	prevInner, err := s.GetCheckpointInner()
	if err != nil {
		return nil, err
	}
	if prevInner == nil {
		return nil, errors.New("state has no checkpoint to follow")
	}

	// Record where the newly covered operations start.
	if outcomes != nil {
		prevAuthors := make([]*SOOperationPosition, len(prevInner.GetAuthors()))
		for i, author := range prevInner.GetAuthors() {
			prevAuthors[i] = author.CloneVT()
		}
		outcomes.PrevAuthorsPresence = &SOCheckpointOutcomes_PrevAuthors{
			PrevAuthors: &SOCheckpointAuthors{Authors: prevAuthors},
		}
	}
	var sequencePresence isSOCheckpointInner_SequencePresence
	if seqHead := sequenceHeadOrNil(set.SequenceHead(prefix)); seqHead != nil {
		sequencePresence = &SOCheckpointInner_Sequence{Sequence: seqHead}
	}
	inner := &SOCheckpointInner{
		SharedObjectId:     sharedObjectID,
		Height:             prevInner.GetHeight() + 1,
		PrevCheckpointHash: prev.Hash(),
		ConfigHash:         s.GetConfig().GetConfigChainHash(),
		StateData:          stateDataEnc,
		ReplayVersion:      SOReplayVersion,
		KeyEpoch:           s.CurrentKeyEpoch().GetEpoch(),
		Authors:            set.cover(prefix),
		SequencePresence:   sequencePresence,
		Outcomes:           outcomes,
	}

	// Carry outcomes past the held checkpoint in the room the rest leaves.
	if outcomes != nil && !CarriedOutcomesOff() {
		outcomes.Carried = carryOutcomes(prevInner, set.Get, prefix, carriedRoom(inner))
	}
	return inner, nil
}

// sequenceHeadOrNil returns head, or nil at height 0, so a checkpoint below
// every position encodes no position.
func sequenceHeadOrNil(head *SOSequenceHead) *SOSequenceHead {
	if head.GetHeight() == 0 {
		return nil
	}
	return head.CloneVT()
}
