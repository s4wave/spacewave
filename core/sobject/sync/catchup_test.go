package sobject_sync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/csync"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_stateindex "github.com/s4wave/spacewave/core/sobject/stateindex"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// TestAuthenticatedCatchupPinsPagesAndContinues proves real paired streams catch
// up across multiple history pages and then propagate configuration-only changes.
func TestAuthenticatedCatchupPinsPagesAndContinues(t *testing.T) {
	forEachSyncProtocol(t, testAuthenticatedCatchupPinsPagesAndContinues)
}

// testAuthenticatedCatchupPinsPagesAndContinues runs TestAuthenticatedCatchupPinsPagesAndContinues under proto.
func testAuthenticatedCatchupPinsPagesAndContinues(t *testing.T, proto protocol.ID) {
	// An owner and a reader start from the same authenticated state.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const soID = "paged-authenticated-catchup"
	owner, reader := mustKeyPair(t), mustKeyPair(t)
	initial := authenticationState(t, soID, owner, reader)
	local := newAuthenticationPeer(t, soID, owner, initial)
	remote := newAuthenticationPeer(t, soID, reader, initial)

	// Author a suffix larger than one page while the receiver remains offline.
	for range maxHistoryPageEntries + 2 {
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
	}
	if err := local.soHost.UpdateSOState(ctx, func(state *sobject.SOState) error {
		advanceSnapshotCheckpoint(t, soID, state, owner)
		writeSyncOp(t, soID, state, owner, "visible write after offline work")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	target, err := local.soHost.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	states, release, err := remote.soHost.GetSOStateCtr(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// Both endpoints authenticate and negotiate simultaneously over an unbuffered stream.
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	observed := &authenticationStream{Conn: left, messages: make(chan *SOSyncMessage, 1024)}
	localDone, remoteDone := make(chan error, 1), make(chan error, 1)

	// The receiver accepts the complete target state.
	go func() { localDone <- local.runStream(ctx, gateLogger(), observed, proto, "transport-a", "transport-b") }()
	go func() { remoteDone <- remote.runStream(ctx, gateLogger(), right, proto, "transport-b", "transport-a") }()
	accepted, err := states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
		return state.EqualVT(target), nil
	}, remoteDone)
	if err != nil {
		t.Fatal(err)
	}
	if !accepted.GetCheckpoint().EqualVT(target.GetCheckpoint()) || len(accepted.GetOps()) != 1 {
		t.Fatal("accepted configuration did not bring its checkpoint and write")
	}

	// Every page stays within both limits, and the receiver can serve the retained suffix.
	var pageCount int
	for len(observed.messages) != 0 {
		message := <-observed.messages
		if page := message.GetHistoryPage(); page != nil {
			pageCount++
			if len(page.GetChanges()) > maxHistoryPageEntries || message.SizeVT() > maxMessageSize {
				t.Fatal("sender exceeded a history page budget")
			}
		}
	}
	if pageCount != 2 {
		t.Fatalf("history pages = %d, want 2", pageCount)
	}
	retained, err := remote.soHost.ReadConfigHistory(ctx, initial.Config.ConfigChainHash, target.Config.ConfigChainHash)
	if err != nil || len(retained) != maxHistoryPageEntries+2 {
		t.Fatalf("receiver retained %d changes: %v", len(retained), err)
	}

	// The same open stream must notice a configuration change without a newer checkpoint.
	change, err := sobject.BuildSOConfigChange(soID, target.Config, target.Config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, owner, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.soHost.ApplyConfigChange(ctx, change, nil); err != nil {
		t.Fatal(err)
	}
	accepted, err = states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
		return state.GetConfig().GetConfigChainSeqno() == target.Config.ConfigChainSeqno+1, nil
	}, remoteDone)
	if err != nil {
		t.Fatal(err)
	}
	if !accepted.GetCheckpoint().EqualVT(target.GetCheckpoint()) {
		t.Fatal("configuration-only catch-up changed the checkpoint")
	}

	// Cancellation closes transport and joins all workers in both directions.
	cancel()
	for _, done := range []<-chan error{localDone, remoteDone} {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("catch-up workers survived cancellation")
		}
	}
}

