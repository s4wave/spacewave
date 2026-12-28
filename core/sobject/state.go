package sobject

import (
	"bytes"
	"cmp"
	"slices"

	"github.com/aperturerobotics/protobuf-go-lite/encoding/protowire"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// operationPeerIDField is the protobuf field number of SOOperationInner.peer_id.
const operationPeerIDField protowire.Number = 1

// operationNonceField is the protobuf field number of SOOperationInner.nonce.
const operationNonceField protowire.Number = 3

// Validate checks the configuration, checkpoint, key epochs, operations
// (including MaxPendingBytes and MaxPeerPendingBytes), sequence positions and
// control messages. It authenticates every signature but does not check that a
// checkpoint or grant signer still holds authority: authority is checked when
// the checkpoint or grant is adopted, so a signer's later departure leaves the
// checkpoint and grants valid.
//
// Invariant: the byte caps bound only what a replica accepts from others.
// State that another replica produced alone, such as a pulled Cloud state or
// an invitation, is checked with Validate. State that holds this replica's own
// unordered writes is checked with ValidateStored, because a local write is
// never refused for the caps: nothing has ordered it yet, and a refused write
// is lost (PendingByteCap.tla NoLostWrite).
func (s *SOState) Validate(sharedObjectID string) error {
	return s.validate(sharedObjectID, nil, true)
}

// ValidateStored checks state that holds this replica's own writes. It
// performs every structural, signature, coverage, count, ordering, and
// control-message check that Validate performs, except it skips the pending
// operation byte caps (MaxPendingBytes and MaxPeerPendingBytes).
//
// Invariant: local writes are not byte capped, so a local state may hold more
// pending bytes than the caps until a checkpoint covers them, including on
// load after a restart. Operations from other replicas reach the state only
// through AddOperation or the peer snapshot merge, which enforce the caps.
func (s *SOState) ValidateStored(sharedObjectID string) error {
	return s.validate(sharedObjectID, nil, false)
}

// validate checks every part of the state, reusing v's verified operation and
// sequence cache when v is non-nil, and enforcing MaxPendingBytes and
// MaxPeerPendingBytes when checkPendingBytes is true.
func (s *SOState) validate(sharedObjectID string, v *SOOperationVerifier, checkPendingBytes bool) error {
	// The configuration must be structurally valid.
	if err := s.GetConfig().Validate(); err != nil {
		return errors.Wrap(err, "invalid config")
	}
	readers := make(map[string]bool, len(s.GetConfig().GetParticipants()))
	for _, participant := range s.GetConfig().GetParticipants() {
		readers[participant.GetPeerId()] = CanReadState(participant.GetRole())
	}

	// A held checkpoint is signed for this object.
	var checkpoint *SOCheckpointInner
	if s.GetCheckpoint().SizeVT() != 0 {
		var err error
		checkpoint, _, err = s.GetCheckpoint().Verify(sharedObjectID)
		if err != nil {
			return errors.Wrap(err, "checkpoint")
		}
	}

	// Key epochs fit their share of a snapshot, ascend, and each grants one key
	// to each distinct reader.
	if KeyEpochsSize(s.GetKeyEpochs()) > MaxKeyEpochsBytes {
		return errors.Wrap(ErrMaxSizeExceeded, "key epochs")
	}
	for i, epoch := range s.GetKeyEpochs() {
		if i > 0 && s.GetKeyEpochs()[i-1].GetEpoch() >= epoch.GetEpoch() {
			return errors.New("key epochs must be strictly sorted by epoch")
		}
		seen := make(map[string]struct{}, len(epoch.GetGrants()))
		for j, grant := range epoch.GetGrants() {
			if err := grant.Validate(); err != nil {
				return errors.Wrapf(err, "key_epochs[%d].grants[%d]", i, j)
			}
			if _, err := grant.Verify(sharedObjectID); err != nil {
				return errors.Wrapf(err, "key_epochs[%d].grants[%d]", i, j)
			}
			peerID := grant.GetPeerId()
			if _, ok := seen[peerID]; ok {
				return errors.Errorf("key_epochs[%d].grants[%d]: duplicate peer id: %s", i, j, peerID)
			}
			seen[peerID] = struct{}{}
			if !readers[peerID] {
				return errors.Errorf("key_epochs[%d]: peer %s has grant but no read access in participants", i, peerID)
			}
		}
	}

	// Operations are signed, above the checkpoint, and sorted by hash.
	if len(s.GetOps()) > MaxOperations {
		return errors.Wrap(ErrMaxCountExceeded, "operations")
	}
	if len(s.GetSequence()) > MaxOperations {
		return errors.Wrap(ErrMaxCountExceeded, "sequence")
	}
	if err := s.validateOpsAndSequence(sharedObjectID, checkpoint, v, checkPendingBytes); err != nil {
		return err
	}

	// Control messages are signed for this object and sorted by hash.
	return s.validateControlMessages(sharedObjectID)
}

// validateOpsAndSequence verifies operations and sequence positions against
// checkpoint, reusing v's cached verifications when v is non-nil, and checking
// MaxPendingBytes and MaxPeerPendingBytes when checkPendingBytes is true.
func (s *SOState) validateOpsAndSequence(sharedObjectID string, checkpoint *SOCheckpointInner, v *SOOperationVerifier, checkPendingBytes bool) error {
	// Lock the verifier across both slices so cached entries stay consistent.
	var verified map[string]verifiedOperation
	var hashes map[*SOOperation]string
	var sequences map[string]verifiedSequence
	if v != nil {
		v.mtx.Lock()
		defer v.mtx.Unlock()
		verified = make(map[string]verifiedOperation, len(s.GetOps()))
		hashes = make(map[*SOOperation]string, len(s.GetOps()))
		sequences = make(map[string]verifiedSequence, len(s.GetSequence()))
	}

	// Check each operation's signature, checkpoint coverage, strict hash order,
	// and (when checkPendingBytes is set) pending byte limits.
	set := NewSOOperationSet(sharedObjectID, checkpoint)
	var totalBytes uint64
	var peerBytes map[string]uint64
	if checkPendingBytes {
		peerBytes = make(map[string]uint64)
	}
	var prev []byte
	for i, op := range s.GetOps() {
		var h []byte
		var inner *SOOperationInner
		var added bool
		if v != nil {
			var key string
			var err error
			key, inner, err = v.verifyLocked(op)
			if err != nil {
				return errors.Wrapf(err, "ops[%d]", i)
			}
			added = set.insert(key, inner)
			if added {
				verified[key] = verifiedOperation{op: op, inner: inner}
				hashes[op] = key
			}
			h = []byte(key)
		} else {
			var err error
			added, err = set.Add(op)
			if err != nil {
				return errors.Wrapf(err, "ops[%d]", i)
			}
			h = op.Hash()
		}
		if !added {
			return errors.Errorf("ops[%d]: duplicate or covered by the checkpoint", i)
		}
		if i > 0 && bytes.Compare(prev, h) >= 0 {
			return errors.New("ops must be strictly sorted by hash")
		}
		if checkPendingBytes {
			if v == nil {
				inner = set.Get(h)
			}
			size := operationByteSize(op)
			totalBytes += size
			if totalBytes > MaxPendingBytes {
				return errors.Wrap(ErrPendingOperationsLimit, "total pending operation bytes")
			}
			author := inner.GetPeerId()
			peerBytes[author] += size
			if peerBytes[author] > MaxPeerPendingBytes {
				return errors.Wrap(ErrPendingOperationsLimit, "author pending operation bytes")
			}
		}
		prev = h
	}

	// Check each sequence position's signature, checkpoint height, and strict order.
	var prevHeight uint64
	prev = nil
	for i, record := range s.GetSequence() {
		var inner *SOSequenceInner
		var h []byte
		if v != nil {
			key, dec, signer, err := v.verifySequenceLocked(record)
			if err != nil {
				return errors.Wrapf(err, "sequence[%d]", i)
			}
			inner = dec
			sequences[key] = verifiedSequence{record: record, inner: dec, signer: signer}
			h = []byte(key)
		} else {
			var err error
			inner, _, err = record.Verify(sharedObjectID)
			if err != nil {
				return errors.Wrapf(err, "sequence[%d]", i)
			}
			h = record.Hash()
		}
		if inner.GetHeight() <= checkpoint.GetSequence().GetHeight() {
			return errors.Errorf("sequence[%d]: covered by the checkpoint", i)
		}
		if i > 0 && (inner.GetHeight() < prevHeight || inner.GetHeight() == prevHeight && bytes.Compare(prev, h) >= 0) {
			return errors.New("sequence must be strictly sorted by height, then by hash")
		}
		prevHeight, prev = inner.GetHeight(), h
	}

	// Commit verified entries to the cache only after the whole state passes.
	if v != nil {
		v.verified = verified
		v.hashes = hashes
		v.sequences = sequences
	}
	return nil
}

// GetCheckpointInner returns the held checkpoint's body, or nil before the
// first checkpoint.
func (s *SOState) GetCheckpointInner() (*SOCheckpointInner, error) {
	if s.GetCheckpoint().SizeVT() == 0 {
		return nil, nil
	}
	return s.GetCheckpoint().UnmarshalInner()
}

// OperationSet returns the held operations as a verified set above the
// held checkpoint. It verifies every operation. A SOOperationVerifier keeps the
// verification across the states of one shared object.
func (s *SOState) OperationSet(sharedObjectID string) (*SOOperationSet, error) {
	return NewSOOperationVerifier(sharedObjectID).OperationSet(s)
}

// CurrentKeyEpoch returns the latest key epoch, or nil before the first.
func (s *SOState) CurrentKeyEpoch() *SOKeyEpoch {
	epochs := s.GetKeyEpochs()
	if len(epochs) == 0 {
		return nil
	}
	return epochs[len(epochs)-1]
}

// FindGrant returns the grant of peerID in the epoch, or nil.
func (e *SOKeyEpoch) FindGrant(peerID string) *SOGrant {
	for _, grant := range e.GetGrants() {
		if grant.GetPeerId() == peerID {
			return grant
		}
	}
	return nil
}

// GetKeyEpoch returns the key epoch with the given number, or nil.
func (s *SOState) GetKeyEpoch(epoch uint64) *SOKeyEpoch {
	i, ok := slices.BinarySearchFunc(s.GetKeyEpochs(), epoch, func(e *SOKeyEpoch, n uint64) int {
		return cmp.Compare(e.GetEpoch(), n)
	})
	if !ok {
		return nil
	}
	return s.GetKeyEpochs()[i]
}

// SetKeyEpoch adds epoch, or replaces the held epoch with its number,
// keeping the epochs sorted.
func (s *SOState) SetKeyEpoch(epoch *SOKeyEpoch) {
	i, ok := slices.BinarySearchFunc(s.KeyEpochs, epoch.GetEpoch(), func(e *SOKeyEpoch, n uint64) int {
		return cmp.Compare(e.GetEpoch(), n)
	})
	if ok {
		s.KeyEpochs[i] = epoch
		return
	}
	s.KeyEpochs = slices.Insert(s.KeyEpochs, i, epoch)
}

// NextOperationLink returns where peerID's next operation goes: one past the
// head of its chain, referencing every other head of the operation DAG, under
// the current config and key epoch. set is the operation set of the state.
func (s *SOState) NextOperationLink(set *SOOperationSet, peerID string) *SOOperationLink {
	// Extend the author's own head.
	nonce, prev := set.AuthorHead(peerID)
	link := &SOOperationLink{
		Nonce:      nonce + 1,
		PrevOpHash: prev,
		ConfigHash: s.GetConfig().GetConfigChainHash(),
		KeyEpoch:   s.CurrentKeyEpoch().GetEpoch(),
	}

	// Reference every other head.
	for _, head := range set.Heads() {
		if !bytes.Equal(head.GetOpHash(), prev) {
			link.Parents = append(link.Parents, head)
		}
	}
	return link
}

// GetOperation returns peerID's held operation with localID, or nil.
func (s *SOState) GetOperation(peerID, localID string) (*SOOperation, error) {
	for _, op := range s.GetOps() {
		inner, err := op.UnmarshalInner()
		if err != nil {
			return nil, err
		}
		if inner.GetPeerId() == peerID && inner.GetLocalId() == localID {
			return op, nil
		}
	}
	return nil, nil
}

// AddOperation verifies op from another replica and adds it to the set,
// refusing it with ErrPendingOperationsLimit when it would raise the pending
// operations above MaxPendingBytes overall or MaxPeerPendingBytes for its
// author, as the Cloud does. It reports false when the state already holds op
// or the checkpoint covers it. A held operation is not verified again: the
// hash identifies its signed body, which was verified when it was added, so a
// peer resending the set costs no signature checks. Authorization is decided
// by replay under the config op references.
func (s *SOState) AddOperation(sharedObjectID string, op *SOOperation) (bool, error) {
	return s.addOperation(sharedObjectID, op, true)
}

// AddAcceptedOperation adds op as AddOperation does without the byte caps.
// It adds this replica's own write, or merges two states this replica already
// accepted. Only MaxOperations still refuses op.
func (s *SOState) AddAcceptedOperation(sharedObjectID string, op *SOOperation) (bool, error) {
	return s.addOperation(sharedObjectID, op, false)
}

// addOperation verifies op and inserts it in hash order. With capped, it
// enforces MaxPendingBytes and MaxPeerPendingBytes. Each call reads every
// held operation's encoded size and author once when capped, and the binary
// search otherwise.
func (s *SOState) addOperation(sharedObjectID string, op *SOOperation, capped bool) (bool, error) {
	// Find op's place in hash order, unless held. Hashing may suspend under
	// GoScript, but slices callbacks do not allow suspension, so search
	// with a plain loop.
	h := op.Hash()
	i, j := 0, len(s.Ops)
	for i < j {
		m := int(uint(i+j) >> 1)
		c := bytes.Compare(s.Ops[m].Hash(), h)
		if c == 0 {
			return false, nil
		}
		if c < 0 {
			i = m + 1
		} else {
			j = m
		}
	}

	// Verify op and skip it when already covered by the checkpoint.
	inner, err := op.Verify(sharedObjectID)
	if err != nil {
		return false, err
	}
	checkpoint, err := s.GetCheckpointInner()
	if err != nil {
		return false, err
	}
	if NewSOOperationSet(sharedObjectID, checkpoint).Covers(inner.GetPeerId(), inner.GetNonce()) {
		return false, nil
	}

	// Enforce the pending count and, for another replica's operation, the
	// byte caps before inserting op.
	if len(s.Ops) >= MaxOperations {
		return false, errors.Wrap(ErrMaxCountExceeded, "operations")
	}
	if capped {
		tally, err := newPendingTally(s.Ops, "")
		if err != nil {
			return false, err
		}
		if err := tally.check(inner.GetPeerId(), operationByteSize(op)); err != nil {
			return false, err
		}
	}
	s.Ops = slices.Insert(s.Ops, i, op)
	return true, nil
}

// pendingTally holds the encoded bytes of a state's pending operations,
// overall and per author, leaving out the operations of one exempt author.
// A merge builds it once and adds each operation it takes, so admitting k
// operations into n held ones reads the held ones once instead of k times.
type pendingTally struct {
	// exempt is the author whose operations count toward neither cap, or "".
	exempt string
	// total is the bytes of every counted author.
	total uint64
	// authors is the bytes of each counted author.
	authors map[string]uint64
}

// newPendingTally sums the encoded sizes of ops, leaving out those of exempt
// when set. It reads each operation's author and size once.
func newPendingTally(ops []*SOOperation, exempt string) (*pendingTally, error) {
	t := &pendingTally{exempt: exempt, authors: make(map[string]uint64)}
	for _, op := range ops {
		peerID, err := operationPeerID(op)
		if err != nil {
			return nil, err
		}
		t.add(string(peerID), operationByteSize(op))
	}
	return t, nil
}

// check refuses with ErrPendingOperationsLimit an operation of size bytes by
// author that would raise the pending operations above MaxPendingBytes
// overall or MaxPeerPendingBytes for author. It never refuses exempt.
func (t *pendingTally) check(author string, size uint64) error {
	// The exempt replica's own writes are not capped.
	if t.exempt != "" && author == t.exempt {
		return nil
	}

	// Enforce the total cap before the per-author cap, matching Cloud.
	if t.total+size > MaxPendingBytes {
		return errors.Wrap(ErrPendingOperationsLimit, "total pending operation bytes")
	}
	if t.authors[author]+size > MaxPeerPendingBytes {
		return errors.Wrap(ErrPendingOperationsLimit, "author pending operation bytes")
	}
	return nil
}

// add counts an operation of size bytes by author, unless author is exempt.
func (t *pendingTally) add(author string, size uint64) {
	if t.exempt != "" && author == t.exempt {
		return
	}
	t.total += size
	t.authors[author] += size
}

// overAuthorCap returns the authors whose counted bytes exceed
// MaxPeerPendingBytes, each mapped to the whole cap as its budget.
func (t *pendingTally) overAuthorCap() map[string]uint64 {
	budget := make(map[string]uint64)
	for author, size := range t.authors {
		if size > MaxPeerPendingBytes {
			budget[author] = MaxPeerPendingBytes
		}
	}
	return budget
}

// PeerSnapshot returns the state a peer sync advertises: s itself when every
// part fits its snapshot budget, otherwise a copy that trims the parts the
// budget (snapshot-budget.go) trims, so the state fits one sync frame. The
// config, key epochs and checkpoint are bounded where they are validated and
// are never trimmed.
//
// The operations keep within each author's MaxPeerPendingBytes and within
// SnapshotOpsBytes in all: each author's longest nonce prefix that fits, and
// every operation, of any author, that links to a dropped one is dropped too.
// A receiver takes no more than that from one author and never takes an
// operation without the operations it links to (mergeSnapshotOps), so the rest
// would only grow the snapshot: an offline writer's unordered operations are
// not byte capped. The sequence keeps its longest prefix within
// SnapshotSequenceBytes, and the control messages the newest rounds that fit
// SnapshotControlBytes. The copy shares every other field and every kept
// record with s. The sender keeps what it drops, and its next snapshot carries
// it once a checkpoint covers the operations or the decision moves on. Each
// call reads every record's size once; only over a budget does it parse and
// hash every operation, order them parent first and copy the state.
func (s *SOState) PeerSnapshot() (*SOState, error) {
	return s.peerSnapshot(SnapshotOpsBytes)
}

// TransferSnapshot is PeerSnapshot for a transfer, which fetches a state in
// pieces: the operations keep within TransferOpsBytes in all instead of
// SnapshotOpsBytes. Every other part keeps its snapshot budget.
func (s *SOState) TransferSnapshot() (*SOState, error) {
	return s.peerSnapshot(TransferOpsBytes)
}

// peerSnapshot is PeerSnapshot with a budget of room bytes for the operations.
func (s *SOState) peerSnapshot(room int) (*SOState, error) {
	// Trim each list to its budget.
	ops, err := s.snapshotOps(room)
	if err != nil {
		return nil, err
	}
	sequence := s.snapshotSequence()
	control, err := s.snapshotControlMessages()
	if err != nil {
		return nil, err
	}
	if len(ops) == len(s.GetOps()) && len(sequence) == len(s.GetSequence()) && len(control) == len(s.GetControlMessages()) &&
		len(s.GetInvites()) == 0 && len(s.unknownFields) == 0 {
		return s, nil
	}

	// Copy the state around the kept records, without the invites, which are
	// local capabilities, and the fields this build does not know, which
	// nothing bounds. The copy shares every other field with s, which is
	// immutable once accepted.
	next := *s
	next.Ops, next.Sequence, next.ControlMessages = ops, sequence, control
	next.Invites, next.unknownFields = nil, nil
	return &next, nil
}

// snapshotOps returns the operations of s a peer snapshot carries, in hash
// order: all of them when no author is above MaxPeerPendingBytes and their
// encoding fits room bytes.
func (s *SOState) snapshotOps(room int) ([]*SOOperation, error) {
	// Find the authors above the per author cap. budget holds each such
	// author's bytes left within the cap, and tracks only those authors.
	tally, err := newPendingTally(s.GetOps(), "")
	if err != nil {
		return nil, err
	}
	budget := tally.overAuthorCap()
	framed := 0
	for _, op := range s.GetOps() {
		framed += framedSize(op.SizeVT())
	}
	if len(budget) == 0 && framed <= room {
		return s.GetOps(), nil
	}

	// Parse every operation's links. A link outside the state is left to the
	// receiver, which holds it, covers it or skips the operation.
	nodes := make([]admitNode, 0, len(s.GetOps()))
	for _, op := range s.GetOps() {
		n, err := newAdmitNode(op)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, n)
	}
	q := newParentFirst(nodes, func(*SOOperationPosition) bool { return true })

	// Keep the operations parent first. A capped author's operations come
	// in nonce order along its chain, and its first operation over its
	// budget empties the budget, so every later one is dropped too; an
	// operation that does not fit the room left is dropped, and so is every
	// operation linking to a dropped one, which is never offered.
	keep := make([]bool, len(nodes))
	kept := 0
	for i, more := q.next(); more; i, more = q.next() {
		author := nodes[i].inner.GetPeerId()
		size := operationByteSize(nodes[i].op)
		left, capped := budget[author]
		if capped && size > left {
			budget[author] = 0
			continue
		}
		fs := framedSize(int(size)) //nolint:gosec
		if fs > room {
			continue
		}
		room -= fs
		if capped {
			budget[author] = left - size
		}
		keep[i] = true
		kept++
		q.take(i)
	}

	// Return the kept operations in hash order.
	ops := make([]*SOOperation, 0, kept)
	for i, op := range s.GetOps() {
		if keep[i] {
			ops = append(ops, op)
		}
	}
	return ops, nil
}

