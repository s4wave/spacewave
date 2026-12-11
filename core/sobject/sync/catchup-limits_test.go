package sobject_sync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/sobject"
	sobject_stateindex "github.com/s4wave/spacewave/core/sobject/stateindex"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// TestCatchupBudgetsRejectWithoutMutation sends excessive history over an
// authenticated stream and checks that neither a prefix nor its head is adopted.
func TestCatchupBudgetsRejectWithoutMutation(t *testing.T) {
	for _, test := range []struct {
		// name identifies the independently enforced protocol budget.
		name string
		// count is the number of untrusted linked entries sent.
		count int
		// padding enlarges each entry without changing cursor continuity.
		padding int
		// perPage chooses a page size, including an intentionally excessive one.
		perPage int
		// oversizedFrame sends only an excessive length prefix, with no payload allocation.
		oversizedFrame bool
	}{
		{name: "page entries", count: maxHistoryPageEntries + 1, perPage: maxHistoryPageEntries + 1},
		{name: "suffix entries", count: sobject.MaxConfigSuffixEntries + 1, perPage: maxHistoryPageEntries},
		{name: "suffix bytes", count: 33, padding: 256 * 1024, perPage: 3},
		{name: "snapshot frame", oversizedFrame: true},
	} {
		t.Run(test.name, func(t *testing.T) {

			// Create ctx and cancel with context.WithTimeout.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			const soID = "catchup-budget"
			owner, reader := mustKeyPair(t), mustKeyPair(t)
			initial := authenticationState(t, soID, owner, reader)
			local := newAuthenticationPeer(t, soID, owner, initial)
			remote := newAuthenticationPeer(t, soID, reader, initial)
			left, right := net.Pipe()

			// Register the pipe cleanup.
			t.Cleanup(func() { left.Close(); right.Close() })
			done := make(chan error, 1)
			go func() { done <- local.runStream(ctx, gateLogger(), left, SyncProtocolID, "transport-a", "transport-b") }()
			if _, err := remote.authenticate(ctx, stream_packet.NewSession(right, 64*1024), "transport-b", "transport-a"); err != nil {
				t.Fatal(err)
			}
			session := stream_packet.NewSession(right, maxMessageSize)
			head := &SOSyncMessage{}
			if err := session.RecvMsg(head); err != nil {
				t.Fatal(err)
			}
			if err := session.SendMsg(syncAcknowledgment(head.GetHead().GetRevision())); err != nil {
				t.Fatal(err)
			}

			// Bytes beyond the frame cap must be rejected before a body is read.
			if test.oversizedFrame {
				var prefix [4]byte
				binary.LittleEndian.PutUint32(prefix[:], maxMessageSize+1)
				if _, err := right.Write(prefix[:]); err != nil {
					t.Fatal(err)
				}
			} else {
				// Entries are linked but untrusted. Budget
				// rejection precedes signature work.
				cursor := initial.Config.ConfigChainHash
				changes := make([]*sobject.SOConfigChange, 0, test.count)
				for i := range test.count {
					change := &sobject.SOConfigChange{
						ConfigSeqno: uint64(i + 1), PreviousHash: cursor,
						Config: &sobject.SharedObjectConfig{ConfigChainHash: bytes.Repeat([]byte{1}, test.padding)},
					}
					var err error
					cursor, err = sobject.HashSOConfigChange(change)
					if err != nil {
						t.Fatal(err)
					}
					changes = append(changes, change)
				}
				if err := session.SendMsg(&SOSyncMessage{Body: &SOSyncMessage_Head{Head: &SOSyncHead{
					Revision: 1, ConfigHash: cursor, ConfigSeqno: uint64(test.count), StateHash: bytes.Repeat([]byte{1}, 32),
				}}}); err != nil {
					t.Fatal(err)
				}
				request := &SOSyncMessage{}
				if err := session.RecvMsg(request); err != nil {
					t.Fatal(err)
				}

				// The last page crosses exactly the selected budget and must terminate catch-up.
				cursor = initial.Config.ConfigChainHash
				for len(changes) != 0 {
					count := min(test.perPage, len(changes))
					page := &SOSyncHistoryPage{Revision: 1, Cursor: cursor, Changes: changes[:count]}
					if err := session.SendMsg(&SOSyncMessage{Body: &SOSyncMessage_HistoryPage{HistoryPage: page}}); err != nil {
						t.Fatal(err)
					}
					var err error
					cursor, err = sobject.HashSOConfigChange(changes[count-1])
					if err != nil {
						t.Fatal(err)
					}
					changes = changes[count:]
				}
				response := &SOSyncMessage{}
				if err := session.RecvMsg(response); err != nil || response.GetRecoveryRequired() == nil {
					t.Fatalf("budget recovery response = %v: %v", response, err)
				}
			}
			select {
			case err := <-done:
				if !errors.Is(err, sobject.ErrConfigHistoryUnavailable) {
					t.Fatalf("budget result = %v", err)
				}
			case <-ctx.Done():
				t.Fatal("budget rejection did not stop the stream")
			}
			got, err := local.soHost.GetHostState(ctx)
			if err != nil || !got.EqualVT(initial) {
				t.Fatalf("budget failure changed held state: %v", err)
			}
		})
	}
}