// TestAuthenticatedReaderCannotPromoteSnapshot submits the escalation over the
// actual authenticated protocol and checks that authority and content stay held.
func TestAuthenticatedReaderCannotPromoteSnapshot(t *testing.T) {
	// The owner and a reader start from the same authenticated state.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const soID = "authenticated-reader-forgery"
	owner, reader := mustKeyPair(t), mustKeyPair(t)
	initial := authenticationState(t, soID, owner, reader)
	local := newAuthenticationPeer(t, soID, owner, initial)
	remote := newAuthenticationPeer(t, soID, reader, initial)

	// The reader authenticates by hand against the owner's stream.
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	done := make(chan error, 1)
	go func() { done <- local.runStream(ctx, gateLogger(), left, SyncProtocolID, "transport-a", "transport-b") }()
	if _, err := remote.authenticate(ctx, stream_packet.NewSession(right, 64*1024), "transport-b", "transport-a"); err != nil {
		t.Fatal(err)
	}

	// Acknowledge the owner's head so the stream reaches catch-up.
	session := stream_packet.NewSession(right, maxMessageSize)
	localHead := &SOSyncMessage{}
	if err := session.RecvMsg(localHead); err != nil {
		t.Fatal(err)
	}
	if err := session.SendMsg(syncAcknowledgment(localHead.GetHead().GetRevision())); err != nil {
		t.Fatal(err)
	}

	// The reader signs a checkpoint under its self-promoted, same-head configuration.
	forged := initial.CloneVT()
	forged.Config.Participants[1].Role = sobject.SOParticipantRole_SOParticipantRole_OWNER
	advanceSnapshotCheckpoint(t, soID, forged, reader)
	data, err := forged.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	if err := session.SendMsg(&SOSyncMessage{Body: &SOSyncMessage_Head{Head: &SOSyncHead{
		Revision: 1, StateHash: digest[:], ConfigHash: forged.Config.ConfigChainHash, ConfigSeqno: forged.Config.ConfigChainSeqno,
	}}}); err != nil {
		t.Fatal(err)
	}

	// Answer the history request with the forged snapshot.
	request := &SOSyncMessage{}
	if err := session.RecvMsg(request); err != nil {
		t.Fatal(err)
	}
	if err := session.SendMsg(&SOSyncMessage{Body: &SOSyncMessage_Snapshot{Snapshot: &SOSyncSnapshot{
		Revision: 1, BaseHash: request.GetHistoryRequest().GetBaseHash(), SoState: data,
	}}}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "configuration authority") {
			t.Fatalf("forged reader result = %v", err)
		}
	case <-ctx.Done():
		t.Fatal("forged reader did not terminate the stream")
	}
	got, err := local.soHost.GetHostState(ctx)
	if err != nil || !got.EqualVT(initial) {
		t.Fatalf("reader forgery changed held state: %v", err)
	}
}

// TestCatchupMissingHistoryRequiresRecovery preserves divergent local state.
func TestCatchupMissingHistoryRequiresRecovery(t *testing.T) {
	forEachSyncProtocol(t, testCatchupMissingHistoryRequiresRecovery)
}

// testCatchupMissingHistoryRequiresRecovery runs TestCatchupMissingHistoryRequiresRecovery under proto.
func testCatchupMissingHistoryRequiresRecovery(t *testing.T, proto protocol.ID) {
	// The owner and a reader start from the same authenticated state.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const soID = "missing-history-recovery"
	owner, reader := mustKeyPair(t), mustKeyPair(t)
	initial := authenticationState(t, soID, owner, reader)

	// The owner advances its config by one change.
	candidate := initial.CloneVT()
	change, err := sobject.BuildSOConfigChange(soID, initial.Config, initial.Config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, owner, nil)
	if err != nil {
		t.Fatal(err)
	}
	candidate.Config, err = sobject.VerifyConfigChange(soID, initial.Config, change)
	if err != nil {
		t.Fatal(err)
	}

	// The newer provider has its checkpoint but no retained path back to the receiver.
	local := newAuthenticationPeer(t, soID, owner, candidate)
	remote := newAuthenticationPeer(t, soID, reader, initial)
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	localDone, remoteDone := make(chan error, 1), make(chan error, 1)

	// Both sides stop with recovery, and the receiver keeps its state.
	go func() { localDone <- local.runStream(ctx, gateLogger(), left, proto, "transport-a", "transport-b") }()
	go func() { remoteDone <- remote.runStream(ctx, gateLogger(), right, proto, "transport-b", "transport-a") }()
	for _, done := range []<-chan error{localDone, remoteDone} {
		select {
		case err := <-done:
			if !errors.Is(err, sobject.ErrConfigHistoryUnavailable) {
				t.Fatalf("missing history result = %v", err)
			}
		case <-ctx.Done():
			t.Fatal("missing history did not return recovery")
		}
	}
	got, err := remote.soHost.GetHostState(ctx)
	if err != nil || !got.EqualVT(initial) {
		t.Fatalf("missing history changed receiver state: %v", err)
	}
}