// snapshotSequence returns the longest prefix of the sequence positions of s
// that encodes in at most SnapshotSequenceBytes. Positions chain by height, so
// a prefix keeps the chain a receiver verifies.
func (s *SOState) snapshotSequence() []*SOSequence {
	size := 0
	for i, record := range s.GetSequence() {
		size += framedSize(record.SizeVT())
		if size > SnapshotSequenceBytes {
			return s.GetSequence()[:i:i]
		}
	}
	return s.GetSequence()
}

// snapshotControlMessages returns the control messages of s a peer snapshot
// carries, in hash order: all of them within SnapshotControlBytes, otherwise
// the first that fit in this order, skipping a message that does not:
//
//  1. the newest round's messages, and the prevotes of the round each
//     proposal among them names as its valid round, which justify it,
//  2. the voters' locks, the precommits for a value,
//  3. the agreements to config changes, which stand while the config does,
//  4. every other message, the newest round first.
//
// Within a class the newest round comes first, then hash order, so every peer
// holding the same messages trims them alike.
func (s *SOState) snapshotControlMessages() ([]*SOControlMessage, error) {
	// Keep every message when they fit.
	msgs := s.GetControlMessages()
	total := 0
	for _, msg := range msgs {
		total += framedSize(msg.SizeVT())
	}
	if total <= SnapshotControlBytes {
		return msgs, nil
	}

	// Decode each message and find the newest round and the rounds that
	// justify its proposals.
	inners := make([]*SOControlMessageInner, len(msgs))
	var newest uint32
	for i, msg := range msgs {
		inner, err := msg.body()
		if err != nil {
			return nil, err
		}
		inners[i] = inner
		newest = max(newest, inner.GetRound())
	}
	justifying := make(map[uint32]struct{})
	for _, inner := range inners {
		if inner.GetRound() == newest && inner.GetType() == SOControlMessageType_SO_CONTROL_MESSAGE_TYPE_PROPOSAL && inner.GetValidRound() != 0 {
			justifying[inner.GetValidRound()] = struct{}{}
		}
	}

	// Rank the messages by class, then newest round first, then hash order.
	class := func(inner *SOControlMessageInner) int {
		_, justifies := justifying[inner.GetRound()]
		switch {
		case inner.GetRound() == newest, justifies && inner.GetType() == SOControlMessageType_SO_CONTROL_MESSAGE_TYPE_PREVOTE:
			return 0
		case inner.GetType() == SOControlMessageType_SO_CONTROL_MESSAGE_TYPE_PRECOMMIT && len(inner.GetValueHash()) != 0:
			return 1
		case inner.GetType() == SOControlMessageType_SO_CONTROL_MESSAGE_TYPE_AGREE:
			return 2
		default:
			return 3
		}
	}
	ranked := make([]int, len(msgs))
	for i := range ranked {
		ranked[i] = i
	}
	slices.SortStableFunc(ranked, func(a, b int) int {
		if c := cmp.Compare(class(inners[a]), class(inners[b])); c != 0 {
			return c
		}
		return cmp.Compare(inners[b].GetRound(), inners[a].GetRound())
	})

	// Keep each message that fits the room left, and return them in hash order.
	keep := make([]bool, len(msgs))
	room := SnapshotControlBytes
	kept := 0
	for _, i := range ranked {
		if size := framedSize(msgs[i].SizeVT()); size <= room {
			room -= size
			keep[i] = true
			kept++
		}
	}
	out := make([]*SOControlMessage, 0, kept)
	for i, msg := range msgs {
		if keep[i] {
			out = append(out, msg)
		}
	}
	return out, nil
}

