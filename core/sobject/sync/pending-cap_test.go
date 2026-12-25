package sobject_sync

import (
	"bytes"
	"context"
	"net"
	"slices"
	"testing"
	"time"

	ulid "github.com/aperturerobotics/util/ulid"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
)

// TestSyncCarriesOfflineWriterPrefix checks the sender side of the pending
// byte caps over SyncProtocolID, whose snapshot must fit one frame. A writer
// holding 12 MiB of unordered operations, above the 10 MiB frame and three
// times MaxPeerPendingBytes, advertises the longest nonce prefix of them
// within MaxPeerPendingBytes, and the receiver takes that prefix whole.
func TestSyncCarriesOfflineWriterPrefix(t *testing.T) {
	// Host the writer and a receiver of the same object.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	const soID = "offline-writer-prefix"
	owner, reader := mustKeyPair(t), mustKeyPair(t)
	initial := authenticationState(t, soID, owner, reader)
	local := newAuthenticationPeer(t, soID, owner, initial)
	remote := newAuthenticationPeer(t, soID, reader, initial)

	// Write offline past the sync frame.
	const writes, size = 1536, 8 << 10
	if err := local.soHost.UpdateSOState(ctx, func(state *sobject.SOState) error {
		writeOfflineOps(t, soID, state, owner, writes, size)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The writer advertises its capped prefix and keeps every write.
	held, err := local.soHost.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(held.GetOps()); n != writes {
		t.Fatalf("writer holds %d operations, want %d", n, writes)
	}
	advertised, _, err := local.soHost.GetSyncSnapshot(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	var advertisedBytes int
	for _, op := range advertised.GetOps() {
		advertisedBytes += op.SizeVT()
	}
	if n := len(advertised.GetOps()); n == 0 || n == writes || advertisedBytes > sobject.MaxPeerPendingBytes {
		t.Fatalf("writer advertises %d operations of %d bytes, want a prefix within %d", n, advertisedBytes, sobject.MaxPeerPendingBytes)
	}

	// Sync until the receiver holds the advertised prefix.
	states, release, err := remote.soHost.GetSOStateCtr(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	remoteDone := make(chan error, 1)
	go func() { _ = local.runStream(ctx, gateLogger(), left, SyncProtocolID, "transport-a", "transport-b") }()
	go func() {
		remoteDone <- remote.runStream(ctx, gateLogger(), right, SyncProtocolID, "transport-b", "transport-a")
	}()
	if _, err := states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
		return slices.EqualFunc(state.GetOps(), advertised.GetOps(), (*sobject.SOOperation).EqualVT), nil
	}, remoteDone); err != nil {
		t.Fatalf("receiver did not take the advertised prefix: %v", err)
	}

	// The prefix runs from the writer's first nonce without a gap.
	got, err := remote.soHost.GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	nonces := make([]uint64, 0, len(got.GetOps()))
	for _, op := range got.GetOps() {
		inner, err := op.UnmarshalInner()
		if err != nil {
			t.Fatal(err)
		}
		nonces = append(nonces, inner.GetNonce())
	}
	slices.Sort(nonces)
	for i, nonce := range nonces {
		if nonce != uint64(i+1) {
			t.Fatalf("receiver holds nonce %d at position %d, want a prefix from 1", nonce, i)
		}
	}
}

// TestTransferCarriesNewOperationsPastFrameBudget checks that two devices that
// share more operations than a sync frame carries still exchange new ones over
// TransferProtocolID: an edit one way, and the acknowledgment the checkpointer
// waits for the other way. An operation both hold costs a transfer nothing.
func TestTransferCarriesNewOperationsPastFrameBudget(t *testing.T) {
	// Owner and writer share 2 MiB of operations above the checkpoint.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const soID = "transfer-past-frame-budget"
	owner, writer := mustKeyPair(t), mustKeyPair(t)
	shared := authenticationStateWithWriters(t, soID, owner, mustKeyPair(t), writer)
	for _, author := range []crypto.PrivKey{owner, writer, owner, writer} {
		writeOfflineOps(t, soID, shared, author, 1, 512<<10)
	}

	// While apart, the owner edits and the writer acknowledges.
	peers := []*SOSync{newAuthenticationPeer(t, soID, owner, shared), newAuthenticationPeer(t, soID, writer, shared)}
	for i, write := range []struct {
		key  crypto.PrivKey
		size int
	}{{owner, 1000}, {writer, 0}} {
		if err := peers[i].soHost.UpdateSOState(ctx, func(state *sobject.SOState) error {
			writeOfflineOps(t, soID, state, write.key, 1, write.size)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Sync until each holds both new operations.
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	go func() {
		_ = peers[0].runStream(ctx, gateLogger(), left, TransferProtocolID, "transport-a", "transport-b")
	}()
	go func() {
		_ = peers[1].runStream(ctx, gateLogger(), right, TransferProtocolID, "transport-b", "transport-a")
	}()
	for i, p := range peers {
		states, release, err := p.soHost.GetSOStateCtr(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if _, err := states.WaitValueWithValidator(ctx, func(state *sobject.SOState) (bool, error) {
			return len(state.GetOps()) == len(shared.GetOps())+2, nil
		}, nil); err != nil {
			t.Fatalf("device %d never got the other's new operation: %v", i, err)
		}
	}
}

// writeOfflineOps signs n operations of size bytes each as priv, chained from
// priv's next link, and adds them to state as local writes, which the pending
// byte caps never refuse. It builds the operation set once.
func writeOfflineOps(t *testing.T, soID string, state *sobject.SOState, priv crypto.PrivKey, n, size int) {
	// Find priv's next link.
	t.Helper()
	set, err := state.OperationSet(soID)
	if err != nil {
		t.Fatal(err)
	}
	link := state.NextOperationLink(set, mustPeerIDStr(t, priv))

	// Sign and add each operation, chaining the next link from it.
	for i := range n {
		op, err := sobject.BuildSOOperation(soID, priv, bytes.Repeat([]byte{byte(i)}, size), link, ulid.NewULID())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := state.AddAcceptedOperation(soID, op); err != nil {
			t.Fatal(err)
		}
		link = &sobject.SOOperationLink{
			Nonce: link.Nonce + 1, PrevOpHash: op.Hash(),
			ConfigHash: link.ConfigHash, KeyEpoch: link.KeyEpoch,
		}
	}
}
