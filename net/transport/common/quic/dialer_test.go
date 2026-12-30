package transport_quic

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/sirupsen/logrus"
)

// TestDialEndsWithLastWaiter shares one dial between two callers and checks
// that it ends when both have left, and that a later caller dials anew.
func TestDialEndsWithLastWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Dial an address that never answers.
		key, _, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		var started, ended int
		dialFn := func(ctx context.Context, _ string) (*quic.Conn, net.Addr, error) {
			started++
			<-ctx.Done()
			ended++
			return nil, nil, ctx.Err()
		}
		le := logrus.NewEntry(logrus.New())
		tpt, err := NewTransport(t.Context(), le, 0, nil, key, &recordingHandler{}, nil, dialFn)
		if err != nil {
			t.Fatal(err)
		}
		check := func(wantStarted, wantEnded int) {
			t.Helper()
			synctest.Wait()
			if started != wantStarted || ended != wantEnded {
				t.Fatalf("dials started %d ended %d, want %d and %d", started, ended, wantStarted, wantEnded)
			}
		}

		// Two callers wait for one dial.
		dial := func() context.CancelFunc {
			ctx, cancel := context.WithCancel(t.Context())
			go func() { _, _, _ = tpt.DialPeer(ctx, "remote", "addr") }()
			return cancel
		}
		leaveFirst, leaveSecond := dial(), dial()
		check(1, 0)

		// The dial outlives the first caller and ends with the second.
		leaveFirst()
		check(1, 0)
		leaveSecond()
		check(1, 1)

		// Another caller starts another dial.
		leaveThird := dial()
		check(2, 1)
		leaveThird()
		check(2, 2)
	})
}

// TestCanceledDialClosesItsSession completes a session after its only caller
// has left, and checks that the session closes instead of becoming a link.
func TestCanceledDialClosesItsSession(t *testing.T) {
	// Answer the dial with an open session once the test allows it.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tpt, _, lnks := registerSessions(t, ctx, []bool{false})
	sess := lnks[0].sess
	dialing, answer := make(chan struct{}), make(chan struct{})
	tpt.dialFn = func(context.Context, string) (*quic.Conn, net.Addr, error) {
		close(dialing)
		<-answer
		return sess, sess.RemoteAddr(), nil
	}

	// Leave the dial before its session is ready.
	dialCtx, leave := context.WithCancel(ctx)
	left := make(chan error, 1)
	go func() {
		_, _, err := tpt.DialPeer(dialCtx, "remote", "addr")
		left <- err
	}()
	<-dialing
	leave()
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled dial returned %v", err)
	}
	close(answer)

	// The session closes.
	select {
	case <-sess.Context().Done():
	case <-ctx.Done():
		t.Fatal("session of the canceled dial stayed open")
	}
}
