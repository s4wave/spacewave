package signaling_rpc_client

import (
	"context"
	"crypto/rand"
	"io"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// newLeaseClient starts a client of the fake service and names count remote peers.
func newLeaseClient(tb testing.TB, ctx context.Context, srv *fakeSignaling, count int) (*Client, []string) {
	// Start a silent client with its own identity.
	tb.Helper()
	log := logrus.New()
	log.SetOutput(io.Discard)
	privKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	client, err := NewClient(logrus.NewEntry(log), srv, privKey, nil)
	if err != nil {
		tb.Fatal(err)
	}
	client.SetContext(ctx)

	// Generate distinct remote peers.
	ids := make([]string, count)
	for i := range ids {
		_, pub, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			tb.Fatal(err)
		}
		id, err := peer.IDFromPublicKey(pub)
		if err != nil {
			tb.Fatal(err)
		}
		ids[i] = id.String()
	}
	return client, ids
}

// checkSessions fails unless the peer's session opened and lives as often as wanted.
func checkSessions(t *testing.T, srv *fakeSignaling, peerID string, wantOpened, wantLive int) {
	t.Helper()
	synctest.Wait()
	if opened, live := srv.counts(peerID); opened != wantOpened || live != wantLive {
		t.Fatalf("sessions opened %d live %d, want %d and %d", opened, live, wantOpened, wantLive)
	}
}

// TestPeerRefsShareSession keeps a session redialing until its last reference goes.
func TestPeerRefsShareSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Two references share one session.
		srv := newFakeSignaling()
		client, ids := newLeaseClient(t, t.Context(), srv, 1)
		first, second := client.AddPeerRef(ids[0]), client.AddPeerRef(ids[0])
		checkSessions(t, srv, ids[0], 1, 1)

		// The remaining reference replaces a lost session. A repeated release is not the other holder's.
		first.Release()
		first.Release()
		checkSessions(t, srv, ids[0], 1, 1)
		srv.breakSession(ids[0])
		time.Sleep(time.Minute)
		checkSessions(t, srv, ids[0], 2, 1)

		// Nothing redials after the last release, even when a retry was pending.
		srv.breakSession(ids[0])
		checkSessions(t, srv, ids[0], 2, 0)
		second.Release()
		time.Sleep(time.Hour)
		checkSessions(t, srv, ids[0], 2, 0)
	})
}

// TestPeerRefRenewalJoinsRetiringSession holds a retiring session while its
// peer is wanted again and while that demand is withdrawn.
func TestPeerRefRenewalJoinsRetiringSession(t *testing.T) {
	for _, withdraw := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			// Hold the close of the first peer's session.
			srv := newFakeSignaling()
			client, ids := newLeaseClient(t, t.Context(), srv, 2)
			gate := make(chan struct{})
			openGate := sync.OnceFunc(func() { close(gate) })
			defer openGate()
			srv.closeDelay = func(peerID string) {
				if peerID == ids[0] {
					<-gate
				}
			}

			// Retire that session and want its peer again.
			ref := client.AddPeerRef(ids[0])
			checkSessions(t, srv, ids[0], 1, 1)
			ref.Release()
			renewed := client.AddPeerRef(ids[0])

			// The renewed session waits, and another peer's does not.
			sibling := client.AddPeerRef(ids[1])
			defer sibling.Release()
			checkSessions(t, srv, ids[1], 1, 1)
			checkSessions(t, srv, ids[0], 1, 1)

			// Only demand that outlasts the old session starts another.
			want := 1
			if withdraw {
				renewed.Release()
				synctest.Wait()
				want = 0
			}
			openGate()
			checkSessions(t, srv, ids[0], 1+want, want)
			if srv.overlapped {
				t.Fatal("two sessions were live for one peer")
			}
			renewed.Release()
			checkSessions(t, srv, ids[0], 1+want, 0)
		})
	}
}

// TestPeerRefIgnoresRetiredSession drops what a closed session still delivers.
func TestPeerRefIgnoresRetiredSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Deliver an opening after the client has closed the session.
		srv := newFakeSignaling()
		srv.lateOpen = true
		client, ids := newLeaseClient(t, t.Context(), srv, 1)
		ref := client.AddPeerRef(ids[0])
		synctest.Wait()
		if epoch, _ := ref.GetPresence(); epoch != 1 {
			t.Fatalf("presence epoch %d, want 1", epoch)
		}

		// The peer is absent once its session has ended.
		ref.Release()
		synctest.Wait()
		if epoch, _ := ref.GetPresence(); epoch != 0 {
			t.Fatalf("presence epoch %d after the session closed, want 0", epoch)
		}
	})
}
