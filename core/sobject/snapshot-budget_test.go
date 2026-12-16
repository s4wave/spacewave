package sobject

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/encoding/protowire"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// worstCaseState is a valid state with every part of a sync snapshot at its
// limit.
type worstCaseState struct {
	// state holds every part.
	state *SOState
	// keys are the private keys of the participants, owner first.
	keys []crypto.PrivKey
	// peers are the participants. The first three vote.
	peers []peer.Peer
	// nonces and prevs are each author's last nonce and operation hash, by
	// participant index.
	nonces []uint64
	prevs  [][]byte
}

// newWorstCaseState builds a group controlled state with the most participants
// the config and one key epoch hold, a checkpoint with state data, carried
// outcomes and author heads at their limits, operations and the positions that
// place them within their snapshot budgets, and control messages within theirs.
func newWorstCaseState(t *testing.T) *worstCaseState {
	// Create participants for the config and the grants of one key epoch, three
	// of them voters.
	t.Helper()
	count := min(MaxConfigBytes/62, MaxKeyEpochsBytes/300)
	peers := createMockPeers(t, uint64(count))
	keys := mustPrivKeys(t, peers)
	ids := make([]string, len(peers))
	roles := make([]SOParticipantRole, len(peers))
	for i, p := range peers {
		ids[i] = p.GetPeerID().String()
		roles[i] = SOParticipantRole_SOParticipantRole_READER
		if i < 3 {
			roles[i] = SOParticipantRole_SOParticipantRole_WRITER
		}
	}
	roles[0] = SOParticipantRole_SOParticipantRole_OWNER
	owner := keys[0]

	// Appoint the owner as the sequencer, then hand control to the group.
	state, _ := newTestSOState(t, peers, roles...)
	g := newGroupHost(t.Context(), state)
	if _, err := SetSOSequencer(t.Context(), g.host, ids[0], owner); err != nil {
		t.Fatal(err)
	}
	if err := SetSOControl(t.Context(), g.host, SOControl_SO_CONTROL_GROUP, owner); err != nil {
		t.Fatal(err)
	}
	state = g.ctr.GetValue()

	// Grant a second key epoch to as many readers as fit beside the first.
	first := KeyEpochsSize(state.GetKeyEpochs())
	grants := (MaxKeyEpochsBytes-first)/(first/len(peers)) - 16
	_, second, err := RotateTransformKey(owner, mockSharedObjectID, state.GetConfig().GetParticipants()[:grants], 0, state.GetConfig().GetConfigChainSeqno())
	if err != nil {
		t.Fatal(err)
	}
	second.Epoch = 1
	state.SetKeyEpoch(second)

	// Place small operations by two writers until the positions fill their
	// budget.
	nonces, prevs := make([]uint64, 3), make([][]byte, 3)
	writeSmall := func(i int) {
		author := 1 + i%2
		nonces[author]++
		op := buildSizedTestOp(t, state, keys[author], nonces[author], prevs[author], 640)
		if _, err := state.AddAcceptedOperation(mockSharedObjectID, op); err != nil {
			t.Fatal(err)
		}
		prevs[author] = op.Hash()
	}
	for i := range 4 {
		writeSmall(i)
	}
	if _, err := state.SequenceOperations(mockSharedObjectID, owner); err != nil {
		t.Fatal(err)
	}
	perPosition := 0
	for _, record := range state.GetSequence() {
		perPosition += framedSize(record.SizeVT())
	}
	perPosition /= len(state.GetSequence())
	small := (SnapshotSequenceBytes-16384)/(perPosition+12) - len(state.GetSequence())
	for i := range small {
		writeSmall(4 + i)
	}
	if _, err := state.SequenceOperations(mockSharedObjectID, owner); err != nil {
		t.Fatal(err)
	}

	// Fill the rest of the operation budget with large operations by a third
	// writer, leaving room for their framing.
	held := 0
	for _, op := range state.GetOps() {
		held += framedSize(op.SizeVT())
	}
	nonces[0], prevs[0] = fillAuthorPendingBytes(t, state, owner, 0, nil, SnapshotOpsBytes-held-4096)

	// Fill the checkpoint: state data at its limit, carried outcomes at
	// carriedBudget and author heads for the rest of CheckpointMetaBytes.
	state.Checkpoint = buildFullCheckpoint(t, state, keys[0], ids)
	if err := state.Validate(mockSharedObjectID); err != nil {
		t.Fatalf("worst case state before control messages: %v", err)
	}
	return &worstCaseState{state: state, keys: keys, peers: peers, nonces: nonces, prevs: prevs}
}

