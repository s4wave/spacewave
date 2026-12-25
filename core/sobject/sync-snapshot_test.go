package sobject

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

// newCaptureHost returns a host whose provider captures what state returns.
func newCaptureHost(state func() *SOState) *SOHost {
	return NewSOHost(nil, nil, nil, "sync-snapshot", &SOHostSyncFuncs{
		Capture: func(context.Context, string) (*SOStateCapture, error) {
			return &SOStateCapture{State: state(), Release: func() {}}, nil
		},
	})
}

// snapshotState returns a state with an invite, which a peer snapshot omits,
// and ops operations.
func snapshotState(tb testing.TB, ops int) *SOState {
	// Hold the invite and the operations.
	tb.Helper()
	state := &SOState{
		Config:  &SharedObjectConfig{ConfigChainSeqno: 1},
		Invites: []*SOInvite{{InviteId: "invite"}},
	}
	for i := range ops {
		inner, err := (&SOOperationInner{PeerId: "writer", LocalId: strconv.Itoa(i), Nonce: uint64(i + 1)}).MarshalVT()
		if err != nil {
			tb.Fatal(err)
		}
		state.Ops = append(state.Ops, &SOOperation{Inner: inner})
	}
	return state
}

// TestGetSyncSnapshotSharesUnchangedState checks that concurrent streams of an
// unchanged object that holds an invite get one snapshot by pointer, without
// the invite, and that a write replaces it.
func TestGetSyncSnapshotSharesUnchangedState(t *testing.T) {
	// Capture whichever state is current.
	var current atomic.Pointer[SOState]
	first := snapshotState(t, 3)
	current.Store(first)
	host := newCaptureHost(current.Load)

	// Read the snapshot from several streams at once.
	snaps := make([]*SOState, 8)
	var wg sync.WaitGroup
	for i := range snaps {
		wg.Go(func() {
			snap, _, err := host.GetSyncSnapshot(t.Context(), false)
			if err != nil {
				t.Error(err)
			}
			snaps[i] = snap
		})
	}
	wg.Wait()
	for _, snap := range snaps {
		if snap != snaps[0] || len(snap.GetInvites()) != 0 || len(snap.GetOps()) != 3 {
			t.Fatalf("snapshot %p differs from %p or holds the wrong records", snap, snaps[0])
		}
	}
	if len(first.GetInvites()) != 1 {
		t.Fatal("the snapshot changed the held state")
	}

	// A write replaces the snapshot.
	next := first.Clone()
	next.Ops = next.Ops[:2]
	current.Store(next)
	snap, _, err := host.GetSyncSnapshot(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	if snap == snaps[0] || len(snap.GetOps()) != 2 {
		t.Fatal("the snapshot of the last state outlived it")
	}
}

// TestGetSyncSnapshotKeepsTrimsApart checks that streams of both protocols
// reading one unchanged state each keep their own snapshot: the operations of
// one frame, and the larger set a transfer carries.
func TestGetSyncSnapshotKeepsTrimsApart(t *testing.T) {
	// Hold operations that fit a transfer and not one frame.
	w := cloneWorstCaseState(t)
	state := w.state
	state.Checkpoint = nil
	fillAuthorPendingBytes(t, state, w.keys[0], w.nonces[0], w.prevs[0], SnapshotOpsBytes)
	host := newCaptureHost(func() *SOState { return state })

	// Alternate between the protocols, starting with the smaller trim.
	var last [2]*SOState
	for range 3 {
		for i, transfer := range []bool{false, true} {
			snap, _, err := host.GetSyncSnapshot(t.Context(), transfer)
			if err != nil {
				t.Fatal(err)
			}
			if whole := len(snap.GetOps()) == len(state.GetOps()); whole != transfer {
				t.Fatalf("transfer %v carries %d of %d operations", transfer, len(snap.GetOps()), len(state.GetOps()))
			}
			if last[i] != nil && snap != last[i] {
				t.Fatalf("transfer %v got a new snapshot of an unchanged state", transfer)
			}
			last[i] = snap
		}
	}
}

// BenchmarkGetSyncSnapshot measures the read a sync stream makes on every
// event while its object holds an invite.
func BenchmarkGetSyncSnapshot(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run("ops="+strconv.Itoa(n), func(b *testing.B) {
			state := snapshotState(b, n)
			host := newCaptureHost(func() *SOState { return state })
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := host.GetSyncSnapshot(b.Context(), false); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
