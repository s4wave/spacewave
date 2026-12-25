package sobject_sync

import (
	"bytes"
	"strings"
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/encoding/protowire"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_stateindex "github.com/s4wave/spacewave/core/sobject/stateindex"
	"github.com/s4wave/spacewave/net/crypto"
)

// TestSnapshotFitsFrameWhenOperationsOutgrowBudget serves a snapshot of a
// state whose operations take far more than one frame, behind a checkpoint
// with state data at its limit. The peer snapshot trims the operations to
// their budget, so the snapshot message fits maxMessageSize, and a state with
// nothing to trim sends the whole of it.
func TestSnapshotFitsFrameWhenOperationsOutgrowBudget(t *testing.T) {
	// Hold four authors with 3.5 MiB of operations each above a checkpoint
	// whose state data is at its limit.
	const soID = "snapshot-budget"
	owner, reader := mustKeyPair(t), mustKeyPair(t)
	writers := []crypto.PrivKey{mustKeyPair(t), mustKeyPair(t), mustKeyPair(t)}
	state := authenticationStateWithWriters(t, soID, owner, reader, writers...)
	checkpoint, err := state.BuildNextCheckpoint(soID, owner, bytes.Repeat([]byte("c"), sobject.MaxStateDataBytes))
	if err != nil {
		t.Fatal(err)
	}
	state.Checkpoint, state.Ops = checkpoint, nil
	for _, author := range append([]crypto.PrivKey{owner}, writers...) {
		for range 7 {
			writeSyncOp(t, soID, state, author, strings.Repeat("x", 512<<10))
		}
	}
	if state.SizeVT() <= maxMessageSize {
		t.Fatalf("state is %d bytes, want more than %d", state.SizeVT(), maxMessageSize)
	}

	// Trim the state as the sender does and prepare its snapshot response.
	snap, err := state.PeerSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	local := newAuthenticationPeer(t, soID, owner, snap)
	request := &SOSyncHistoryRequest{Revision: 1, BaseHash: snap.GetConfig().GetConfigChainHash()}
	response, err := local.prepareResponse(t.Context(), snap, request, true)
	if err != nil {
		t.Fatalf("snapshot of the trimmed state: %v", err)
	}

	// The snapshot frame fits, and the operations kept fit their budget.
	message := &SOSyncMessage{Body: &SOSyncMessage_Snapshot{Snapshot: response.snapshot}}
	if size := message.SizeVT(); size > maxMessageSize {
		t.Fatalf("snapshot message is %d bytes, over %d", size, maxMessageSize)
	}
	if len(snap.GetOps()) == 0 || len(snap.GetOps()) >= len(state.GetOps()) {
		t.Fatalf("snapshot keeps %d of %d operations, want some trimmed and some kept", len(snap.GetOps()), len(state.GetOps()))
	}

	// The untrimmed state does not fit, so the frame check still refuses it.
	if _, err := local.prepareResponse(t.Context(), state, request, true); err == nil {
		t.Fatal("prepared a snapshot of a state over one frame")
	}
}

// TestSnapshotHeldRunsNeverInflateTheFrame serves a snapshot to a receiver
// that holds every other one of many small key epochs. A run that puts a held
// record back takes more bytes than a small record, so omitting the records
// would grow the message; the sender sends the whole state instead.
func TestSnapshotHeldRunsNeverInflateTheFrame(t *testing.T) {
	// Hold more than a hundred thousand tiny epochs, and give the receiver
	// every other one.
	const soID = "snapshot-held-runs"
	owner, reader := mustKeyPair(t), mustKeyPair(t)
	state := authenticationState(t, soID, owner, reader)
	held := &sobject.SOState{Config: &sobject.SharedObjectConfig{ConfigChainSeqno: 1}}
	for i := range 110_000 {
		epoch := &sobject.SOKeyEpoch{Epoch: uint64(i)}
		state.KeyEpochs = append(state.KeyEpochs, epoch)
		if i%2 == 0 {
			held.KeyEpochs = append(held.KeyEpochs, epoch)
		}
	}
	request := &SOSyncHistoryRequest{Revision: 1, BaseHash: state.GetConfig().GetConfigChainHash()}
	index, err := sobject_stateindex.Build(soID, held)
	if err != nil {
		t.Fatal(err)
	}
	offerHeld(index, request)
	if request.Held.SizeVT() == 0 {
		t.Fatal("the receiver offered nothing")
	}

	// The snapshot fits the frame and is no larger than the state it carries.
	local := newAuthenticationPeer(t, soID, owner, state)
	response, err := local.prepareResponse(t.Context(), state, request, true)
	if err != nil {
		t.Fatalf("snapshot with many held runs: %v", err)
	}
	message := &SOSyncMessage{Body: &SOSyncMessage_Snapshot{Snapshot: response.snapshot}}
	if size := message.SizeVT(); size > maxMessageSize || size > state.SizeVT()+1024 {
		t.Fatalf("snapshot message is %d bytes for a %d byte state", size, state.SizeVT())
	}
	if response.snapshot.GetRestore().SizeVT() != 0 {
		t.Fatal("the snapshot omits records whose runs outweigh them")
	}
}

