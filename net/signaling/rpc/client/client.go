package signaling_rpc_client

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/backoff"
	cbackoff "github.com/aperturerobotics/util/backoff/cbackoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	signaling_rpc "github.com/s4wave/spacewave/net/signaling/rpc"
	stream_srpc_client "github.com/s4wave/spacewave/net/stream/srpc/client"
	"github.com/sirupsen/logrus"
)

// Client implements a signaling service client.
// Tracks a set of ongoing Session RPCs.
// Manages backpressure on senders across the signaling channel.
// Manages validating and signing messages with the peer private key.
type Client struct {
	// le is the logger for the client.
	le *logrus.Entry
	// client is the signaling RPC client.
	client signaling_rpc.SRPCSignalingClient
	// privKey is the local private key.
	privKey crypto.PrivKey
	// peerID is the peer ID derived from the private key.
	peerID peer.ID

	// peers is keyed by peer id in string format.
	peers *keyed.KeyedRefCount[string, *clientPeerTracker]
	// slots keeps a renewed peer from overlapping its retiring session.
	slots sessionSlots
	// listenRoutine is the routine for the Listen RPC.
	// only enabled if listenHandler != nil
	listenRoutine *routine.RoutineContainer
}

// ClientListenHandler is a function to handle when the incoming sessions list changes.
//
// pid is the peer id in string format.
type ClientListenHandler func(ctx context.Context, reset, added bool, pid string)

// NewClient constructs a new client.
func NewClient(
	le *logrus.Entry,
	c signaling_rpc.SRPCSignalingClient,
	privKey crypto.PrivKey,
	backoffConf *backoff.Backoff,
) (*Client, error) {
	// Derive the local signaling peer identity from its private key.
	peerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return nil, err
	}

	// Construct the signaling client with its RPC service and peer identity.
	client := &Client{
		le:      le,
		client:  c,
		privKey: privKey,
		peerID:  peerID,
	}

	// Listen routine connects & waits for remote peers to contact
	// the client.
	client.listenRoutine = routine.NewRoutineContainer(
		routine.WithBackoff(backoffConf.Construct()),
		routine.WithExitLogger(le.WithField("routine", "signaling-client-listen")),
	)

	// Peer trackers start when the client wants to send or receive signals
	// from/to a remote peer.
	client.peers = keyed.NewKeyedRefCount[string, *clientPeerTracker](
		client.newPeerTracker,
		keyed.WithExitLogger[string, *clientPeerTracker](le),
		keyed.WithBackoff[string, *clientPeerTracker](func(k string) cbackoff.BackOff {
			return backoffConf.Construct()
		}),
	)

	return client, nil
}

// NewClientWithBus constructs a new client that contacts the server via a Bifrost stream.
//
// If protocolID is empty, uses the default signaling protocol id.
// If serviceID is empty, uses the default signaling service id.
func NewClientWithBus(
	le *logrus.Entry,
	b bus.Bus,
	privKey crypto.PrivKey,
	clientConf *stream_srpc_client.Config,
	protocolID protocol.ID,
	serviceID string,
) (*Client, error) {
	// Apply default protocol and service identifiers.
	if protocolID == "" {
		protocolID = signaling_rpc.ProtocolID
	}

	// Choose the default signaling service when the caller omits its identifier.
	if serviceID == "" {
		serviceID = signaling_rpc.SRPCSignalingServiceID
	}

	// Connect the signaling service through the configured Bifrost stream client.
	signalRpcClient, err := stream_srpc_client.NewClient(le, b, clientConf, protocolID)
	if err != nil {
		return nil, err
	}
	signalRpcService := signaling_rpc.NewSRPCSignalingClientWithServiceID(signalRpcClient, serviceID)
	return NewClient(le, signalRpcService, privKey, clientConf.GetPerServerBackoff())
}

