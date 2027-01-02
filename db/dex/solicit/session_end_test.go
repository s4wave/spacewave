package dex_solicit

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
)

// TestPeerSessionClosesWhenContextEnds checks that a session whose controller
// stops closes its stream, so the peer stops asking it. The controller can stop
// while the session waits for a message, or before it began to read.
func TestPeerSessionClosesWhenContextEnds(t *testing.T) {
	for _, tc := range []struct {
		name string
		// stop stops the controller at some point of start.
		stop func(start, cancel func())
	}{
		{"before start", func(start, cancel func()) { cancel(); start() }},
		{"at once", func(start, cancel func()) { start(); cancel() }},
		{"while reading", func(start, cancel func()) { start(); time.Sleep(20 * time.Millisecond); cancel() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Start a session and stop its controller.
			sess, remote, cleanup := newTestPeerSessionPair(newTestDexSolicitController(), peer.ID("remote"))
			defer cleanup()
			ctx, cancel := context.WithCancel(t.Context())
			tc.stop(func() { sess.start(ctx) }, cancel)

			// Read the stream at the peer until it ends.
			errCh := make(chan error, 1)
			go func() {
				var msg DexMessage
				errCh <- remote.RecvMsg(&msg)
			}()
			select {
			case err := <-errCh:
				if err == nil {
					t.Fatal("received a message from a stopped session")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the stream outlived the session's context")
			}
		})
	}
}

// TestPeerSessionSkipsPendingRequestID checks that a request id whose count
// wrapped does not replace the request still pending under it.
func TestPeerSessionSkipsPendingRequestID(t *testing.T) {
	// Read and drop what the session sends.
	sess, remote, cleanup := newTestPeerSessionPair(newTestDexSolicitController(), peer.ID("remote"))
	defer cleanup()
	go func() {
		var msg DexMessage
		for remote.RecvMsg(&msg) == nil {
			msg.Reset()
		}
	}()

	// Open a request, then wrap the count back to just before its id.
	ref := testDexBlockRef(t, "block")
	firstReq := &DexMessage{Ref: ref}
	first, finishFirst, err := sess.openRequest(t.Context(), firstReq, 0)
	if err != nil {
		t.Fatal(err)
	}
	sess.nextID.Store(firstReq.GetRequestId() - 1)

	// Open and finish a second, which leaves the first registered.
	secondReq := &DexMessage{Ref: ref}
	_, finishSecond, err := sess.openRequest(t.Context(), secondReq, 0)
	if err != nil {
		t.Fatal(err)
	}
	if secondReq.GetRequestId() == firstReq.GetRequestId() {
		t.Error("two pending requests share an id")
	}
	finishSecond(false)
	sess.mtx.Lock()
	held := sess.pending[firstReq.GetRequestId()] == first
	sess.mtx.Unlock()
	if !held {
		t.Fatal("the second request dropped the first")
	}
	finishFirst(false)
}

// TestBuildResponseRejectsMalformedRef checks that a request whose ref names no
// block is refused before the store or another peer is asked.
func TestBuildResponseRejectsMalformedRef(t *testing.T) {
	// Ask a session without a bus, which a lookup needs.
	sess, _, cleanup := newTestPeerSessionPair(newTestDexSolicitController(), peer.ID("remote"))
	defer cleanup()
	ref := &block.BlockRef{Hash: &hash.Hash{HashType: hash.HashType_HashType_SHA256, Hash: []byte("short")}}
	resp, local := sess.buildResponse(t.Context(), &DexMessage{RequestId: 3, Ref: ref})
	if local || resp.GetFound() || resp.GetError() == "" {
		t.Fatalf("response %v", resp)
	}
}