// buildFullCheckpoint signs a checkpoint, as owner, with state data at
// MaxStateDataBytes, carried outcomes within carriedBudget and author heads
// within CheckpointMetaBytes. The authors are readers, so no held operation
// is covered.
func buildFullCheckpoint(t *testing.T, state *SOState, owner crypto.PrivKey, ids []string) *SOCheckpoint {
	// Name the header and the readers that author nothing held.
	t.Helper()
	readers := slices.Clone(ids[3:])
	slices.Sort(readers)
	configHash, prevHash := state.GetConfig().GetConfigChainHash(), sha256.Sum256([]byte("prev"))
	position := func(id string, nonce uint64) *SOOperationPosition {
		h := sha256.Sum256([]byte(id))
		return &SOOperationPosition{PeerId: id, Nonce: nonce, OpHash: h[:]}
	}
	inner := &SOCheckpointInner{
		SharedObjectId:     mockSharedObjectID,
		Height:             10,
		PrevCheckpointHash: prevHash[:],
		ConfigHash:         configHash,
		StateData:          make([]byte, MaxStateDataBytes),
		ReplayVersion:      SOReplayVersion,
		KeyEpoch:           state.CurrentKeyEpoch().GetEpoch(),
		Outcomes:           &SOCheckpointOutcomes{PrevAuthorsPresence: &SOCheckpointOutcomes_PrevAuthors{PrevAuthors: &SOCheckpointAuthors{}}},
	}

	// Carry entries for readers until they fill carriedBudget.
	carried := 0
	for i, id := range readers {
		entry := &SOCheckpointCarried{PeerId: id, From: position(id, 1), Height: uint64(1 + i%9)}
		for n := range uint64(40) {
			entry.Refused = append(entry.Refused, position(id, 2+n))
		}
		if carried+carriedSize(entry) > carriedBudget {
			break
		}
		carried += carriedSize(entry)
		inner.Outcomes.Carried = append(inner.Outcomes.Carried, entry)
	}

	// List author heads from the readers that carry nothing, until they fill
	// half of CheckpointMetaBytes, and the same again as the previous heads.
	meta := 0
	for _, id := range readers[len(inner.Outcomes.Carried):] {
		head := position(id, 300)
		prev := position(id, 299)
		if meta+framedSize(head.SizeVT())+framedSize(prev.SizeVT()) > CheckpointMetaBytes-4096 {
			break
		}
		meta += framedSize(head.SizeVT()) + framedSize(prev.SizeVT())
		inner.Authors = append(inner.Authors, head)
		inner.Outcomes.GetPrevAuthors().Authors = append(inner.Outcomes.GetPrevAuthors().Authors, prev)
	}
	byCarried := func(a, b *SOCheckpointCarried) int { return strings.Compare(a.GetPeerId(), b.GetPeerId()) }
	byPeer := func(a, b *SOOperationPosition) int { return strings.Compare(a.GetPeerId(), b.GetPeerId()) }
	slices.SortFunc(inner.Outcomes.Carried, byCarried)
	slices.SortFunc(inner.Authors, byPeer)
	slices.SortFunc(inner.Outcomes.GetPrevAuthors().Authors, byPeer)

	// Sign the full checkpoint.
	checkpoint, err := BuildSOCheckpoint(owner, inner)
	if err != nil {
		t.Fatal(err)
	}
	return checkpoint
}