// operationByteSize returns the encoded byte size of op counted against
// MaxPendingBytes and MaxPeerPendingBytes.
func operationByteSize(op *SOOperation) uint64 {
	return uint64(max(op.SizeVT(), 0))
}

// operationPeerID extracts the author peer_id bytes from op's encoded inner
// body without allocating or copying op_data.
func operationPeerID(op *SOOperation) ([]byte, error) {
	peerID, _, err := operationPosition(op)
	return peerID, err
}

// operationPosition extracts the author peer_id bytes and the nonce from op's
// encoded inner body without allocating or copying op_data.
func operationPosition(op *SOOperation) ([]byte, uint64, error) {
	// Walk the top-level protobuf fields of inner to locate peer_id and nonce.
	data := op.GetInner()
	var peerID []byte
	var nonce uint64
	for len(data) > 0 {
		num, typ, tagLen := protowire.ConsumeTag(data)
		if tagLen < 0 {
			return nil, 0, errors.Wrap(protowire.ParseError(tagLen), "parse operation inner tag")
		}
		data = data[tagLen:]
		if num == operationPeerIDField && typ == protowire.BytesType {
			val, valLen := protowire.ConsumeBytes(data)
			if valLen < 0 {
				return nil, 0, errors.Wrap(protowire.ParseError(valLen), "parse operation peer_id")
			}
			peerID = val
			data = data[valLen:]
			continue
		}
		if num == operationNonceField && typ == protowire.VarintType {
			val, valLen := protowire.ConsumeVarint(data)
			if valLen < 0 {
				return nil, 0, errors.Wrap(protowire.ParseError(valLen), "parse operation nonce")
			}
			nonce = val
			data = data[valLen:]
			continue
		}
		valLen := protowire.ConsumeFieldValue(num, typ, data)
		if valLen < 0 {
			return nil, 0, errors.Wrap(protowire.ParseError(valLen), "parse operation inner field")
		}
		data = data[valLen:]
	}
	return peerID, nonce, nil
}