// TestUnverifiableCatchupRequiresRecovery preserves local data and reports
// recovery for an empty checkpoint or an unrequested snapshot.
func TestUnverifiableCatchupRequiresRecovery(t *testing.T) {
	for _, mode := range []string{"empty checkpoint", "unrequested snapshot"} {
		t.Run(mode, func(t *testing.T) {
			// Build the shared state, without a checkpoint in the first mode.
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			const soID = "unverifiable-catchup-recovery"
			owner, reader := mustKeyPair(t), mustKeyPair(t)
			initial := authenticationState(t, soID, owner, reader)
			if mode == "empty checkpoint" {
				initial.Config.ConfigChainHash = nil
				initial.Config.ConfigChainSeqno = 0
			}

			// The owner reports each recovery decision for its peer.
			recovery := make(chan bool, 1)
			local := newObservedPeer(t, soID, owner, initial, recoveryRecorder{recovery: recovery})
			remote := newAuthenticationPeer(t, soID, reader, initial)
			left, right := net.Pipe()
			t.Cleanup(func() { left.Close(); right.Close() })
			done := make(chan error, 1)

			// An empty checkpoint fails admission at authentication.
			go func() { done <- local.runStream(ctx, gateLogger(), left, SyncProtocolID, "transport-a", "transport-b") }()
			_, authErr := remote.authenticate(ctx, stream_packet.NewSession(right, 64*1024), "transport-b", "transport-a")
			if mode == "empty checkpoint" && !errors.Is(authErr, sobject.ErrConfigHistoryUnavailable) {
				t.Fatalf("empty checkpoint admission = %v", authErr)
			}

			// An authenticated reader answers with a snapshot nobody requested.
			if mode != "empty checkpoint" && authErr != nil {
				t.Fatal(authErr)
			}
			if mode == "unrequested snapshot" {
				session := stream_packet.NewSession(right, maxMessageSize)
				if err := session.RecvMsg(&SOSyncMessage{}); err != nil {
					t.Fatal(err)
				}
				data, err := initial.MarshalVT()
				if err != nil {
					t.Fatal(err)
				}
				if err := session.SendMsg(&SOSyncMessage{Body: &SOSyncMessage_Snapshot{Snapshot: &SOSyncSnapshot{SoState: data}}}); err != nil {
					t.Fatal(err)
				}
			}

			// The owner stops with recovery and keeps its state.
			select {
			case err := <-done:
				if !errors.Is(err, sobject.ErrConfigHistoryUnavailable) {
					t.Fatalf("catchup result = %v", err)
				}
			case <-ctx.Done():
				t.Fatal("catchup did not terminate")
			}
			select {
			case needed := <-recovery:
				if !needed {
					t.Fatal("catchup cleared recovery")
				}
			default:
				t.Fatal("catchup did not report recovery")
			}
			got, err := local.soHost.GetHostState(ctx)
			if err != nil || !got.EqualVT(initial) {
				t.Fatalf("catchup changed local state: %v", err)
			}
		})
	}
}

// TestConcurrentOwnerBranchesMerge proves two owners that each extended the
// config while apart converge over a real stream: the owner whose head loses
// merges its branch onto the other head, and both keep every participant. The
// large branches yield a merge record above 1 MiB, which syncs in one page.
func TestConcurrentOwnerBranchesMerge(t *testing.T) {
	forEachSyncProtocol(t, func(t *testing.T, proto protocol.ID) {
		t.Run("small", func(t *testing.T) { testConcurrentOwnerBranchesMerge(t, proto, 1, 0) })
		t.Run("large", func(t *testing.T) { testConcurrentOwnerBranchesMerge(t, proto, 40, 2048) })
	})
}