// TestCatchupRecoveryFencesTrailingSnapshot rejects further imports while its recovery response is blocked.
func TestCatchupRecoveryFencesTrailingSnapshot(t *testing.T) {

	// Create ctx and cancel with context.WithTimeout.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	const soID = "catchup-terminal-snapshot"
	owner, reader := mustKeyPair(t), mustKeyPair(t)

	// Build initial with authenticationState.
	initial := authenticationState(t, soID, owner, reader)
	local := newAuthenticationPeer(t, soID, owner, initial)
	remote := newAuthenticationPeer(t, soID, reader, initial)
	left, right := net.Pipe()
	observed := &authenticationStream{Conn: left, messages: make(chan *SOSyncMessage, 32)}

	// Perform the action.
	var streamErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		streamErr = local.runStream(ctx, gateLogger(), observed, SyncProtocolID, "transport-a", "transport-b")
	}()
	t.Cleanup(func() {
		cancel()
		left.Close()
		right.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("catch-up workers survived cancellation")
		}
	})

	// Abort on the error.
	if _, err := remote.authenticate(ctx, stream_packet.NewSession(right, 64*1024), "transport-b", "transport-a"); err != nil {
		t.Fatal(err)
	}
	session := stream_packet.NewSession(right, maxMessageSize)
	head := &SOSyncMessage{}
	if err := session.RecvMsg(head); err != nil {
		t.Fatal(err)
	}
	if err := session.SendMsg(syncAcknowledgment(head.GetHead().GetRevision())); err != nil {
		t.Fatal(err)
	}

	// The advertised newer checkpoint is admissible, so only the terminal stream decision can fence it.
	candidate := initial.CloneVT()
	advanceSnapshotCheckpoint(t, soID, candidate, owner)
	data, err := candidate.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)

	// Check the condition before continuing.
	if err := session.SendMsg(&SOSyncMessage{Body: &SOSyncMessage_Head{Head: &SOSyncHead{
		Revision: 1, ConfigHash: candidate.Config.ConfigChainHash, ConfigSeqno: candidate.Config.ConfigChainSeqno,
		StateHash: digest[:],
	}}}); err != nil {
		t.Fatal(err)
	}
	request := &SOSyncMessage{}
	if err := session.RecvMsg(request); err != nil || request.GetHistoryRequest() == nil {
		t.Fatalf("newer checkpoint was not requested: %v", err)
	}
	changes := make([]*sobject.SOConfigChange, maxHistoryPageEntries+1)
	for index := range changes {
		changes[index] = &sobject.SOConfigChange{}
	}
	if err := session.SendMsg(&SOSyncMessage{Body: &SOSyncMessage_HistoryPage{HistoryPage: &SOSyncHistoryPage{
		Revision: 1, Cursor: initial.Config.ConfigChainHash, Changes: changes,
	}}}); err != nil {
		t.Fatal(err)
	}

	// Observe the actual recovery write before admitting trailing input.
	// The peer is not reading the recovery response yet.
	for {
		select {
		case message := <-observed.messages:
			if message.GetRecoveryRequired() == nil {
				continue
			}
		case <-ctx.Done():
			t.Fatal("budget error did not queue recovery")
		}
		break
	}
	if err := session.SendMsg(&SOSyncMessage{Body: &SOSyncMessage_Snapshot{Snapshot: &SOSyncSnapshot{
		SoState: data, Revision: 1, BaseHash: initial.Config.ConfigChainHash,
	}}}); err != nil {
		t.Fatal(err)
	}

	// Three discarded frames exceed the reader's one queued and one in-progress frame.
	// Completing these writes proves the owner handled the earlier snapshot before recovery can finish.
	for range 3 {
		if err := session.SendMsg(&SOSyncMessage{Body: &SOSyncMessage_Ack{Ack: &SOSyncAck{}}}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := local.soHost.GetHostState(ctx)
	if err != nil || !got.EqualVT(initial) {
		t.Fatalf("trailing snapshot changed state after budget rejection: %v", err)
	}
	recovery := &SOSyncMessage{}
	if err := session.RecvMsg(recovery); err != nil || recovery.GetRecoveryRequired().GetRevision() != 1 {
		t.Fatalf("terminal recovery response: %v", err)
	}
	select {
	case <-done:
		if !errors.Is(streamErr, sobject.ErrConfigHistoryUnavailable) {
			t.Fatalf("terminal stream result: %v", streamErr)
		}
	case <-ctx.Done():
		t.Fatal("recovery delivery did not finish the stream")
	}
}

// TestOversizedReceiverAdoptsTrimmedPeer holds a receiver whose state is larger
// than one frame and checks that it still catches up from a peer that is ahead
// in configuration and has trimmed to a newer checkpoint.
func TestOversizedReceiverAdoptsTrimmedPeer(t *testing.T) {
	forEachSyncProtocol(t, testOversizedReceiverAdoptsTrimmedPeer)
}

// testOversizedReceiverAdoptsTrimmedPeer runs TestOversizedReceiverAdoptsTrimmedPeer under proto.
func testOversizedReceiverAdoptsTrimmedPeer(t *testing.T, proto protocol.ID) {
	// Bound the test and create the keys.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const soID = "oversized-receiver"
	owner, reader := mustKeyPair(t), mustKeyPair(t)

	// Both sides hold a state larger than one frame (within per-author op limits).
	initial := authenticationState(t, soID, owner, reader)
	checkpoint, err := initial.BuildNextCheckpoint(soID, owner, bytes.Repeat([]byte("c"), 9<<20))
	if err != nil {
		t.Fatal(err)
	}
	initial.Checkpoint, initial.Ops = checkpoint, nil
	for range 4 {
		writeSyncOp(t, soID, initial, owner, strings.Repeat("x", 512<<10))
	}
	if initial.SizeVT() <= maxMessageSize {
		t.Fatalf("state is %d bytes, want more than %d", initial.SizeVT(), maxMessageSize)
	}
	local := newAuthenticationPeer(t, soID, owner, initial)
	remote := newAuthenticationPeer(t, soID, reader, initial)

	// The owner changes the configuration.
	current, err := local.soHost.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	change, err := sobject.BuildSOConfigChange(soID, current.Config, current.Config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, owner, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.soHost.ApplyConfigChange(ctx, change, nil); err != nil {
		t.Fatal(err)
	}

	// The owner trims to a new checkpoint.
	if err := local.soHost.UpdateSOState(ctx, func(state *sobject.SOState) error {
		advanceSnapshotCheckpoint(t, soID, state, owner)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	target, err := local.soHost.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Watch the receiver's state.
	states, release, err := remote.soHost.GetSOStateCtr(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// The receiver adopts the trimmed state instead of ending the stream.
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	localDone, remoteDone := make(chan error, 1), make(chan error, 1)
	go func() { localDone <- local.runStream(ctx, gateLogger(), left, proto, "transport-a", "transport-b") }()
	go func() { remoteDone <- remote.runStream(ctx, gateLogger(), right, proto, "transport-b", "transport-a") }()
	accepted, err := states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
		return state.GetCheckpoint().EqualVT(target.GetCheckpoint()), nil
	}, remoteDone)
	if err != nil {
		t.Fatalf("oversized receiver did not adopt the trimmed peer: %v", err)
	}
	if accepted.GetConfig().GetConfigChainSeqno() != target.GetConfig().GetConfigChainSeqno() || accepted.SizeVT() > maxMessageSize {
		t.Fatalf("accepted %d bytes at config seqno %d", accepted.SizeVT(), accepted.GetConfig().GetConfigChainSeqno())
	}
}

// TestOversizedSnapshotEndsStreamAsTooLarge asks a sender whose state is larger
// than one frame for a snapshot. The sender cannot serve it, so it ends the
// stream with ErrStateTooLarge and tells the requester to recover.
func TestOversizedSnapshotEndsStreamAsTooLarge(t *testing.T) {
	// Bound the test and create the keys.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const soID = "oversized-snapshot"
	owner, reader := mustKeyPair(t), mustKeyPair(t)

	// The sender holds a configuration change and a state larger than a frame.
	initial := authenticationState(t, soID, owner, reader)
	big := initial.CloneVT()
	checkpoint, err := big.BuildNextCheckpoint(soID, owner, bytes.Repeat([]byte("c"), 9<<20))
	if err != nil {
		t.Fatal(err)
	}
	big.Checkpoint, big.Ops = checkpoint, nil
	for range 4 {
		writeSyncOp(t, soID, big, owner, strings.Repeat("x", 512<<10))
	}
	recovery := make(chan peer.ID, 1)
	local := newAuthenticationPeer(t, soID, owner, big)
	remote := newObservedPeer(t, soID, reader, initial, requiredRecoveryRecorder{required: recovery})
	change, err := sobject.BuildSOConfigChange(soID, big.Config, big.Config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, owner, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.soHost.ApplyConfigChange(ctx, change, nil); err != nil {
		t.Fatal(err)
	}

	// Run both ends. The requester's observer reports a required recovery.
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	localDone, remoteDone := make(chan error, 1), make(chan error, 1)
	go func() {
		localDone <- local.runStream(ctx, gateLogger(), left, SyncProtocolID, "transport-a", "transport-b")
	}()
	go func() {
		remoteDone <- remote.runStream(ctx, gateLogger(), right, SyncProtocolID, "transport-b", "transport-a")
	}()

	// The sender ends the stream as too large.
	select {
	case err := <-localDone:
		if !errors.Is(err, sobject.ErrStateTooLarge) || !isTerminalSyncError(err) {
			t.Fatalf("oversized snapshot result = %v", err)
		}
	case <-ctx.Done():
		t.Fatal("oversized snapshot did not end the stream")
	}
	select {
	case <-recovery:
	case <-ctx.Done():
		t.Fatal("requester was not told to recover")
	}
}

// requiredRecoveryRecorder sends each peer that requires recovery to required.
type requiredRecoveryRecorder struct {
	nopPeerObserver
	required chan<- peer.ID
}

// PeerRecovery records a required recovery.
func (r requiredRecoveryRecorder) PeerRecovery(remoteID peer.ID, required bool) {
	if required {
		r.required <- remoteID
	}
}

// syncProtocolIDs are the protocols the run-through tests cover.
var syncProtocolIDs = []protocol.ID{SyncProtocolID, TransferProtocolID}

// forEachSyncProtocol runs test as a subtest under each protocol.
func forEachSyncProtocol(t *testing.T, test func(t *testing.T, proto protocol.ID)) {
	for _, proto := range syncProtocolIDs {
		t.Run(path.Base(string(proto)), func(t *testing.T) { test(t, proto) })
	}
}

// TestTransferCarriesStateBeyondOneFrame syncs a 9 MiB checkpoint and 4 MiB of
// operations behind a config change. SyncProtocolID refuses the state as too
// large for one frame. TransferProtocolID fetches it in pieces, and resumes a
// transfer cut halfway from the pieces the first stream staged.
func TestTransferCarriesStateBeyondOneFrame(t *testing.T) {
	// The sender changes the config and holds a state larger than one frame.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	local, newReceiver, target := largeTransferSender(ctx, t, "transfer-beyond-frame")

	// SyncProtocolID cannot carry the state.
	stale := newReceiver(nopPeerObserver{})
	left, right := net.Pipe()
	localDone := make(chan error, 1)
	go func() {
		localDone <- local.runStream(ctx, gateLogger(), left, SyncProtocolID, "transport-a", "transport-b")
	}()
	go func() { _ = stale.runStream(ctx, gateLogger(), right, SyncProtocolID, "transport-b", "transport-a") }()
	if err := <-localDone; !errors.Is(err, sobject.ErrStateTooLarge) {
		t.Fatalf("snapshot over one frame: %v", err)
	}
	left.Close()
	right.Close()

	// Cut a TransferProtocolID stream once the sender completed five pieces.
	// The receiver keeps the pieces it staged.
	remote := newReceiver(nopPeerObserver{})
	first := cutTransfer(ctx, t, local, remote)
	root := first.opened()[0]

	// A new stream resumes without the pieces staged, and the import drops
	// them from the staging.
	states, release, err := remote.soHost.GetSOStateCtr(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	second := transferRun(ctx, local, remote, transferFrames)
	defer second.close()
	accepted, err := states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
		return state.GetCheckpoint().EqualVT(target.GetCheckpoint()), nil
	}, second.receiverDone)
	if err != nil {
		t.Fatalf("transfer did not converge: %v", err)
	}
	if len(accepted.GetOps()) != 8 || accepted.GetConfig().GetConfigChainSeqno() != target.GetConfig().GetConfigChainSeqno() {
		t.Fatalf("accepted %d ops at config seqno %d", len(accepted.GetOps()), accepted.GetConfig().GetConfigChainSeqno())
	}
	second.close()
	<-second.receiverDone
	opened := second.opened()
	if slices.Contains(opened, root) || len(opened) == 0 {
		t.Fatalf("resumed transfer opened %d pieces, root again: %v", len(opened), slices.Contains(opened, root))
	}
	if room := remote.staging.Room(); room != sobject.MaxStateBytes {
		t.Fatalf("staging holds %d bytes after the import", sobject.MaxStateBytes-room)
	}
}

// TestAbandonedTransferStagingExpires cuts a TransferProtocolID stream
// halfway, and checks that no other stream taking the fetch slot within
// stagingIdle drops the pieces it staged.
func TestAbandonedTransferStagingExpires(t *testing.T) {
	// Stage part of a large state, then leave the fetch slot free.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	local, newReceiver, _ := largeTransferSender(ctx, t, "transfer-staging-expires")
	remote := newReceiver(nopPeerObserver{})
	remote.stagingIdle = 100 * time.Millisecond
	cutTransfer(ctx, t, local, remote)

	// The staged pieces expire.
	deadline := time.After(10 * time.Second)
	for remote.staging.Room() != sobject.MaxStateBytes {
		select {
		case <-deadline:
			t.Fatalf("staging still holds %d bytes", sobject.MaxStateBytes-remote.staging.Room())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// cutTransfer runs a TransferProtocolID stream from local to remote, cuts it
// once the sender completed five pieces, and returns it closed. The receiver
// keeps the pieces it staged.
func cutTransfer(ctx context.Context, t *testing.T, local, remote *SOSync) *transfer {
	t.Helper()

	// Run the stream until five pieces completed.
	cutCtx, cut := context.WithCancel(ctx)
	run := transferRun(cutCtx, local, remote, transferFrames)
	for completed := 0; completed < 5; {
		select {
		case message := <-run.sent:
			if piece := message.GetPiece(); piece != nil && piece.GetOffset()+uint64(len(piece.GetData())) == piece.GetTotalSize() {
				completed++
			}
		case err := <-run.receiverDone:
			t.Fatalf("transfer ended before five pieces: %v", err)
		case <-ctx.Done():
			t.Fatal("transfer did not complete five pieces")
		}
	}

	// Cut it, and check the receiver staged pieces.
	cut()
	run.close()
	if remote.staging.Room() == sobject.MaxStateBytes {
		t.Fatal("cut transfer staged nothing")
	}
	return run
}

// TestTransferFetchesOneStateAtATime opens a second TransferProtocolID stream
// to a receiver while its first stream is stalled fetching the same large
// state. The second stream waits for the object's fetch slot, so the receiver
// holds the pieces of one transfer at a time, and once the first commits it
// acknowledges the state without requesting a piece.
func TestTransferFetchesOneStateAtATime(t *testing.T) {
	// Fetch a large state from a sender that stalls after the first complete
	// piece, since its writes block until the test reads them.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	local, newReceiver, target := largeTransferSender(ctx, t, "transfer-one-at-a-time")
	heads := make(chan struct{}, 2)
	remote := newReceiver(WithPeerState(nopPeerObserver{}, func(peer.ID, []byte) { heads <- struct{}{} }))
	first := transferRun(ctx, local, remote, 1)
	defer first.close()
	for started := false; !started; {
		select {
		case message := <-first.sent:
			piece := message.GetPiece()
			started = piece != nil && piece.GetOffset()+uint64(len(piece.GetData())) == piece.GetTotalSize()
		case err := <-first.receiverDone:
			t.Fatalf("transfer ended before its first piece: %v", err)
		case <-ctx.Done():
			t.Fatal("transfer completed no piece")
		}
	}

	// Open a second stream with the same sender, and resume the first once
	// the receiver has decided on the second stream's head.
	second := transferRun(ctx, local, remote, transferFrames)
	defer second.close()
	for range 2 {
		select {
		case <-heads:
		case <-ctx.Done():
			t.Fatal("receiver did not see both heads")
		}
	}
	go func() {
		for {
			select {
			case <-first.sent:
			case <-ctx.Done():
				return
			}
		}
	}()

	// The second stream requests nothing and acknowledges the state the
	// first stream committed.
	for acked := false; !acked; {
		select {
		case message := <-second.requested:
			if message.GetPieceRequest() != nil || message.GetHistoryRequest() != nil {
				t.Fatal("second stream fetched beside the first")
			}
			acked = message.GetAck() != nil
		case err := <-second.receiverDone:
			t.Fatalf("second stream ended: %v", err)
		case <-ctx.Done():
			t.Fatal("second stream did not acknowledge the state")
		}
	}
	accepted, err := remote.soHost.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !accepted.GetCheckpoint().EqualVT(target.GetCheckpoint()) {
		t.Fatal("second stream acknowledged before the state committed")
	}
}

// largeTransferSender returns a sender whose state, behind a config change,
// holds a ~9.25 MiB checkpoint and 8 operations (~3.9 MiB), more than one
// frame, with a constructor of receivers that hold the state before the change
// and report to observer.
func largeTransferSender(ctx context.Context, t *testing.T, soID string) (*SOSync, func(observer PeerObserver) *SOSync, *sobject.SOState) {
	// Change the config.
	owner, reader := mustKeyPair(t), mustKeyPair(t)
	initial := authenticationState(t, soID, owner, reader)
	local := newAuthenticationPeer(t, soID, owner, initial)
	change, err := sobject.BuildSOConfigChange(soID, initial.Config, initial.Config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, owner, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.soHost.ApplyConfigChange(ctx, change, nil); err != nil {
		t.Fatal(err)
	}

	// Write the checkpoint and operations.
	if err := local.soHost.UpdateSOState(ctx, func(state *sobject.SOState) error {
		checkpoint, err := state.BuildNextCheckpoint(soID, owner, bytes.Repeat([]byte("c"), 9<<20+256<<10))
		if err != nil {
			return err
		}
		state.Checkpoint, state.Ops = checkpoint, nil
		for range 8 {
			writeSyncOp(t, soID, state, owner, strings.Repeat("o", 500<<10))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	target, err := local.soHost.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if target.SizeVT() < 13<<20 {
		t.Fatalf("state is %d bytes, want at least 13 MiB", target.SizeVT())
	}
	return local, func(observer PeerObserver) *SOSync { return newObservedPeer(t, soID, reader, initial, observer) }, target
}

// transfer is one TransferProtocolID stream between a sender and a receiver,
// recording the frames each side writes.
type transfer struct {
	// left and right are the sender's and the receiver's ends of the pipe.
	left, right net.Conn
	// sent records the frames the sender writes.
	sent chan *SOSyncMessage
	// requested records the frames the receiver writes.
	requested chan *SOSyncMessage
	// receiverDone receives the receiver's stream result.
	receiverDone chan error
}

// transferFrames is enough recorded frames that a transfer never blocks on
// its recording.
const transferFrames = 4096

// transferRun starts a TransferProtocolID stream from sender to receiver. The
// sender's writes block once sentFrames frames are recorded and unread.
func transferRun(ctx context.Context, sender, receiver *SOSync, sentFrames int) *transfer {
	// Record both directions of one pipe.
	left, right := net.Pipe()
	x := &transfer{
		left: left, right: right,
		sent:         make(chan *SOSyncMessage, sentFrames),
		requested:    make(chan *SOSyncMessage, transferFrames),
		receiverDone: make(chan error, 1),
	}

	// Run both ends.
	go func() {
		_ = sender.runStream(ctx, gateLogger(), &authenticationStream{Conn: left, messages: x.sent}, TransferProtocolID, "transport-a", "transport-b")
	}()
	go func() {
		x.receiverDone <- receiver.runStream(ctx, gateLogger(), &authenticationStream{Conn: right, messages: x.requested}, TransferProtocolID, "transport-b", "transport-a")
	}()
	return x
}

// close ends the stream.
func (x *transfer) close() {
	x.left.Close()
	x.right.Close()
}

// opened returns the pieces the receiver requested from their start, in
// order, draining the recorded requests.
func (x *transfer) opened() []sobject_stateindex.Hash {
	var out []sobject_stateindex.Hash
	for len(x.requested) != 0 {
		if req := (<-x.requested).GetPieceRequest(); req != nil && req.GetOffset() == 0 {
			out = append(out, sobject_stateindex.Hash(req.GetHash()))
		}
	}
	return out
}

// TestTransferRefusesForgedPieces answers a receiver's requests with the
// bytes of another piece and with a piece nobody requested, and asks a sender
// for a piece outside its pinned state. Each ends the transfer, and nothing
// forged is staged.
func TestTransferRefusesForgedPieces(t *testing.T) {
	// Index a sender's state and start fetching it from an empty receiver.
	const soID = "transfer-forged-pieces"
	owner, reader := mustKeyPair(t), mustKeyPair(t)
	state := authenticationState(t, soID, owner, reader)
	writeSyncOp(t, soID, state, owner, "forged")
	src, err := sobject_stateindex.Build(soID, state)
	if err != nil {
		t.Fatal(err)
	}
	held, err := sobject_stateindex.Build(soID, authenticationState(t, soID, owner, reader))
	if err != nil {
		t.Fatal(err)
	}
	staging := sobject_stateindex.NewStaging(sobject.MaxStateBytes)
	root := src.Root()
	fetch, err := newPieceFetch(7, root[:], held, staging)
	if err != nil {
		t.Fatal(err)
	}
	req := fetch.nextRequest().GetPieceRequest()
	if req == nil || sobject_stateindex.Hash(req.GetHash()) != root {
		t.Fatal("fetch did not request the root first")
	}

	// The bytes of another piece under the root's hash are refused.
	config, _, err := src.Get(sobject_stateindex.Hash(src.Descriptor().GetConfigRecord()))
	if err != nil {
		t.Fatal(err)
	}
	forged := &SOSyncPiece{Revision: 7, Hash: root[:], TotalSize: uint64(len(config)), Data: config}
	if err := fetch.receive(forged); !errors.Is(err, sobject_stateindex.ErrMalformed) {
		t.Fatalf("piece with another piece's bytes: %v", err)
	}

	// A piece nobody requested, or for another revision, is refused.
	other := sha256.Sum256([]byte("a piece outside the state"))
	for _, piece := range []*SOSyncPiece{
		{Revision: 7, Hash: other[:], TotalSize: uint64(len(config)), Data: config},
		{Revision: 8, Hash: root[:], TotalSize: 1, Data: []byte{0}},
	} {
		if err := fetch.receive(piece); err == nil {
			t.Fatal("unrequested piece was accepted")
		}
	}
	if staging.Room() != sobject.MaxStateBytes {
		t.Fatal("a forged piece was staged")
	}

	// A sender refuses a request outside its pinned state or revision.
	serve := &pieceServe{revision: 7, index: src}
	for _, req := range []*SOSyncPieceRequest{
		{Revision: 7, Hash: other[:], Length: 1},
		{Revision: 6, Hash: root[:], Length: 1},
		{Revision: 7, Hash: root[:], Length: syncChunkBytes + 1},
	} {
		if err := serve.request(req); err == nil {
			t.Fatal("sender accepted a request outside its pinned state")
		}
	}
}
