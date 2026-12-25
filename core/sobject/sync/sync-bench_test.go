package sobject_sync

import (
	"bytes"
	"slices"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// benchState returns a state with ops operations of 256 bytes in hash order
// and participants participants, the last two of which are the returned peers.
func benchState(b *testing.B, ops, participants int) (*sobject.SOState, peer.ID, peer.ID) {
	// Name the participants, and keep the last two as the stream's endpoints.
	b.Helper()
	state := &sobject.SOState{Config: &sobject.SharedObjectConfig{ConfigChainHash: []byte("head")}}
	ids := make([]peer.ID, participants)
	for i := range ids {
		priv, _, err := crypto.GenerateEd25519Key(nil)
		if err != nil {
			b.Fatal(err)
		}
		ids[i], err = peer.IDFromPrivateKey(priv)
		if err != nil {
			b.Fatal(err)
		}
		state.Config.Participants = append(state.Config.Participants,
			participantCfg(ids[i].String(), sobject.SOParticipantRole_SOParticipantRole_WRITER))
	}

	// Hold the operations in the order a state keeps them.
	for i := range ops {
		state.Ops = append(state.Ops, benchOp(i))
	}
	slices.SortFunc(state.Ops, func(a, b *sobject.SOOperation) int { return bytes.Compare(a.Hash(), b.Hash()) })
	return state, ids[participants-2], ids[participants-1]
}

// benchOp returns the unsigned operation numbered i with a 256 byte body.
func benchOp(i int) *sobject.SOOperation {
	inner := make([]byte, 256)
	copy(inner, strconv.Itoa(i))
	return &sobject.SOOperation{Inner: inner}
}

// addBenchOp returns the state after state with the operation numbered i, as
// a host commits a local write.
func addBenchOp(state *sobject.SOState, i int) *sobject.SOState {
	next, op := state.Clone(), benchOp(i)
	at, _ := slices.BinarySearchFunc(next.Ops, op.Hash(), func(o *sobject.SOOperation, h []byte) int { return bytes.Compare(o.Hash(), h) })
	next.Ops = slices.Insert(next.Ops, at, op)
	return next
}

// BenchmarkAuthorizeParticipants measures the check that runs about four times
// per exchanged frame.
func BenchmarkAuthorizeParticipants(b *testing.B) {
	for _, n := range []int{2, 16, 128} {
		b.Run("participants="+strconv.Itoa(n), func(b *testing.B) {
			// Check the endpoints a scan reaches last.
			state, local, remote := benchState(b, 0, n)
			s := NewSOSync(gateLogger(), nil, nil, "bench", local, nil, nil, nopPeerObserver{})
			b.ReportAllocs()
			for b.Loop() {
				if err := s.authorizeParticipants(state, remote); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkIndexAfterWrite measures naming the state one local write left,
// which every write costs an object that syncs under TransferProtocolID.
func BenchmarkIndexAfterWrite(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run("ops="+strconv.Itoa(n), func(b *testing.B) {
			// Alternate between two states one operation apart, so each
			// iteration indexes a changed state.
			state, local, _ := benchState(b, n, 2)
			s := NewSOSync(gateLogger(), nil, nil, "bench", local, nil, nil, nopPeerObserver{})
			states := [2]*sobject.SOState{state, addBenchOp(state, n)}
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				if _, err := s.index.get(states[i&1], s.buildIndex); err != nil {
					b.Fatal(err)
				}
				i++
			}
		})
	}
}

// BenchmarkSnapshotCatchup measures both ends of one catch-up under
// SyncProtocolID for a receiver one operation behind: the receiver offers the
// records it holds, and the sender omits them from its snapshot. Each side has
// indexed its state already, as for every stream after the first.
func BenchmarkSnapshotCatchup(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run("ops="+strconv.Itoa(n), func(b *testing.B) {
			// Hold the two states, and serve the config they share.
			held, local, _ := benchState(b, n, 2)
			next := addBenchOp(held, n)
			host, _ := newMemHost("bench", next)
			defer host.ClearContext()
			s := NewSOSync(gateLogger(), nil, nil, "bench", local, nil, host, nopPeerObserver{})
			receiver := NewSOSync(gateLogger(), nil, nil, "bench", local, nil, host, nopPeerObserver{})
			b.ReportAllocs()
			for b.Loop() {
				request := &SOSyncHistoryRequest{Revision: 1, BaseHash: held.GetConfig().GetConfigChainHash()}
				index, err := receiver.stateIndex(held)
				if err != nil {
					b.Fatal(err)
				}
				offerHeld(index, request)
				response, err := s.prepareResponse(b.Context(), next, request, true)
				if err != nil {
					b.Fatal(err)
				}
				if response.snapshot.GetRestore().SizeVT() == 0 {
					b.Fatal("snapshot omitted nothing")
				}
			}
		})
	}
}