// testConcurrentOwnerBranchesMerge runs the merge with a losing branch of
// count records and a winning branch of count+1. Each added reader carries an
// entity ID of padding bytes, so the records grow.
func testConcurrentOwnerBranchesMerge(t *testing.T, proto protocol.ID, count, padding int) {
	// Two owners start from one config.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const soID = "concurrent-owner-merge"
	ownerA, ownerB := mustKeyPair(t), mustKeyPair(t)
	initial := &sobject.SOState{Config: &sobject.SharedObjectConfig{Participants: []*sobject.SOParticipantConfig{
		participantCfg(mustPeerIDStr(t, ownerA), sobject.SOParticipantRole_SOParticipantRole_OWNER),
		participantCfg(mustPeerIDStr(t, ownerB), sobject.SOParticipantRole_SOParticipantRole_OWNER),
	}}}

	// Both hold the same genesis and its checkpoint.
	genesis, err := sobject.BuildSOConfigChange(soID, initial.Config, initial.Config, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_GENESIS, ownerA, nil)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Config, err = sobject.VerifyConfigChange(soID, initial.Config, genesis); err != nil {
		t.Fatal(err)
	}
	if initial.Checkpoint, err = sobject.BuildGenesisSOCheckpoint(ownerA, soID, initial.Config.GetConfigChainHash(), nil); err != nil {
		t.Fatal(err)
	}

	// Each owner runs a host retaining the genesis.
	newPeer := func(key crypto.PrivKey) *SOSync {
		// Build the host and the sync under the owner's identity.
		host, _ := newMemHostRetaining(soID, initial.CloneVT(), []*sobject.SOConfigChange{genesis})
		t.Cleanup(host.ClearContext)
		id, err := peer.IDFromPrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return NewSOSync(gateLogger(), nil, nil, soID, id, key, host, nopPeerObserver{})
	}
	a, b := newPeer(ownerA), newPeer(ownerB)

	// While apart, A adds count readers and B adds one more, so B's head wins.
	addReader := func(s *SOSync, signer crypto.PrivKey) string {
		// Add a new reader to the held config.
		t.Helper()
		current, err := s.soHost.GetHostState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		reader := mustPeerIDStr(t, mustKeyPair(t))
		next := current.GetConfig().CloneVT()
		participant := participantCfg(reader, sobject.SOParticipantRole_SOParticipantRole_READER)
		if padding != 0 {
			participant.EntityId = reader + strings.Repeat("e", padding)
		}
		next.Participants = append(next.Participants, participant)

		// Sign the change and apply it locally.
		change, err := sobject.BuildSOConfigChange(soID, current.GetConfig(), next, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT, signer, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.soHost.ApplyConfigChange(ctx, change, nil); err != nil {
			t.Fatal(err)
		}
		return reader
	}
	var readers []string
	for range count {
		readers = append(readers, addReader(a, ownerA))
	}
	for range count + 1 {
		readers = append(readers, addReader(b, ownerB))
	}

	// Sync until both hold the same head above both branches.
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	done := make(chan error, 2)
	go func() { done <- a.runStream(ctx, gateLogger(), left, proto, "transport-a", "transport-b") }()
	go func() { done <- b.runStream(ctx, gateLogger(), right, proto, "transport-b", "transport-a") }()
	var heads [2]*sobject.SharedObjectConfig
	for i, s := range []*SOSync{a, b} {
		// Wait for the merge to reach this owner.
		states, release, err := s.soHost.GetSOStateCtr(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		state, err := states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
			return state.GetConfig().GetConfigChainSeqno() == uint64(count+2), nil
		}, done)
		release()
		if err != nil {
			t.Fatal(err)
		}
		heads[i] = state.GetConfig()
	}

	// Both hold the merge record's config, with every reader from both branches.
	if !bytes.Equal(heads[0].GetConfigChainHash(), heads[1].GetConfigChainHash()) {
		t.Fatal("owners hold different heads after merging")
	}
	for _, reader := range readers {
		if !slices.ContainsFunc(heads[0].GetParticipants(), func(p *sobject.SOParticipantConfig) bool { return p.GetPeerId() == reader }) {
			t.Fatalf("merged config lacks reader %s", reader)
		}
	}
	merge, err := a.soHost.ReadConfigEntry(ctx, heads[0].GetConfigChainHash())
	if err != nil {
		t.Fatal(err)
	}
	if merge.GetChangeType() != sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_MERGE || len(merge.GetMerge().GetBranch()) != count {
		t.Fatalf("head is %s absorbing %d records, want %d", merge.GetChangeType(), len(merge.GetMerge().GetBranch()), count)
	}
	if padding != 0 && merge.SizeVT() <= 1024*1024 {
		t.Fatalf("merge record is %d bytes, want over 1 MiB", merge.SizeVT())
	}
}