// TestSnapshotWorstCaseMessageFitsFrame fills every part of a state to its
// budget with records of the right size, and checks that the snapshot message
// prepareResponse builds, framing and restore runs included, fits the frame.
func TestSnapshotWorstCaseMessageFitsFrame(t *testing.T) {
	// Fill the config, key epochs, checkpoint, operations, positions and
	// control messages to their limits, with an invite and an unknown field
	// that the snapshot must leave out.
	const soID = "snapshot-worst-case"
	owner, reader := mustKeyPair(t), mustKeyPair(t)
	state := authenticationState(t, soID, owner, reader)
	pad := func(limit int, add func(size int)) {
		for left := limit; left > 4096; left -= 1 << 16 {
			add(min(1<<16, left) - 16)
		}
	}

	// Pad the config with participants and the key epochs with grants.
	for left := sobject.MaxConfigBytes - state.GetConfig().SizeVT() - 4096; left > 0; left -= 64 {
		state.Config.Participants = append(state.Config.Participants, &sobject.SOParticipantConfig{PeerId: strings.Repeat("p", 52), Role: sobject.SOParticipantRole_SOParticipantRole_READER})
	}
	pad(sobject.MaxKeyEpochsBytes, func(size int) {
		state.KeyEpochs = append(state.KeyEpochs, &sobject.SOKeyEpoch{Epoch: uint64(len(state.KeyEpochs)), Grants: []*sobject.SOGrant{{InnerData: make([]byte, size-16)}}})
	})

	// Pad the checkpoint, operations, positions and control messages.
	state.Checkpoint = &sobject.SOCheckpoint{Inner: make([]byte, sobject.MaxCheckpointBytes-1024)}
	pad(sobject.SnapshotOpsBytes, func(size int) {
		inner, err := (&sobject.SOOperationInner{PeerId: "author", Nonce: uint64(len(state.Ops) + 1), OpData: make([]byte, size-96)}).MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		state.Ops = append(state.Ops, &sobject.SOOperation{Inner: inner})
	})
	pad(sobject.SnapshotSequenceBytes, func(size int) {
		state.Sequence = append(state.Sequence, &sobject.SOSequence{Inner: make([]byte, size-16)})
	})
	pad(sobject.SnapshotControlBytes, func(size int) {
		state.ControlMessages = append(state.ControlMessages, &sobject.SOControlMessage{Inner: make([]byte, size-16)})
	})

	// Add an invite the snapshot must leave out.
	state.Invites = []*sobject.SOInvite{{InviteId: strings.Repeat("i", 1<<16)}}

	// Add a field this build does not know, which the snapshot must leave out.
	data, err := state.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	data = protowire.AppendBytes(protowire.AppendTag(data, 999, protowire.BytesType), make([]byte, 1<<16))
	state = &sobject.SOState{}
	if err := state.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}

	// The state is within every budget, so the snapshot keeps all of it.
	if size := state.SizeVT(); size > maxMessageSize+1<<17 {
		t.Fatalf("state is %d bytes, want about the frame", size)
	}
	snap, err := state.PeerSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.GetOps()) != len(state.GetOps()) || len(snap.GetSequence()) != len(state.GetSequence()) || len(snap.GetControlMessages()) != len(state.GetControlMessages()) {
		t.Fatalf("snapshot trimmed a state within every budget")
	}

	// The message with the framing fits the frame.
	local := newAuthenticationPeer(t, soID, owner, snap)
	request := &SOSyncHistoryRequest{Revision: 1, BaseHash: snap.GetConfig().GetConfigChainHash()}
	response, err := local.prepareResponse(t.Context(), snap, request, true)
	if err != nil {
		t.Fatalf("snapshot of the worst case state: %v", err)
	}
	message := &SOSyncMessage{Body: &SOSyncMessage_Snapshot{Snapshot: response.snapshot}}
	if size := message.SizeVT(); size > maxMessageSize-sobject.SnapshotReserveBytes {
		t.Fatalf("snapshot message is %d bytes, over %d with the reserve left", size, maxMessageSize-sobject.SnapshotReserveBytes)
	}
}