// SetContext sets the context for the client.
// Until this is called, the client will do nothing.
func (c *Client) SetContext(ctx context.Context) {
	c.peers.SetContext(ctx, true)
	c.listenRoutine.SetContext(ctx, true)
}

// ClearContext clears the context for the client.
func (c *Client) ClearContext() {
	c.peers.ClearContext()
	_ = c.listenRoutine.ClearContext()
}

// matchesPeerID reports whether the client represents the requested local peer.
func (c *Client) matchesPeerID(peerID peer.ID) bool {
	return c.peerID.String() == peerID.String()
}

// SetListenHandler sets the handler to call when the Listen RPC returns a peer to contact.
// If nil, disables the Listen RPC.
//
// listenHandler: if set, calls Listen and updates the handler when the list of
// remote peers that want a session with the local peer changes.
//
// listenHandler is called with reset=true when the list is cleared.
//
// SetContext must also be called to start the Listen RPC routine.
func (c *Client) SetListenHandler(listenHandler ClientListenHandler) {
	if listenHandler == nil {
		_, _ = c.listenRoutine.SetRoutine(nil)
	} else {
		c.listenRoutine.SetRoutine(func(ctx context.Context) error {
			return c.executeListenRoutine(ctx, listenHandler)
		})
	}
}

// executeListenRoutine is the routine to run the Listen RPC.
func (c *Client) executeListenRoutine(ctx context.Context, handler ClientListenHandler) error {
	// Open the listen stream and notify the handler when it closes.
	c.le.Debug("signaling: starting to listen for incoming sessions")
	strm, err := c.client.Listen(ctx, &signaling_rpc.ListenRequest{})
	if err != nil {
		return err
	}
	defer func() {
		_ = strm.Close()
		handler(ctx, true, false, "")
	}()

	// Forward remote session membership changes to the listen handler.
	for {
		// Receive the next signaling membership update from the listen stream.
		msg, err := strm.Recv()
		if err != nil {
			return err
		}

		// Notify the listen handler when a remote peer requests or drops a session.
		switch b := msg.GetBody().(type) {
		case *signaling_rpc.ListenResponse_SetPeer:
			if b.SetPeer != "" {
				c.le.
					WithField("remote-peer", b.SetPeer).
					Debug("signaling: remote peer wants a session")
				handler(ctx, false, true, b.SetPeer)
			}
		case *signaling_rpc.ListenResponse_ClearPeer:
			if b.ClearPeer != "" {
				c.le.
					WithField("remote-peer", b.ClearPeer).
					Debug("signaling: remote peer no longer wants a session")
				handler(ctx, false, false, b.ClearPeer)
			}
		}
	}
}

// AddPeerRef adds a reference to a remote peer.
// Initiates a session with the remote peer that can send/recv messages.
// Be sure to release the ref when done with it.
func (c *Client) AddPeerRef(remotePeerID string) *ClientPeerRef {
	ref, tracker, _ := c.peers.AddKeyRef(remotePeerID)
	return &ClientPeerRef{c: c, ref: ref, tkr: tracker}
}

// clientPeerTracker wraps an ongoing signaling clientPeer with a peer.
type clientPeerTracker struct {
	// txNonce is the transmission nonce counter.
	txNonce atomic.Uint64
	// c is the client.
	c *Client
	// le is the logger.
	le *logrus.Entry
	// key is the string encoding of the peer id.
	key string
	// peerID is the parsed version of the peer id.
	peerID peer.ID
	// bcast guards the fields below.
	bcast broadcast.Broadcast
	// open indicates the session is open.
	open *uint64
	// presence numbers each open of the session, so a presence epoch never
	// repeats while this tracker lives, even when the server restarts.
	presence uint64
	// out contains the next message to send out.
	out *signaling_rpc.SessionMsg
	// outSent indicates out was sent to the server.
	outSent bool
	// outAcked indicates out was acked.
	outAcked bool
	// outCancel indicates the client should try to cancel sending out.
	outCancel bool
	// recv contains the next message to receive.
	recv *signaling_rpc.SessionMsg
	// recvProcessed indicates that recv was processed.
	recvProcessed bool
}