// AddSequence verifies a sequence position and adds it. It reports false when
// the state holds it, the checkpoint covers it, or it is above the
// sequencer's start and the sequencer did not sign it. Whether it extends the
// sequence is decided when the sequence is resolved.
func (s *SOState) AddSequence(sharedObjectID string, record *SOSequence) (bool, error) {
	// Admit a position above the checkpoint that the start path or the
	// sequencer can account for.
	inner, signer, err := record.Verify(sharedObjectID)
	if err != nil {
		return false, err
	}
	checkpoint, err := s.GetCheckpointInner()
	if err != nil {
		return false, err
	}
	sequencer := s.GetConfig().GetSequencer()
	if inner.GetHeight() <= checkpoint.GetSequence().GetHeight() ||
		inner.GetHeight() > sequencer.GetStart().GetHeight() && signer != sequencer.GetPeerId() {
		return false, nil
	}

	// Insert the position in height, then hash order unless held. Hashing
	// may suspend under GoScript, so search with a plain loop.
	h := record.Hash()
	i := 0
	for ; i < len(s.Sequence); i++ {
		held, err := s.Sequence[i].UnmarshalHeight()
		if err != nil {
			return false, err
		}
		if held > inner.GetHeight() {
			break
		}
		if held < inner.GetHeight() {
			continue
		}
		c := bytes.Compare(s.Sequence[i].Hash(), h)
		if c == 0 {
			return false, nil
		}
		if c > 0 {
			break
		}
	}
	if len(s.Sequence) >= MaxOperations {
		return false, errors.Wrap(ErrMaxCountExceeded, "sequence")
	}
	s.Sequence = slices.Insert(s.Sequence, i, record)
	return true, nil
}