// buildProposal signs, as voter, a proposal in round whose value is a
// checkpoint body of size bytes.
func buildProposal(t *testing.T, state *SOState, voter crypto.PrivKey, round uint32, size int) *SOControlMessage {
	// Hash the value for the decision the state holds open.
	t.Helper()
	value := bytes.Repeat([]byte{byte(round)}, size)
	valueHash, err := ControlValueHash(SODecisionKind_SO_DECISION_KIND_CHECKPOINT, value)
	if err != nil {
		t.Fatal(err)
	}
	height, err := state.controlHeight()
	if err != nil {
		t.Fatal(err)
	}

	// Sign the proposal as the voter.
	msg, err := BuildSOControlMessage(voter, &SOControlMessageInner{
		SharedObjectId: mockSharedObjectID,
		Kind:           SODecisionKind_SO_DECISION_KIND_CHECKPOINT,
		Height:         height,
		ConfigHash:     state.GetConfig().GetConfigChainHash(),
		Round:          round,
		Type:           SOControlMessageType_SO_CONTROL_MESSAGE_TYPE_PROPOSAL,
		ValueHash:      valueHash,
		Value:          value,
	})
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

// buildVote signs, as voter, a prevote in round for height.
func buildVote(t *testing.T, state *SOState, height uint64, voter crypto.PrivKey, round uint32) *SOControlMessage {
	// Sign a vote for the decision the state holds open.
	t.Helper()
	msg, err := BuildSOControlMessage(voter, &SOControlMessageInner{
		SharedObjectId: mockSharedObjectID,
		Height:         height,
		ConfigHash:     state.GetConfig().GetConfigChainHash(),
		Round:          round,
		Type:           SOControlMessageType_SO_CONTROL_MESSAGE_TYPE_PREVOTE,
	})
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

// addControlMessages adds msgs to state in hash order.
func addControlMessages(state *SOState, msgs ...*SOControlMessage) {
	state.ControlMessages = append(state.ControlMessages, msgs...)
	slices.SortFunc(state.ControlMessages, func(a, b *SOControlMessage) int { return bytes.Compare(a.Hash(), b.Hash()) })
}

var (
	sharedWorstCaseOnce sync.Once
	sharedWorstCase     *worstCaseState
)

// cloneWorstCaseState builds the 4,200-participant, two-epoch worst-case base
// state once per process and returns an isolated copy so WorstCase and
// TrimsOverBudget do not repeat 8,000 X25519+Ed25519 grants under -race.
func cloneWorstCaseState(t *testing.T) *worstCaseState {
	t.Helper()
	sharedWorstCaseOnce.Do(func() {
		sharedWorstCase = newWorstCaseState(t)
	})
	prevs := make([][]byte, len(sharedWorstCase.prevs))
	for i, p := range sharedWorstCase.prevs {
		prevs[i] = bytes.Clone(p)
	}
	return &worstCaseState{
		state:  sharedWorstCase.state.CloneVT(),
		keys:   sharedWorstCase.keys,
		peers:  sharedWorstCase.peers,
		nonces: slices.Clone(sharedWorstCase.nonces),
		prevs:  prevs,
	}
}

// TestSnapshotBudgetWorstCase fills every part of a state to its limit at once
// and checks that the state validates, that the peer snapshot keeps all of it,
// and that its encoding fits the frame with the framing and the reserve left.
func TestSnapshotBudgetWorstCase(t *testing.T) {
	// Build the state with every part but the control messages at its limit.
	w := cloneWorstCaseState(t)
	state := w.state

	// Add one proposal at the value limit and votes from each voter.
	height, err := state.controlHeight()
	if err != nil {
		t.Fatal(err)
	}
	addControlMessages(state, buildProposal(t, state, w.keys[0], 1, MaxControlValueBytes-1024))
	for round := uint32(2); round < 40; round++ {
		for _, voter := range w.keys[:3] {
			addControlMessages(state, buildVote(t, state, height, voter, round))
		}
	}
	if err := state.Validate(mockSharedObjectID); err != nil {
		t.Fatalf("worst case state: %v", err)
	}

	// Every part is near its limit, and none is over it.
	var epochs, sequence, ops, control int
	for _, epoch := range state.GetKeyEpochs() {
		epochs += framedSize(epoch.SizeVT())
	}
	for _, record := range state.GetSequence() {
		sequence += framedSize(record.SizeVT())
	}
	for _, op := range state.GetOps() {
		ops += framedSize(op.SizeVT())
	}
	for _, msg := range state.GetControlMessages() {
		control += framedSize(msg.SizeVT())
	}
	for _, part := range []struct {
		name         string
		size, limit  int
		minimumShare int
	}{
		{"config", state.GetConfig().SizeVT(), MaxConfigBytes, 85},
		{"key epochs", epochs, MaxKeyEpochsBytes, 85},
		{"checkpoint", state.GetCheckpoint().SizeVT(), MaxCheckpointBytes, 90},
		{"state data", len(mustCheckpointInner(t, state).GetStateData()), MaxStateDataBytes, 100},
		{"operations", ops, SnapshotOpsBytes, 95},
		{"sequence", sequence, SnapshotSequenceBytes, 85},
		{"control messages", control, SnapshotControlBytes, 90},
	} {
		if part.size > part.limit || part.size*100 < part.limit*part.minimumShare {
			t.Errorf("%s takes %d of %d bytes, want %d%% to 100%%", part.name, part.size, part.limit, part.minimumShare)
		}
	}

	// The peer snapshot trims nothing, and the whole state fits the frame
	// with the framing and the reserve left.
	snap, err := state.PeerSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snap != state {
		t.Fatalf("peer snapshot trimmed a state within every budget: %d ops of %d, %d positions of %d, %d messages of %d",
			len(snap.GetOps()), len(state.GetOps()), len(snap.GetSequence()), len(state.GetSequence()), len(snap.GetControlMessages()), len(state.GetControlMessages()))
	}
	if size := state.SizeVT(); size > MaxSyncStateSize-SnapshotFramingBytes-SnapshotReserveBytes {
		t.Fatalf("worst case state is %d bytes, over %d", size, MaxSyncStateSize-SnapshotFramingBytes-SnapshotReserveBytes)
	}
	if err := snap.Validate(mockSharedObjectID); err != nil {
		t.Fatalf("peer snapshot: %v", err)
	}
}

// TestSnapshotBudgetTrimsOverBudget checks that a state with more operations,
// positions and control messages than their budgets gives a peer snapshot that
// fits them, validates, and keeps what the budgets allow.
func TestSnapshotBudgetTrimsOverBudget(t *testing.T) {
	// Hold more operations, positions and proposals than a snapshot carries.
	// Detach the reader-only checkpoint while appending 400+ test ops so
	// AddAcceptedOperation does not re-decode 2800 checkpoint positions per op,
	// then restore it before sequencing, snapshotting, and validating.
	w := cloneWorstCaseState(t)
	state := w.state
	for i := range 3 {
		addControlMessages(state, buildProposal(t, state, w.keys[i], uint32(1+i), MaxControlValueBytes-1024))
	}
	checkpoint := state.Checkpoint
	state.Checkpoint = nil
	fillAuthorPendingBytes(t, state, w.keys[0], w.nonces[0], w.prevs[0], SnapshotOpsBytes)

	// Place more small operations, so the positions outgrow their budget.
	nonce, prev := w.nonces[1], w.prevs[1]
	for range 400 {
		nonce++
		op := buildSizedTestOp(t, state, w.keys[1], nonce, prev, 640)
		if _, err := state.AddAcceptedOperation(mockSharedObjectID, op); err != nil {
			t.Fatal(err)
		}
		prev = op.Hash()
	}
	state.Checkpoint = checkpoint
	if _, err := state.SequenceOperations(mockSharedObjectID, w.keys[0]); err != nil {
		t.Fatal(err)
	}

	// Trim the state to a peer snapshot and total what it keeps.
	snap, err := state.PeerSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	var ops, sequence, control int
	for _, op := range snap.GetOps() {
		ops += framedSize(op.SizeVT())
	}
	for _, record := range snap.GetSequence() {
		sequence += framedSize(record.SizeVT())
	}
	for _, msg := range snap.GetControlMessages() {
		control += framedSize(msg.SizeVT())
	}

	// The snapshot fits every budget and validates.
	if ops > SnapshotOpsBytes || sequence > SnapshotSequenceBytes || control > SnapshotControlBytes {
		t.Fatalf("snapshot holds %d, %d and %d bytes of operations, positions and messages; budgets %d, %d and %d",
			ops, sequence, control, SnapshotOpsBytes, SnapshotSequenceBytes, SnapshotControlBytes)
	}
	if size := snap.SizeVT(); size > MaxSyncStateSize-SnapshotFramingBytes-SnapshotReserveBytes {
		t.Fatalf("trimmed snapshot is %d bytes, over %d", size, MaxSyncStateSize-SnapshotFramingBytes-SnapshotReserveBytes)
	}
	if err := snap.Validate(mockSharedObjectID); err != nil {
		t.Fatalf("trimmed snapshot: %v", err)
	}

	// The trim kept the newest round's proposal and left the sender's state.
	if len(snap.GetControlMessages()) >= len(state.GetControlMessages()) || len(snap.GetOps()) >= len(state.GetOps()) ||
		len(snap.GetSequence()) >= len(state.GetSequence()) {
		t.Fatalf("snapshot kept %d ops, %d positions, %d messages of %d, %d, %d: nothing trimmed",
			len(snap.GetOps()), len(snap.GetSequence()), len(snap.GetControlMessages()), len(state.GetOps()), len(state.GetSequence()), len(state.GetControlMessages()))
	}
	newest := 0
	for _, msg := range snap.GetControlMessages() {
		inner, err := msg.body()
		if err != nil {
			t.Fatal(err)
		}
		newest = max(newest, int(inner.GetRound()))
	}
	if newest != 3 {
		t.Fatalf("snapshot's newest control round is %d, want 3", newest)
	}
}

// TestSnapshotBudgetRefusesOverLimit checks that the required parts are
// refused over their limits: key epochs over MaxKeyEpochsBytes, a config over
// MaxConfigBytes and state data over MaxStateDataBytes.
func TestSnapshotBudgetRefusesOverLimit(t *testing.T) {
	// Hold a small valid state.
	peers := createMockPeers(t, 3)
	state, _ := newTestSOState(t, peers)

	// Key epochs over the limit are refused.
	over := state.Clone()
	for i := range MaxKeyEpochsBytes/state.KeyEpochs[0].SizeVT() + 1 {
		epoch := state.KeyEpochs[0].CloneVT()
		epoch.Epoch = uint64(i)
		over.KeyEpochs = append(over.KeyEpochs[:0:0], over.KeyEpochs...)
		over.KeyEpochs = append(over.KeyEpochs, epoch)
	}
	if err := over.Validate(mockSharedObjectID); err == nil {
		t.Fatal("validated key epochs over MaxKeyEpochsBytes")
	}

	// A config over the limit and state data over the limit are refused.
	if err := (&SharedObjectConfig{Participants: state.GetConfig().GetParticipants(), ConfigChainHash: make([]byte, MaxConfigBytes)}).Validate(); err == nil {
		t.Fatal("validated a config over MaxConfigBytes")
	}
	if err := (&SOCheckpointInner{SharedObjectId: mockSharedObjectID, ConfigHash: make([]byte, 32), ReplayVersion: SOReplayVersion, StateData: make([]byte, MaxStateDataBytes+1)}).Validate(); err == nil {
		t.Fatal("validated state data over MaxStateDataBytes")
	}
}

// mustCheckpointInner returns the body of the held checkpoint of state.
func mustCheckpointInner(t *testing.T, state *SOState) *SOCheckpointInner {
	t.Helper()
	inner, err := state.GetCheckpointInner()
	if err != nil {
		t.Fatal(err)
	}
	return inner
}

// TestKeyEpochsFit checks that adding an epoch, or growing the held epoch of
// its number, past MaxKeyEpochsBytes is refused, and that replacing an epoch
// is counted once.
func TestKeyEpochsFit(t *testing.T) {
	// Hold one epoch that takes most of the limit.
	held := []*SOKeyEpoch{{Epoch: 1, Grants: []*SOGrant{{InnerData: make([]byte, MaxKeyEpochsBytes-4096)}}}}
	small := &SOKeyEpoch{Epoch: 2, Grants: []*SOGrant{{InnerData: make([]byte, 1024)}}}
	big := &SOKeyEpoch{Epoch: 2, Grants: []*SOGrant{{InnerData: make([]byte, 8192)}}}

	// A small epoch fits beside it, a large one does not, and one replacing it
	// is not added to it.
	if err := KeyEpochsFit(held, small); err != nil {
		t.Fatalf("a small epoch: %v", err)
	}
	if err := KeyEpochsFit(held, big); !errors.Is(err, ErrMaxSizeExceeded) {
		t.Fatalf("a large epoch: got %v, want ErrMaxSizeExceeded", err)
	}
	replacement := &SOKeyEpoch{Epoch: 1, Grants: []*SOGrant{{InnerData: make([]byte, 1024)}}}
	if err := KeyEpochsFit(held, replacement); err != nil {
		t.Fatalf("a replacing epoch: %v", err)
	}
}

// TestMergeKeyEpochsRefusesOverLimit checks that merging an epoch that takes
// the held epochs past MaxKeyEpochsBytes fails with ErrMaxSizeExceeded and
// leaves the state as it was, and that a merge within the limit succeeds.
func TestMergeKeyEpochsRefusesOverLimit(t *testing.T) {
	// Hold a state whose epoch 7 takes nearly all of the limit in a grant for
	// a reader.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	filler := &SOKeyEpoch{Epoch: 7, Grants: []*SOGrant{{PeerId: peers[1].GetPeerID().String(), InnerData: make([]byte, MaxKeyEpochsBytes-KeyEpochsSize(state.GetKeyEpochs())-128)}}}
	state.SetKeyEpoch(filler)
	before := state.Clone()

	// A rotation to epoch 8 does not fit beside it.
	_, epoch, err := RotateTransformKey(keys[0], mockSharedObjectID, state.GetConfig().GetParticipants(), 7, state.GetConfig().GetConfigChainSeqno())
	if err != nil {
		t.Fatal(err)
	}
	if err := state.MergeKeyEpochs(mockSharedObjectID, []*SOKeyEpoch{epoch}); !errors.Is(err, ErrMaxSizeExceeded) {
		t.Fatalf("merge past the limit: got %v, want ErrMaxSizeExceeded", err)
	}
	if !state.EqualVT(before) {
		t.Fatal("a refused merge changed the state")
	}

	// With the filler gone, the same epoch merges.
	state.KeyEpochs = slices.DeleteFunc(state.KeyEpochs, func(e *SOKeyEpoch) bool { return e.GetEpoch() == 7 })
	if err := state.MergeKeyEpochs(mockSharedObjectID, []*SOKeyEpoch{epoch}); err != nil {
		t.Fatalf("merge within the limit: %v", err)
	}
	if state.GetKeyEpoch(epoch.GetEpoch()) == nil {
		t.Fatal("the merged epoch is not held")
	}
}

// TestPeerSnapshotClearsInvitesAndUnknownFields checks that the snapshot
// copy leaves out the invites and the fields this build does not know, which
// nothing bounds, and that the sender's state keeps them.
func TestPeerSnapshotClearsInvitesAndUnknownFields(t *testing.T) {
	// Hold a state with an invite and an unknown field of one megabyte.
	peers := createMockPeers(t, 2)
	state, _ := newTestSOState(t, peers)
	state.Invites = []*SOInvite{{InviteId: "invite"}}
	data, err := state.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}

	// Append a field this build does not know and decode the state with it.
	unknown := protowire.AppendTag(nil, 999, protowire.BytesType)
	unknown = protowire.AppendBytes(unknown, make([]byte, 1<<20))
	held := &SOState{}
	if err := held.UnmarshalVT(append(data, unknown...)); err != nil {
		t.Fatal(err)
	}
	if held.SizeVT() < 1<<20 {
		t.Fatalf("state holds %d bytes, want the unknown field kept", held.SizeVT())
	}

	// The snapshot drops both and the sender keeps them.
	snap, err := held.PeerSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.GetInvites()) != 0 || snap.SizeVT() >= 1<<19 {
		t.Fatalf("snapshot keeps %d invites in %d bytes", len(snap.GetInvites()), snap.SizeVT())
	}
	if len(held.GetInvites()) != 1 || held.SizeVT() < 1<<20 {
		t.Fatal("the snapshot changed the sender's state")
	}
}

