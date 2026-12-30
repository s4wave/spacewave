package signaling_rpc_client

import (
	"runtime"
	"strconv"
	"testing"
)

// BenchmarkPeerRefRelease measures taking and releasing a reference to one
// peer while the client holds sessions with others.
func BenchmarkPeerRefRelease(b *testing.B) {
	for _, others := range []int{100, 1000} {
		for _, last := range []bool{false, true} {
			b.Run("last="+strconv.FormatBool(last)+"/others="+strconv.Itoa(others), func(b *testing.B) {
				// Hold a live session with every other peer.
				srv := newFakeSignaling()
				client, ids := newLeaseClient(b, b.Context(), srv, others+1)
				for _, id := range ids[1:] {
					defer client.AddPeerRef(id).Release()
					awaitLive(srv, id, 1)
				}

				// A second holder makes each measured release leave the session alone.
				if !last {
					defer client.AddPeerRef(ids[0]).Release()
					awaitLive(srv, ids[0], 1)
				}

				// Wait for a last release to end the session it retired.
				b.ReportAllocs()
				for b.Loop() {
					ref := client.AddPeerRef(ids[0])
					awaitLive(srv, ids[0], 1)
					ref.Release()
					if last {
						awaitLive(srv, ids[0], 0)
					}
				}
			})
		}
	}
}

// awaitLive yields until the peer has the wanted number of live sessions.
func awaitLive(srv *fakeSignaling, peerID string, want int) {
	for {
		if _, live := srv.counts(peerID); live == want {
			return
		}
		runtime.Gosched()
	}
}
