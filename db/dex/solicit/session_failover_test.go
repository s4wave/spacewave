package dex_solicit

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/controllerbus/core"
	"github.com/s4wave/spacewave/db/block"
	link_solicit "github.com/s4wave/spacewave/net/link/solicit"
	"github.com/s4wave/spacewave/net/peer"
)

// errTestLinkDropped is the transport's own error for a write on a link that
// dropped, as QUIC reports "Application error 0x0 (local)": it is not
// errSessionClosed.
var errTestLinkDropped = errors.New("application error 0x0 (local): test link dropped")

// dropOnWriteConn is a session stream whose link drops at the first write any
// stream sharing dropped makes: that write fails with errTestLinkDropped and
// closes the stream, so the session ends after its request already failed.
type dropOnWriteConn struct {
	net.Conn
	// dropped is set by the first write of any stream sharing it.
	dropped *atomic.Bool
}

// Write drops the link on the first write among the streams sharing dropped,
// and writes through otherwise.
func (c *dropOnWriteConn) Write(p []byte) (int, error) {
	if c.dropped.CompareAndSwap(false, true) {
		_ = c.Close()
		return 0, errTestLinkDropped
	}
	return c.Conn.Write(p)
}

// TestWaitingReadFailsOverToRemainingSession proves a waiting read whose
// request on one of a peer's two sessions fails with the transport's own
// error, while that session is still registered, asks again on the session
// that remains once the failed one ends, instead of reporting the block
// unavailable. This is the interleaving of a UDP link dropping mid-transfer
// while an inproc link to the same peer stays up.
func TestWaitingReadFailsOverToRemainingSession(t *testing.T) {
	// Run the controller on a bus. Cancel stops it before the sessions'
	// streams close, so the last session's end starts no recovery.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := newTestDexSolicitController()
	b, _, err := core.NewCoreBus(ctx, c.le)
	if err != nil {
		t.Fatal(err)
	}
	c.b = b

	// Open two sessions with the peer, each answering the block from its
	// remote end. Whichever session the read asks first drops its link.
	remote := peer.ID("peer-a")
	want := []byte("served after the drop")
	ref := testDexBlockRef(t, string(want))
	var dropped atomic.Bool
	for range 2 {
		ms, remoteSess, cleanup := newTestDexMountedStreamPair(remote)
		t.Cleanup(cleanup)
		ms.stream = &dropOnWriteConn{Conn: ms.stream, dropped: &dropped}
		answerTestDex(remoteSess, func(req *DexMessage) *DexMessage {
			return &DexMessage{RequestId: req.GetRequestId(), IsResponse: true, Found: true, Data: want}
		})
		c.handleSolicitedStream(ctx, link_solicit.NewSolicitMountedStream(ms))
	}
	waitTestDexCondition(t, "two sessions with the peer", func() bool {
		return len(openTestSessions(c)) == 2
	})

	// Read the block as a waiting read, as a replica copy does.
	type readResult struct {
		data  []byte
		found bool
		err   error
	}
	reads := make(chan readResult, 1)
	go func() {
		data, found, err := NewStore(c).GetBlock(block.WithWaitingRead(ctx), ref)
		reads <- readResult{data: data, found: found, err: err}
	}()

	// The read failed on the dropped session, then the remaining one served it.
	res := recvTestDexValue(t, reads, "waiting read after the link drop")
	if !dropped.Load() {
		t.Fatal("no session dropped its link")
	}
	if res.err != nil || !res.found || string(res.data) != string(want) {
		t.Fatalf("waiting read = %q found=%v, %v; want %q", res.data, res.found, res.err, want)
	}
}