// TestCatchupSendsOnlyMissingRecords catches a peer up from one op behind at
// two state sizes over real paired streams, and checks that the snapshot
// carries the missing op and not the state: its bytes stay flat between 32
// and 320 held ops. A peer whose ops a newer checkpoint covers converges to
// the same head, and a forged restore neither invents nor swaps a record.
func TestCatchupSendsOnlyMissingRecords(t *testing.T) {
	// catchUp seeds both peers with n ops, writes behind more on the sender
	// after any checkpoint, syncs the receiver, and returns the snapshot and
	// the target's full encoding size.
	payload := strings.Repeat("p", 200)
	catchUp := func(n, behind int, checkpoint bool) (*SOSyncSnapshot, int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		const soID = "held-record-catchup"
		owner, reader := mustKeyPair(t), mustKeyPair(t)
		initial := authenticationState(t, soID, owner, reader)
		for i := range n {
			writeSyncOp(t, soID, initial, owner, payload+strconv.Itoa(i))
		}
		local := newAuthenticationPeer(t, soID, owner, initial)
		remote := newAuthenticationPeer(t, soID, reader, initial)
		if err := local.soHost.UpdateSOState(ctx, func(state *sobject.SOState) error {
			if checkpoint {
				advanceSnapshotCheckpoint(t, soID, state, owner)
			}
			for i := range behind {
				writeSyncOp(t, soID, state, owner, payload+"behind"+strconv.Itoa(i))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		target, err := local.soHost.GetHostState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		states, release, err := remote.soHost.GetSOStateCtr(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer release()

		// Sync until the receiver holds the target, then find the snapshot
		// the sender wrote.
		left, right := net.Pipe()
		defer left.Close()
		defer right.Close()
		observed := &authenticationStream{Conn: left, messages: make(chan *SOSyncMessage, 64)}
		remoteDone := make(chan error, 1)
		go func() { _ = local.runStream(ctx, gateLogger(), observed, SyncProtocolID, "transport-a", "transport-b") }()
		go func() {
			remoteDone <- remote.runStream(ctx, gateLogger(), right, SyncProtocolID, "transport-b", "transport-a")
		}()
		if _, err := states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
			return state.EqualVT(target), nil
		}, remoteDone); err != nil {
			t.Fatal(err)
		}
		var snapshot *SOSyncSnapshot
		for len(observed.messages) != 0 {
			if sent := (<-observed.messages).GetSnapshot(); sent != nil {
				snapshot = sent
			}
		}
		if snapshot == nil {
			t.Fatal("the sender wrote no snapshot")
		}
		full := target.Clone()
		full.Invites = nil
		return snapshot, full.SizeVT()
	}

	// A receiver one op behind receives that op, a run on each side of it
	// and the small fields, at both sizes.
	small, smallFull := catchUp(32, 1, false)
	large, largeFull := catchUp(320, 1, false)
	t.Logf("one op behind: snapshot %d of %d bytes at 32 ops, %d of %d at 320", small.SizeVT(), smallFull, large.SizeVT(), largeFull)
	sent := &sobject.SOState{}
	if err := sent.UnmarshalVT(large.GetSoState()); err != nil {
		t.Fatal(err)
	}
	if len(sent.GetOps()) != 1 || sent.GetConfig().SizeVT() != 0 || sent.GetCheckpoint().SizeVT() != 0 {
		t.Fatalf("the snapshot carries %d ops, config %v, checkpoint %v; want the missing op alone", len(sent.GetOps()), sent.GetConfig().SizeVT() != 0, sent.GetCheckpoint().SizeVT() != 0)
	}
	if large.SizeVT() > small.SizeVT()+64 {
		t.Fatalf("snapshot grew from %d to %d bytes with the held state", small.SizeVT(), large.SizeVT())
	}

	// A receiver whose ops the new checkpoint covers receives the
	// checkpoint and the new op, and converges.
	covered, _ := catchUp(32, 1, true)
	if covered.GetRestore().GetCheckpoint() || len(covered.GetRestore().GetOps()) != 0 {
		t.Fatal("the sender restored a record the receiver lacks")
	}

	// A forged restore fails: a run past the held list, one overlapping the
	// last run, an empty run, a field past a 32-bit int, or the right count
	// from the wrong held op.
	held := []*sobject.SOOperation{{Inner: []byte("a")}, {Inner: []byte("b")}}
	delivered := []*sobject.SOOperation{{Inner: []byte("c")}}
	for _, runs := range [][]*SOSyncHeldRun{
		{{Index: 0, Offer: 1, Count: 2}},
		{{Index: 0, Offer: 0, Count: 1}, {Index: 0, Offer: 1, Count: 1}},
		{{Index: 0, Offer: 0, Count: 0}},
		{{Index: 3, Offer: 0, Count: 1}},
		{{Index: 1 << 31, Offer: 0, Count: 1}},
		{{Index: 0, Offer: 1 << 31, Count: 1}},
		{{Index: 0, Offer: 0, Count: 1 << 31}},
		{{Index: 0, Offer: 1, Count: math.MaxInt32}},
		{{Index: 0, Offer: math.MaxUint32, Count: 1}},
	} {
		if _, err := restoreHeld(delivered, runs, held); !errors.Is(err, errHeldRecord) {
			t.Fatalf("restoreHeld of forged runs %v: want errHeldRecord, got %v", runs, err)
		}
		if _, err := restoreRecords(delivered, runs, held); !errors.Is(err, errHeldRecord) {
			t.Fatalf("restoreRecords of forged runs %v: want errHeldRecord, got %v", runs, err)
		}
	}
	records := []*sobject.SOOperation{held[0], delivered[0], held[1]}
	hashes := func(ops []*sobject.SOOperation) [][]byte {
		out := make([][]byte, len(ops))
		for i, op := range ops {
			hash, err := sobject_stateindex.RecordHash(op)
			if err != nil {
				t.Fatal(err)
			}
			out[i] = hash[:]
		}
		return out
	}
	kept, runs := omitHeld(records, hashes(records), hashes(held))
	if len(kept) != 1 || len(runs) != 2 {
		t.Fatalf("omitHeld kept %d in %d runs", len(kept), len(runs))
	}
	runs[1].Offer = 0
	swapped, err := restoreHeld(kept, runs, held)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Equal(swapped, records) {
		t.Fatal("a swapped held op rebuilt the advertised list")
	}
}

func TestOmitAndRestoreHeldPaths(t *testing.T) {
	// Build deterministic 32-byte record hashes from integer labels.
	makeHashes := func(ids []int) [][]byte {
		out := make([][]byte, len(ids))
		for i, id := range ids {
			h := make([]byte, 32)
			h[0] = byte(id)
			h[1] = byte(id >> 8)
			out[i] = h
		}
		return out
	}

	// Verify identical, deletion, small insert, duplicate reuse, and large map
	// fallback paths all round-trip through restoreHeld.
	cases := []struct {
		name     string
		records  []int
		offer    []int
		wantKept int
		wantRuns int
	}{
		{
			name:     "identical",
			records:  []int{1, 2, 3, 4},
			offer:    []int{1, 2, 3, 4},
			wantKept: 0,
			wantRuns: 1,
		},
		{
			name:     "middle_deletion",
			records:  []int{1, 2, 4, 5},
			offer:    []int{1, 2, 3, 4, 5},
			wantKept: 0,
			wantRuns: 2,
		},
		{
			name:     "small_insert_and_dup_match",
			records:  []int{1, 2, 99, 2, 4, 5},
			offer:    []int{1, 2, 4, 5},
			wantKept: 1,
			wantRuns: 2,
		},
		{
			name:     "large_diff_map_fallback",
			records:  []int{1, 10, 11, 12, 13, 14, 15, 16, 17, 18, 2, 5},
			offer:    []int{1, 2, 3, 4, 5},
			wantKept: 9,
			wantRuns: 3,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Run omitHeld and verify kept count, run count, and round-trip.
			kept, runs := omitHeld(tc.records, makeHashes(tc.records), makeHashes(tc.offer))
			if len(kept) != tc.wantKept || len(runs) != tc.wantRuns {
				t.Fatalf("omitHeld = (%d kept, %d runs), want (%d, %d)", len(kept), len(runs), tc.wantKept, tc.wantRuns)
			}
			got, err := restoreHeld(kept, runs, tc.offer)
			if err != nil {
				t.Fatalf("restoreHeld error: %v", err)
			}
			if !slices.Equal(got, tc.records) {
				t.Fatalf("restoreHeld = %v, want %v", got, tc.records)
			}
		})
	}
}

// recoveryRecorder sends each recovery decision to recovery.
type recoveryRecorder struct {
	nopPeerObserver
	recovery chan<- bool
}

// PeerRecovery records the decision.
func (r recoveryRecorder) PeerRecovery(_ peer.ID, required bool) {
	r.recovery <- required
}

// starvingHost is a memory host whose prepared commits go stale while starve
// reports true for the 1-based preparation count. The commit itself mirrors
// the lock adapter: it compares by content under the writer and writes.
type starvingHost struct {
	host     *sobject.SOHost
	ctr      *ccontainer.CContainer[*sobject.SOState]
	prepares atomic.Int64
	commits  atomic.Int64
	called   chan int64
}

func newStarvingHost(soID string, initial *sobject.SOState, starve func(int64) bool) *starvingHost {
	h := &starvingHost{ctr: ccontainer.NewCContainerVT(initial), called: make(chan int64, 1024)}
	watchFn := func(context.Context, string, func()) (ccontainer.Watchable[*sobject.SOState], func(), error) {
		return h.ctr, func() {}, nil
	}
	var mutex csync.Mutex
	lockFn := func(ctx context.Context, _ string) (sobject.SOStateLock, error) {
		release, err := mutex.Lock(ctx)
		if err != nil {
			return nil, err
		}
		return sobject.NewSOStateLock(h.ctr.GetValue(), func(_ context.Context, state *sobject.SOState, _ ...*sobject.SOConfigChange) error {
			h.commits.Add(1)
			h.ctr.SetValue(state)
			return nil
		}, release), nil
	}
	syncFuncs := &sobject.SOHostSyncFuncs{
		PrepareCommit: func(_ context.Context, _ string, capture *sobject.SOStateCapture, next *sobject.SOHeld, changes []*sobject.SOConfigChange) (func(context.Context) error, error) {
			n := h.prepares.Add(1)
			h.called <- n
			if starve(n) {
				return nil, sobject.ErrPreparedStateStale
			}
			return func(ctx context.Context) error {
				lock, err := lockFn(ctx, soID)
				if err != nil {
					return err
				}
				defer lock.Release()
				if !lock.GetSOState().EqualVT(capture.State) {
					return sobject.ErrPreparedStateStale
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				if next == nil {
					return nil
				}
				return lock.WriteSOState(ctx, next.GetState(), changes...)
			}, nil
		},
	}
	h.host = sobject.NewSOHost(context.Background(), watchFn, lockFn, soID, syncFuncs)
	return h
}

// waitPrepares waits until the host has made at least n preparations.
func (h *starvingHost) waitPrepares(t *testing.T, ctx context.Context, n int64) {
	t.Helper()
	for h.prepares.Load() < n {
		select {
		case <-h.called:
		case <-ctx.Done():
			t.Fatalf("prepares = %d, want %d", h.prepares.Load(), n)
		}
	}
}

// starvedExchange drives a raw remote through authentication and a pinned
// newer-checkpoint snapshot against a receiver whose imports starve.
type starvedExchange struct {
	host      *starvingHost
	initial   *sobject.SOState
	candidate []byte
	session   *stream_packet.Session
	observed  *authenticationStream
	done      chan error
}

func startStarvedExchange(t *testing.T, ctx context.Context, starve func(int64) bool) *starvedExchange {
	t.Helper()
	const soID = "starved-retry"
	owner, reader := mustKeyPair(t), mustKeyPair(t)
	initial := authenticationState(t, soID, owner, reader)
	host := newStarvingHost(soID, initial.CloneVT(), starve)
	t.Cleanup(host.host.ClearContext)
	local := newSyncWithHost(t, soID, owner, host.host)
	remote := newAuthenticationPeer(t, soID, reader, initial)

	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	observed := &authenticationStream{Conn: left, messages: make(chan *SOSyncMessage, 256)}
	done := make(chan error, 1)
	go func() {
		done <- local.runStream(ctx, gateLogger(), observed, SyncProtocolID, "transport-a", "transport-b")
	}()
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

	// Advertise a newer checkpoint under the same config, so the request needs
	// no history pages and the snapshot completes it.
	candidate := initial.CloneVT()
	advanceSnapshotCheckpoint(t, soID, candidate, owner)
	data, err := candidate.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	if err := session.SendMsg(&SOSyncMessage{Body: &SOSyncMessage_Head{Head: &SOSyncHead{
		Revision: 1, ConfigHash: candidate.Config.ConfigChainHash, ConfigSeqno: candidate.Config.ConfigChainSeqno,
		StateHash: digest[:],
	}}}); err != nil {
		t.Fatal(err)
	}
	request := &SOSyncMessage{}
	if err := session.RecvMsg(request); err != nil || request.GetHistoryRequest() == nil {
		t.Fatalf("newer checkpoint was not requested: %v %v", request, err)
	}
	x := &starvedExchange{host: host, initial: initial, candidate: data, session: session, observed: observed, done: done}
	x.sendSnapshot(t)
	return x
}

func (x *starvedExchange) sendSnapshot(t *testing.T) {
	t.Helper()
	if err := x.session.SendMsg(&SOSyncMessage{Body: &SOSyncMessage_Snapshot{Snapshot: &SOSyncSnapshot{
		SoState: x.candidate, Revision: 1, BaseHash: x.initial.Config.ConfigChainHash,
	}}}); err != nil {
		t.Fatal(err)
	}
}

// ackRecorded reports whether the receiver has written an acknowledgment of
// the remote revision 1 so far.
func (x *starvedExchange) ackRecorded() bool {
	for {
		select {
		case message := <-x.observed.messages:
			if message.GetAck() != nil && message.GetAck().GetRevision() == 1 {
				return true
			}
		default:
			return false
		}
	}
}

// newSyncWithHost builds an SOSync over an existing host.
func newSyncWithHost(t *testing.T, soID string, key crypto.PrivKey, host *sobject.SOHost) *SOSync {
	t.Helper()
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return NewSOSync(gateLogger(), nil, nil, soID, id, key, host, nopPeerObserver{})
}

// TestSyncStarvedImportRetries checks the sync-level starved retry: no
// acknowledgment while starved, a re-armed backoff after a second starvation,
// and the acknowledgment only after the retried import commits.
func TestSyncStarvedImportRetries(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Two whole starved imports (three attempts each), then success.
	x := startStarvedExchange(t, ctx, func(n int64) bool { return n <= 6 })

	// After the first starved import nothing was acknowledged or stored.
	x.host.waitPrepares(t, ctx, 3)
	if x.ackRecorded() || x.host.commits.Load() != 0 {
		t.Fatal("starved import acknowledged or stored")
	}
	x.host.waitPrepares(t, ctx, 6)
	if x.ackRecorded() || x.host.commits.Load() != 0 {
		t.Fatal("second starved import acknowledged or stored")
	}

	// The retried import commits and then acknowledges.
	for {
		message := &SOSyncMessage{}
		if err := x.session.RecvMsg(message); err != nil {
			t.Fatal(err)
		}
		if ack := message.GetAck(); ack != nil && ack.GetRevision() == 1 {
			break
		}
	}
	if got := x.host.prepares.Load(); got != 7 {
		t.Fatalf("prepares at acknowledgment = %d, want 7", got)
	}
	if x.host.commits.Load() != 1 {
		t.Fatalf("commits = %d, want 1", x.host.commits.Load())
	}
	got, err := x.host.ctr.WaitValue(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := &sobject.SOState{}
	if err := want.UnmarshalVT(x.candidate); err != nil {
		t.Fatal(err)
	}
	if !got.GetCheckpoint().EqualVT(want.GetCheckpoint()) {
		t.Fatal("retried import did not store the candidate checkpoint")
	}
	cancel()
	select {
	case <-x.done:
	case <-time.After(2 * time.Second):
		t.Fatal("exchange did not stop after cancellation")
	}
}

// TestSyncStarvedRejectsDataFrames checks that a Snapshot, Branch or
// HistoryPage frame while a starved response is retained ends the exchange
// with nothing stored, so no frame changes what the retry imports.
func TestSyncStarvedRejectsDataFrames(t *testing.T) {
	frames := map[string]func(x *starvedExchange) *SOSyncMessage{
		"snapshot": func(x *starvedExchange) *SOSyncMessage {
			return &SOSyncMessage{Body: &SOSyncMessage_Snapshot{Snapshot: &SOSyncSnapshot{
				SoState: x.candidate, Revision: 1, BaseHash: x.initial.Config.ConfigChainHash,
			}}}
		},
		"branch": func(x *starvedExchange) *SOSyncMessage {
			return &SOSyncMessage{Body: &SOSyncMessage_Branch{Branch: &SOSyncBranch{
				Revision: 1, Cursor: x.initial.Config.ConfigChainHash,
			}}}
		},
		"history page": func(*starvedExchange) *SOSyncMessage {
			return &SOSyncMessage{Body: &SOSyncMessage_HistoryPage{HistoryPage: &SOSyncHistoryPage{Revision: 1}}}
		},
	}
	for name, frame := range frames {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			x := startStarvedExchange(t, ctx, func(int64) bool { return true })

			// Let one retry starve again so the backoff has been re-armed.
			x.host.waitPrepares(t, ctx, 6)
			if err := x.session.SendMsg(frame(x)); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-x.done:
				if !errors.Is(err, sobject.ErrConfigHistoryUnavailable) {
					t.Fatalf("%s while starved = %v", name, err)
				}
			case <-ctx.Done():
				t.Fatalf("%s while starved was not rejected", name)
			}
			if x.host.commits.Load() != 0 || !x.host.ctr.GetValue().EqualVT(x.initial) {
				t.Fatal("rejected exchange stored state")
			}
			if x.ackRecorded() {
				t.Fatal("starved exchange acknowledged")
			}
		})
	}
}