// TestSnapshotControlMessagesKeepJustification checks that a trim of the
// control messages keeps the newest round, the prevotes that justify its
// proposal's valid round, the voters' locks and the agreements ahead of the
// messages of obsolete rounds, however large those are.
func TestSnapshotControlMessagesKeepJustification(t *testing.T) {
	// Build the messages that must survive, and obsolete proposals of the
	// middle rounds that would take the whole budget.
	state := &SOState{}
	message := func(inner *SOControlMessageInner) *SOControlMessage {
		data, err := inner.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		return &SOControlMessage{Inner: data}
	}
	value := make([]byte, 1024)
	justifying := message(&SOControlMessageInner{Type: SOControlMessageType_SO_CONTROL_MESSAGE_TYPE_PREVOTE, Round: 1, Height: 1, ValueHash: bytes.Repeat([]byte{1}, 32)})
	newest := message(&SOControlMessageInner{Type: SOControlMessageType_SO_CONTROL_MESSAGE_TYPE_PROPOSAL, Round: 9, ValidRound: 1, Height: 1, Value: value})
	lock := message(&SOControlMessageInner{Type: SOControlMessageType_SO_CONTROL_MESSAGE_TYPE_PRECOMMIT, Round: 2, Height: 1, ValueHash: bytes.Repeat([]byte{2}, 32)})
	agree := message(&SOControlMessageInner{Type: SOControlMessageType_SO_CONTROL_MESSAGE_TYPE_AGREE, PeerId: "voter"})
	keep := []*SOControlMessage{justifying, newest, lock, agree}

	// Leave the room the four do not take.
	room := SnapshotControlBytes
	for _, msg := range keep {
		room -= framedSize(msg.SizeVT())
	}

	// The middle rounds' proposals take the room the four leave.
	obsolete := func(round uint32, size int) *SOControlMessage {
		msg := message(&SOControlMessageInner{Type: SOControlMessageType_SO_CONTROL_MESSAGE_TYPE_PROPOSAL, Round: round, Height: 1, Value: make([]byte, size)})
		if diff := size - msg.SizeVT(); diff != 0 {
			msg = message(&SOControlMessageInner{Type: SOControlMessageType_SO_CONTROL_MESSAGE_TYPE_PROPOSAL, Round: round, Height: 1, Value: make([]byte, size+diff)})
		}
		return msg
	}
	old3, old4 := obsolete(3, room/2+1024), obsolete(4, room/2+1024)
	state.ControlMessages = append(slices.Clone(keep), old3, old4)
	slices.SortFunc(state.ControlMessages, func(a, b *SOControlMessage) int { return bytes.Compare(a.Hash(), b.Hash()) })

	// Trim the messages to the snapshot budget.
	snap, err := state.PeerSnapshot()
	if err != nil {
		t.Fatal(err)
	}

	// The four are kept, and only one obsolete proposal fits beside them.
	held := func(msg *SOControlMessage) bool {
		return slices.ContainsFunc(snap.GetControlMessages(), func(m *SOControlMessage) bool { return m.EqualVT(msg) })
	}
	for name, msg := range map[string]*SOControlMessage{"justifying prevote": justifying, "newest proposal": newest, "lock": lock, "agreement": agree} {
		if !held(msg) {
			t.Errorf("the snapshot dropped the %s", name)
		}
	}
	if held(old3) && held(old4) {
		t.Fatal("the snapshot kept both obsolete proposals, over its budget")
	}
	if len(snap.GetControlMessages()) < 5 {
		t.Fatalf("the snapshot kept %d messages, want the four and one obsolete proposal", len(snap.GetControlMessages()))
	}
	if !slices.IsSortedFunc(snap.GetControlMessages(), func(a, b *SOControlMessage) int { return bytes.Compare(a.Hash(), b.Hash()) }) {
		t.Fatal("the snapshot's control messages are not in hash order")
	}
}