// newPeerTracker constructs a new clientPeerTracker.
func (c *Client) newPeerTracker(peerIDStr string) (keyed.Routine, *clientPeerTracker) {
	// peerIDStr is validated before a key is added.
	peerID, err := peer.IDB58Decode(peerIDStr)
	if err != nil {
		return nil, nil
	}

	// Construct the peer tracker with a logger bound to its remote identity.
	le := c.le.WithField("remote-peer-id", peerIDStr)
	sess := &clientPeerTracker{
		c:      c,
		le:     le,
		key:    peerIDStr,
		peerID: peerID,
	}
	return sess.execute, sess
}

// execute executes the clientPeerTracker.
func (s *clientPeerTracker) execute(ctx context.Context) error {
	// Wait for an earlier session with this peer to end.
	releaseSlot, err := s.c.slots.acquire(ctx, s.key)
	if err != nil {
		return err
	}
	defer releaseSlot()

	// Open the long-lived signaling session for this peer tracker.
	sess, err := s.c.client.Session(ctx)
	if err != nil {
		return errors.Wrap(err, "open signaling rpc session")
	}

	// Route session failures through the tracker error channel.
	errCh := make(chan error, 2)

	// Define state transitions for close, open, receive, and acknowledgements.
	handleClose := func() {
		s.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			if s.open != nil {
				s.open = nil
				broadcast()
			}
			if s.out != nil {
				s.out, s.outSent, s.outAcked, s.outCancel = nil, false, false, false
				broadcast()
			}
			if s.recv != nil {
				s.recv, s.recvProcessed = nil, false
				broadcast()
			}
		})
	}

	// Reset message delivery state when the remote signaling session opens.
	handleOpen := func(seqno uint64) {
		s.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			if s.open == nil || *s.open != seqno {
				s.le.Debugf("signaling: client: session opened with seqno %v", seqno)
				s.open = &seqno
				s.presence++
				s.outAcked, s.outSent = false, false
				s.recv, s.recvProcessed = nil, false
				broadcast()
			}
		})
	}

	// Validate incoming signaling messages before publishing them to receivers.
	handleRecv := func(msg *signaling_rpc.SessionMsg) error {
		// Verify the incoming message signature and recover its peer identity.
		_, id, err := msg.ExtractAndVerify()
		if err != nil {
			return err
		}

		// Require the incoming message identity to match the tracked remote peer.
		expectedPeerIDStr := s.key
		actualPeerIDStr := id.String()
		if expectedPeerIDStr != actualPeerIDStr {
			return errors.Errorf("expected message peer id %s but got %s", expectedPeerIDStr, actualPeerIDStr)
		}

		// Publish the verified message and wake receivers under the tracker lock.
		s.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			// s.le.Debugf("signaling: client: recv msg: %v", msg.String())
			s.recv, s.recvProcessed = msg, false
			broadcast()
		})

		return nil
	}

	// Withdraw an incoming message when the remote peer clears its sequence number.
	handleClearMsg := func(msgSeqno uint64) {
		s.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			// s.le.Debugf("signaling: client: remote cleared msg: %v", msgSeqno)
			if s.recv != nil && s.recv.Seqno == msgSeqno {
				s.recv, s.recvProcessed = nil, false
				broadcast()
			}
		})
	}

	// Complete or discard the outgoing message when its acknowledgement arrives.
	handleAckMsg := func(msgSeqno uint64) {
		s.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			// s.le.Debugf("signaling: client: remote acked msg: %v", msgSeqno)
			if s.out != nil && s.out.Seqno == msgSeqno {
				if s.outCancel {
					s.out, s.outAcked, s.outCancel, s.outSent = nil, false, false, false
				} else {
					s.outAcked = true
				}
				broadcast()
			}
		})
	}

	// Close the session on exit. Its receiver may still hold messages, so
	// join it before clearing the tracker state they would change.
	var receiver sync.WaitGroup
	defer func() {
		_ = sess.Close()
		receiver.Wait()
		handleClose()
	}()

	// Register this peer identity with the remote signaling server.
	err = sess.Send(&signaling_rpc.SessionRequest{
		Body: &signaling_rpc.SessionRequest_Init{
			Init: &signaling_rpc.SessionInit{
				PeerId: s.key,
			},
		},
	})
	if err != nil {
		return errors.Wrap(err, "send signaling init")
	}

	// Consume remote session responses in a dedicated receiver.
	receiver.Go(func() {
		for {
			resp, err := sess.Recv()
			if err != nil {
				errCh <- err
				return
			}

			switch b := resp.GetBody().(type) {
			case *signaling_rpc.SessionResponse_Closed:
				if b.Closed {
					handleClose()
				}
			case *signaling_rpc.SessionResponse_Opened:
				handleOpen(b.Opened)
			case *signaling_rpc.SessionResponse_RecvMsg:
				if b.RecvMsg != nil {
					if err := handleRecv(b.RecvMsg); err != nil {
						errCh <- err
						return
					}
				}
			case *signaling_rpc.SessionResponse_AckMsg:
				handleAckMsg(b.AckMsg)
			case *signaling_rpc.SessionResponse_ClearMsg:
				handleClearMsg(b.ClearMsg)
			default:
				errCh <- errors.New("unrecognized SessionResponse message")
				return
			}
		}
	})

	// Reconcile queued sends, cancellations, and acknowledgements.
	for {

		if err := ctx.Err(); err != nil {
			return context.Canceled
		}

		var waitCh <-chan struct{}
		var sendMsg *signaling_rpc.SessionMsg
		var cancelMsg uint64
		var ackRecvMsg uint64
		var sessSeqno uint64

		s.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			if s.open != nil {
				sessSeqno = *s.open

				if s.out != nil && s.outCancel {
					cancelMsg = s.out.Seqno
					s.out, s.outAcked, s.outCancel, s.outSent = nil, false, false, false
					broadcast()
					return
				}

				if s.out != nil && !s.outSent {
					sendMsg = s.out
					s.outSent = true
					broadcast()
					return
				}

				if s.recv != nil && s.recvProcessed {
					ackRecvMsg = s.recv.Seqno
					s.recv = nil
					s.recvProcessed = false
					broadcast()
					return
				}
			}

			waitCh = getWaitCh()
		})

		// Acknowledge messages consumed by the caller.
		if ackRecvMsg != 0 {
			err := sess.Send(&signaling_rpc.SessionRequest{
				SessionSeqno: sessSeqno,
				Body: &signaling_rpc.SessionRequest_AckMsg{
					AckMsg: ackRecvMsg,
				},
			})
			if err != nil {
				return errors.Wrap(err, "send signaling ack")
			}
		}

		// Cancel messages withdrawn before transmission.
		if cancelMsg != 0 {
			err := sess.Send(&signaling_rpc.SessionRequest{
				SessionSeqno: sessSeqno,
				Body: &signaling_rpc.SessionRequest_ClearMsg{
					ClearMsg: cancelMsg,
				},
			})
			if err != nil {
				return errors.Wrap(err, "send signaling clear")
			}
		}

		// Transmit the next queued message.
		if sendMsg != nil {
			err := sess.Send(&signaling_rpc.SessionRequest{
				SessionSeqno: sessSeqno,
				Body: &signaling_rpc.SessionRequest_SendMsg{
					SendMsg: sendMsg,
				},
			})
			if err != nil {
				return errors.Wrap(err, "send signaling payload")
			}
		}

		if waitCh != nil {
			select {
			case <-ctx.Done():
				return context.Canceled
			case err := <-errCh:
				return err
			case <-waitCh:
			}
		}
	}
}