// NeedsSequencing reports whether peerID, as the appointed sequencer, has an
// operation to place: SequenceOperations with its key would sign a position.
// The verifier builds the operation set.
func (s *SOState) NeedsSequencing(verifier *SOOperationVerifier, peerID string) (bool, error) {
	set, placed, err := s.unsequenced(verifier, peerID)
	if err != nil || set == nil {
		return false, err
	}
	return placed.sequenced < len(placed.order), nil
}

// SequenceOperations signs, as the sequencer of privKey, a position for each
// placed operation after the sequence. It signs nothing unless privKey is the
// config's sequencer, every resolved position up to the sequencer's start is
// placed, and the sequencer has signed nothing above them, so it extends the
// one sequence every member resolves and never forks it. It returns the new
// positions.
func (s *SOState) SequenceOperations(sharedObjectID string, privKey crypto.PrivKey) ([]*SOSequence, error) {
	return s.sequenceOperations(NewSOOperationVerifier(sharedObjectID), privKey)
}

// sequenceOperations is SequenceOperations with the operation set built by
// verifier.
func (s *SOState) sequenceOperations(verifier *SOOperationVerifier, privKey crypto.PrivKey) ([]*SOSequence, error) {
	// Find the order the sequencer may extend.
	peerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return nil, err
	}
	set, placed, err := s.unsequenced(verifier, peerID.String())
	if err != nil || set == nil {
		return nil, err
	}

	// Place the rest of the order after the tail.
	var added []*SOSequence
	prev := placed.tail
	for _, h := range placed.order[placed.sequenced:] {
		inner := set.Get(h)
		op := &SOOperationPosition{PeerId: inner.GetPeerId(), Nonce: inner.GetNonce(), OpHash: h}
		record, err := BuildSOSequence(verifier.sharedObjectID, privKey, prev, op)
		if err != nil {
			return nil, err
		}
		if _, err := s.AddSequence(verifier.sharedObjectID, record); err != nil {
			return nil, err
		}
		added = append(added, record)
		prev = &SOSequenceHead{Height: prev.GetHeight() + 1, Hash: record.Hash()}
	}
	return added, nil
}