// TestSyncStarvedCloseDuringRetry checks that closing the session while a
// retry is pending stops the exchange promptly and stores nothing, and that
// the pending timer runs no import after the exchange returns.
func TestSyncStarvedCloseDuringRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	streamCtx, streamCancel := context.WithCancel(ctx)
	x := startStarvedExchange(t, streamCtx, func(int64) bool { return true })
	x.host.waitPrepares(t, ctx, 3)
	streamCancel()
	select {
	case err := <-x.done:
		if !errors.Is(err, context.Canceled) {
			t.Logf("closed exchange result = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("exchange did not stop during a pending retry")
	}
	settled := x.host.prepares.Load()
	time.Sleep(3 * time.Second)
	if got := x.host.prepares.Load(); got != settled {
		t.Fatalf("prepares after close = %d, want %d", got, settled)
	}
	if x.host.commits.Load() != 0 || !x.host.ctr.GetValue().EqualVT(x.initial) {
		t.Fatal("closed exchange stored state")
	}
}

// TestSyncStarvedDeadline checks that a response starved past the catch-up
// budget ends the exchange with nothing stored and no acknowledgment.
func TestSyncStarvedDeadline(t *testing.T) {
	if testing.Short() {
		t.Skip("waits the 60s catch-up budget")
	}
	ctx, cancel := context.WithTimeout(t.Context(), catchupTimeout+15*time.Second)
	defer cancel()
	x := startStarvedExchange(t, ctx, func(int64) bool { return true })
	start := time.Now()
	select {
	case err := <-x.done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("starved deadline result = %v", err)
		}
		if elapsed := time.Since(start); elapsed > catchupTimeout+5*time.Second {
			t.Fatalf("starved exchange ended after %v", elapsed)
		}
	case <-ctx.Done():
		t.Fatal("starved exchange outlived its catch-up budget")
	}
	if x.host.commits.Load() != 0 || !x.host.ctr.GetValue().EqualVT(x.initial) || x.ackRecorded() {
		t.Fatal("starved exchange stored or acknowledged")
	}
	t.Logf("preparations before deadline: %d", x.host.prepares.Load())
}