// TestApplyConfigChangeRefusesOversizedKeyEpochs checks that a config change
// whose associated state change pushes the key epochs past MaxKeyEpochsBytes is
// refused, and leaves the held state as it was.
func TestApplyConfigChangeRefusesOversizedKeyEpochs(t *testing.T) {
	// Host a state and sign a config change by its owner.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	host, current := newTestSOHost(t.Context(), state)
	before := (*current).Clone()
	entry, err := BuildSOConfigChange(mockSharedObjectID, state.GetConfig(), state.GetConfig(), SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, keys[0], nil)
	if err != nil {
		t.Fatal(err)
	}

	// A change that grows the key epochs past the limit is refused.
	grow := func(size int) func(*SOState) error {
		return func(next *SOState) error {
			next.SetKeyEpoch(&SOKeyEpoch{Epoch: 9, Grants: []*SOGrant{{InnerData: make([]byte, size)}}})
			return nil
		}
	}
	if err := host.ApplyConfigChange(t.Context(), entry, grow(MaxKeyEpochsBytes)); !errors.Is(err, ErrMaxSizeExceeded) {
		t.Fatalf("oversized epochs: got %v, want ErrMaxSizeExceeded", err)
	}
	if !(*current).EqualVT(before) {
		t.Fatal("a refused config change changed the held state")
	}

	// One within the limit applies.
	if err := host.ApplyConfigChange(t.Context(), entry, grow(1024)); err != nil {
		t.Fatalf("epochs within the limit: %v", err)
	}
}

// TestKeyEpochsFitNil checks that nothing to add leaves the held epochs
// counted, rather than dropping the held epoch numbered zero.
func TestKeyEpochsFitNil(t *testing.T) {
	// Hold epoch zero over the limit.
	held := []*SOKeyEpoch{{Epoch: 0, Grants: []*SOGrant{{InnerData: make([]byte, MaxKeyEpochsBytes)}}}}
	if err := KeyEpochsFit(held, nil); !errors.Is(err, ErrMaxSizeExceeded) {
		t.Fatalf("held epochs over the limit: got %v, want ErrMaxSizeExceeded", err)
	}

	// Epochs within the limit fit.
	if err := KeyEpochsFit([]*SOKeyEpoch{{Epoch: 0}}, nil); err != nil {
		t.Fatal(err)
	}
}