// unsequenced returns the operation set and its order when peerID is the
// appointed sequencer and may extend the sequence: every resolved position up
// to the sequencer's start is placed, and peerID signed nothing above them. It
// returns a nil set otherwise.
func (s *SOState) unsequenced(verifier *SOOperationVerifier, peerID string) (*SOOperationSet, soOrder, error) {
	// Only the appointed sequencer extends a fully placed sequence.
	sequencer := s.GetConfig().GetSequencer()
	if sequencer.GetPeerId() != peerID {
		return nil, soOrder{}, nil
	}
	set, err := verifier.OperationSet(s)
	if err != nil {
		return nil, soOrder{}, err
	}
	placed := set.order()
	if !placed.complete || placed.tail.GetHeight() < sequencer.GetStart().GetHeight() {
		return nil, soOrder{}, nil
	}

	// A position peerID already signed above the tail would fork the
	// sequence.
	for _, record := range s.GetSequence() {
		inner, signer, err := verifier.verifySequence(record)
		if err == nil && signer == peerID && inner.GetHeight() > placed.tail.GetHeight() {
			return nil, soOrder{}, nil
		}
	}
	return set, placed, nil
}

// UnmarshalHeight decodes the position's height.
func (q *SOSequence) UnmarshalHeight() (uint64, error) {
	inner := &SOSequenceInner{}
	if err := inner.UnmarshalVT(q.GetInner()); err != nil {
		return 0, errors.Wrap(err, "unmarshal sequence inner")
	}
	return inner.GetHeight(), nil
}

