package sobject_sync

import (
	"context"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/net/peer"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// TestWriteMessagesWaitsDurable checks that no frame reaches the peer before
// the host reports the local state durable.
func TestWriteMessagesWaitsDurable(t *testing.T) {
	t.Run("pinned advertisement and later control", func(t *testing.T) { testWriterDurability(t, false) })
	t.Run("revocation during the wait", func(t *testing.T) { testWriterDurability(t, true) })
}

// testWriterDurability exercises a gated accepted receipt over a real pipe.
func testWriterDurability(t *testing.T, revoke bool) {
	// Create ctx and cancel with context.WithTimeout.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Build a host whose durability wait blocks until released.
	const soID = "durable-writer"
	owner, reader := mustKeyPair(t), mustKeyPair(t)
	localID, err := peer.IDFromPrivateKey(owner)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := peer.IDFromPrivateKey(reader)
	if err != nil {
		t.Fatal(err)
	}

	// Create ctr with ccontainer.NewCContainerVT.
	ctr := ccontainer.NewCContainerVT(authenticationState(t, soID, owner, reader))
	watch := func(context.Context, string, func()) (ccontainer.Watchable[*sobject.SOState], func(), error) {
		return ctr, func() {}, nil
	}
	waiting, durable := make(chan struct{}), make(chan struct{})
	host := sobject.NewSOHost(ctx, watch, nil, soID, &sobject.SOHostSyncFuncs{
		WaitDurable: func(ctx context.Context) error {
			close(waiting)
			select {
			case <-durable:
				return nil
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		},
	})
	t.Cleanup(host.ClearContext)
	local := &SOSync{localObjectPeerID: localID, soHost: host}

	// Start the writer over a real pipe.
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	observed := &authenticationStream{Conn: left, messages: make(chan *SOSyncMessage, 1)}
	outbound, sent := make(chan syncOutgoing), make(chan error, 1)
	helds, releaseHelds, err := host.GetHeldCtr(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseHelds)
	done := make(chan error, 1)
	go func() {
		done <- local.writeMessages(ctx, stream_packet.NewSession(observed, maxMessageSize), remote, helds, outbound, sent)
	}()
	t.Cleanup(func() { cancel(); <-done })

	// The frame waits in WaitDurable and has not been written.
	outbound <- syncOutgoing{message: &SOSyncMessage{Body: &SOSyncMessage_Head{Head: &SOSyncHead{Revision: 1}}}, durability: kvtx.NewDurabilityPosition(host.WaitDurable)}
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("writer did not wait for durability")
	}
	select {
	case <-observed.messages:
		t.Fatal("frame written before the state was durable")
	default:
	}

	// A revocation during the wait must not be hidden by the pinned head.
	if revoke {
		removed := ctr.GetValue().Clone()
		removed.Config.Participants = slices.DeleteFunc(removed.Config.Participants, func(p *sobject.SOParticipantConfig) bool { return p.GetPeerId() == remote.String() })
		ctr.SetValue(removed)
		close(durable)
		if err := <-sent; err != ErrAccessDenied {
			t.Fatalf("revoked send = %v", err)
		}
		select {
		case <-observed.messages:
			t.Fatal("revoked state advertised")
		default:
		}
		return
	}

	// Once durable, the frame reaches the peer.
	close(durable)
	received := &SOSyncMessage{}
	if err := stream_packet.NewSession(right, maxMessageSize).RecvMsg(received); err != nil {
		t.Fatal(err)
	}
	if received.GetHead() == nil {
		t.Fatal("received frame is not a head")
	}
	// Drain the recorded head so the bounded recorder admits the next frame.
	<-observed.messages
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	// Control frames and pages do not recapture a later account boundary. A second
	// call to the mock WaitDurable would close waiting twice and fail this test.
	outbound <- syncOutgoing{message: syncAcknowledgment(1)}
	received = &SOSyncMessage{}
	if err := stream_packet.NewSession(right, maxMessageSize).RecvMsg(received); err != nil {
		t.Fatal(err)
	}
	if received.GetAck() == nil {
		t.Fatal("expected control acknowledgment")
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
}