// ErrCheckpointSplit is returned when a checkpoint and the held one belong to
// two histories, which two owners signed while apart. Adopting either would
// drop operations only the other covers, so both replicas keep what they hold.
var ErrCheckpointSplit = errors.New("checkpoint conflicts with the held checkpoint")

// checkpointCovers reports whether later covers everything earlier does. The
// covered heads only grow along one history, so a checkpoint that does not
// cover an earlier one is not its descendant, also when the checkpoints
// between them are unknown.
func checkpointCovers(later, earlier *SOCheckpointInner) bool {
	// Compare the sequence heads.
	was, is := earlier.GetSequence(), later.GetSequence()
	if is.GetHeight() < was.GetHeight() || is.GetHeight() == was.GetHeight() && !bytes.Equal(is.GetHash(), was.GetHash()) {
		return false
	}

	// Compare each author's last covered operation.
	heads := make(map[string]*SOOperationPosition, len(later.GetAuthors()))
	for _, head := range later.GetAuthors() {
		heads[head.GetPeerId()] = head
	}
	for _, was := range earlier.GetAuthors() {
		is := heads[was.GetPeerId()]
		if is.GetNonce() < was.GetNonce() || is.GetNonce() == was.GetNonce() && !bytes.Equal(is.GetOpHash(), was.GetOpHash()) {
			return false
		}
	}
	return true
}

// AdoptCheckpoint replaces the held checkpoint with next when an owner under
// the held config signed it and it descends from the held checkpoint. The held
// checkpoint, or an ancestor of it, is ignored without an authority check: a
// lagging peer's state imports cleanly even after its signer left. A
// checkpoint of another history returns ErrCheckpointSplit and changes
// nothing. The operations next covers leave the set.
func (s *SOState) AdoptCheckpoint(sharedObjectID string, next *SOCheckpoint) error {
	return s.adoptCheckpoint(NewSOOperationVerifier(sharedObjectID), next)
}

// adoptCheckpoint is AdoptCheckpoint, rebuilding the operations above next
// through v.
func (s *SOState) adoptCheckpoint(v *SOOperationVerifier, next *SOCheckpoint) error {
	// Keep the held checkpoint unless next is its successor. Only neighbors
	// link by hash. Across a skipped height the covered operations tell.
	inner, _, err := next.Verify(v.sharedObjectID)
	if err != nil {
		return err
	}
	if held := s.GetCheckpoint(); held.SizeVT() != 0 {
		heldInner, err := held.UnmarshalInner()
		if err != nil {
			return err
		}
		switch {
		case inner.GetHeight() < heldInner.GetHeight():
			if !checkpointCovers(heldInner, inner) {
				return errors.Wrapf(ErrCheckpointSplit, "height %d below %d", inner.GetHeight(), heldInner.GetHeight())
			}
			return nil
		case inner.GetHeight() == heldInner.GetHeight():
			if !bytes.Equal(held.Hash(), next.Hash()) {
				return ErrCheckpointSplit
			}
			// Take the signatures of a remaining owner when the held signer left.
			if _, err := held.ValidateAuthority(v.sharedObjectID, s.GetConfig()); err != nil {
				if _, err := next.ValidateAuthority(v.sharedObjectID, s.GetConfig()); err == nil {
					s.Checkpoint = next.CloneVT()
				}
			}
			return nil
		case inner.GetHeight() == heldInner.GetHeight()+1 && !bytes.Equal(inner.GetPrevCheckpointHash(), held.Hash()):
			return errors.Wrap(ErrCheckpointSplit, "checkpoint does not follow the held checkpoint")
		case !checkpointCovers(inner, heldInner):
			return errors.Wrapf(ErrCheckpointSplit, "height %d above %d", inner.GetHeight(), heldInner.GetHeight())
		}
	}

	// The held config authorizes the new checkpoint.
	if _, err := next.ValidateAuthority(v.sharedObjectID, s.GetConfig()); err != nil {
		return err
	}

	// Drop the operations the new checkpoint covers.
	s.Checkpoint = next.CloneVT()
	s.Ops = v.keep(NewSOOperationSet(v.sharedObjectID, inner), s.Ops)

	// Drop the positions the new checkpoint covers, and the ones the
	// sequencer can no longer account for.
	sequencer := s.GetConfig().GetSequencer()
	keptSeq := s.Sequence[:0]
	for _, record := range s.Sequence {
		seqInner, signer, err := v.verifySequence(record)
		if err != nil || seqInner.GetHeight() <= inner.GetSequence().GetHeight() {
			continue
		}
		if seqInner.GetHeight() > sequencer.GetStart().GetHeight() && signer != sequencer.GetPeerId() {
			continue
		}
		keptSeq = append(keptSeq, record)
	}
	clear(s.Sequence[len(keptSeq):])
	s.Sequence = keptSeq

	// Close the decision of this checkpoint.
	s.pruneControlMessages()
	return nil
}

// MergeKeyEpochs drops the held grants of peers that can no longer read, then
// adds the grants in epochs that the state lacks, checking each against the
// held config. It fails on a grant whose signature is not authentic, and
// ignores an authentic grant the held config does not authorize: a held grant
// is kept unless its signer has left and epochs carries a replacement, so a
// peer still sends grants whose signer or recipient a removal has dropped.
// Epochs with one number must carry one key. The cloud server admits one epoch
// for each number. In a local Space one owner issues the epochs of a config
// (checkKeyIssuer), but owners who changed the config apart can still pick one
// number, so the host compares the keys before a merge
// (SOHost.checkIncomingEpochs).
func (s *SOState) MergeKeyEpochs(sharedObjectID string, epochs []*SOKeyEpoch) error {
	// Work on a copy of the held epochs, so a merge that does not fit leaves
	// the state as it was.
	cfg := s.GetConfig()
	readers := make(map[string]struct{}, len(cfg.GetParticipants()))
	for _, p := range cfg.GetParticipants() {
		if CanReadState(p.GetRole()) {
			readers[p.GetPeerId()] = struct{}{}
		}
	}
	removed := func(grant *SOGrant) bool {
		_, ok := readers[grant.GetPeerId()]
		return !ok
	}
	work := &SOState{KeyEpochs: slices.Clone(s.GetKeyEpochs())}

	// Drop the grants of removed readers from a copy of each epoch that held
	// one.
	for i, epoch := range work.KeyEpochs {
		if slices.ContainsFunc(epoch.GetGrants(), removed) {
			epoch = epoch.CloneVT()
			epoch.Grants = slices.DeleteFunc(epoch.Grants, removed)
			work.KeyEpochs[i] = epoch
		}
	}

	// Merge each incoming epoch into the held one.
	for _, epoch := range epochs {
		// Start from the held epoch, or a new one.
		merged := work.GetKeyEpoch(epoch.GetEpoch()).CloneVT()
		if merged == nil {
			merged = &SOKeyEpoch{Epoch: epoch.GetEpoch(), ConfigChainSeqno: epoch.GetConfigChainSeqno()}
		}

		// Add or replace each authorized grant.
		changed := false
		grantIndex := make(map[string]int, len(merged.GetGrants()))
		for i, g := range merged.GetGrants() {
			grantIndex[g.GetPeerId()] = i
		}
		for _, grant := range epoch.GetGrants() {
			if removed(grant) {
				continue
			}
			i, exists := grantIndex[grant.GetPeerId()]
			if exists && merged.GetGrants()[i].ValidateSignature(sharedObjectID, cfg) == nil {
				continue
			}
			signer, err := grant.Verify(sharedObjectID)
			if err != nil {
				return errors.Wrapf(err, "key epoch %d grant", epoch.GetEpoch())
			}
			if grant.validateSigner(signer, cfg) != nil {
				continue
			}
			if exists {
				merged.Grants[i] = grant.CloneVT()
			} else {
				grantIndex[grant.GetPeerId()] = len(merged.Grants)
				merged.Grants = append(merged.Grants, grant.CloneVT())
			}
			changed = true
		}
		if changed {
			work.SetKeyEpoch(merged)
		}
	}

	// Refuse epochs that outgrow their share of a snapshot, then keep them.
	if KeyEpochsSize(work.KeyEpochs) > MaxKeyEpochsBytes {
		return errors.Wrap(ErrMaxSizeExceeded, "key epochs")
	}
	s.KeyEpochs = work.KeyEpochs
	return nil
}

// ValidateAuthority checks that the checkpoint and every grant were signed
// with authority under the held config. Validate checks only that the
// signatures are authentic.
func (s *SOState) ValidateAuthority(sharedObjectID string) error {
	cfg := s.GetConfig()
	if checkpoint := s.GetCheckpoint(); checkpoint.SizeVT() != 0 {
		if _, err := checkpoint.ValidateAuthority(sharedObjectID, cfg); err != nil {
			return err
		}
	}
	for _, epoch := range s.GetKeyEpochs() {
		for _, grant := range epoch.GetGrants() {
			if err := grant.ValidateSignature(sharedObjectID, cfg); err != nil {
				return errors.Wrapf(err, "key epoch %d grant", epoch.GetEpoch())
			}
		}
	}
	return nil
}
