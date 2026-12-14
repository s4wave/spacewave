package pairing

import (
	"context"
	"io"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/link"
	link_solicit "github.com/s4wave/spacewave/net/link/solicit"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// ProtocolID identifies account enrollment on an authenticated connection.
const ProtocolID = protocol.ID("alpha/account-pairing/2")

const (
	// codeLifetime is how long the relay keeps a registered pairing code.
	codeLifetime = 10 * time.Minute
	// connectTimeout bounds how long a client that resolved a code waits to
	// link to the registering peer and open the pairing stream.
	connectTimeout = 2 * time.Minute
	// prepareTimeout bounds the account choice before the emoji appear.
	prepareTimeout = 120 * time.Second
	// approvalTimeout bounds the emoji comparison. It matches the pairing
	// code lifetime because the person may see the emoji only after an agent
	// relays them at the end of its turn.
	approvalTimeout = 10 * time.Minute
)

// runSolicit waits for enrollment on the bus retained by the relay worker.
// An empty remote accepts the stream from any peer, as the client that
// registered the code cannot know who resolves it; the client that resolved
// the code accepts the stream from the registering peer alone. connectCtx
// bounds the wait for the stream, and ctx bounds the exchange on it.
func (e *Engine) runSolicit(ctx, connectCtx context.Context, active *attempt, childBus bus.Bus, remote peer.ID) error {
	// Retain the solicitation until this attempt ends or accepts a stream.
	streams := make(chan link_solicit.SolicitMountedStream, 1)
	_, ref, err := childBus.AddDirective(
		ctx,
		link_solicit.NewSolicitProtocol(ProtocolID, []byte("pairing-confirm"), remote, 0),
		directive.NewTypedCallbackHandler(func(value directive.TypedAttachedValue[link_solicit.SolicitMountedStream]) {
			select {
			case streams <- value.GetValue():
			default:
			}
		}, nil, nil, nil),
	)
	if err != nil {
		return err
	}
	defer ref.Release()

	// Wait for the peer to solicit a pairing stream or the connect window to end.
	var mounted link_solicit.SolicitMountedStream
	select {
	case <-connectCtx.Done():
		return connectCtx.Err()
	case mounted = <-streams:
	}

	// Accept the mounted stream, failing the attempt if it was taken.
	accepted, taken, err := mounted.AcceptMountedStream()
	if err != nil || taken {
		if err == nil {
			err = errors.New("pairing stream was already accepted")
		}
		return err
	}

	// Keep the accepted stream open and capture the remote peer.
	strm := accepted.GetStream()
	defer strm.Close()
	peerID := accepted.GetPeerID()

	// Establish an authenticated link to the remote and run the exchange on it.
	_, release, err := link.EstablishLinkWithPeerEx(connectCtx, childBus, e.peerID, peerID, false)
	if err != nil {
		return err
	}
	defer release()
	e.runStream(ctx, active, strm, peerID, nil)
	return nil
}

// runDirect exchanges enrollment over an already authenticated pairing link.
func (e *Engine) runDirect(ctx context.Context, active *attempt, lnk link.Link) {
	// Open the pairing stream: the offerer accepts, the receiver opens and greets.
	var strm stream.Stream
	var err error
	if active.offering {
		strm, _, err = lnk.AcceptStream()
	} else {
		strm, err = lnk.OpenStream(stream.OpenOpts{})
		if err == nil {
			_, err = strm.Write([]byte{1})
		}
	}
	if err != nil {
		e.fail(active, StatusFailed, err)
		return
	}
	defer strm.Close()

	// Verify the receiver sent the direct pairing preamble byte.
	if active.offering {
		var preamble [1]byte
		if _, err := io.ReadFull(strm, preamble[:]); err != nil {
			e.fail(active, StatusFailed, err)
			return
		}
		if preamble[0] != 1 {
			e.fail(active, StatusFailed, errors.New("invalid direct pairing preamble"))
			return
		}
	}

	// Run the exchange and close the link unless both sides confirmed.
	e.runStream(ctx, active, strm, lnk.GetRemotePeer(), lnk)
	snapshot, _ := e.Snapshot()
	if snapshot.Status != StatusBothConfirmed {
		_ = lnk.Close()
	}
}

// runStream completes one selected account relationship on the authenticated stream.
func (e *Engine) runStream(ctx context.Context, active *attempt, strm io.ReadWriteCloser, remote peer.ID, directLink link.Link) {
	// Close the stream with the attempt and bound the account choice window.
	defer strm.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = strm.Close() })
	defer stopClose()
	sess := stream_packet.NewSession(strm, 16<<20)
	prepareCtx, cancelPrepare := context.WithTimeout(ctx, prepareTimeout)
	stopPrepare := context.AfterFunc(prepareCtx, func() { _ = strm.Close() })

	// Prepare the enrollment and retain its resources for the attempt.
	enrollment, err := e.prepare(prepareCtx, active, sess, remote)
	stopPrepare()
	cancelPrepare()
	if err != nil {
		e.fail(active, StatusFailed, errors.Wrap(err, "prepare account enrollment"))
		return
	}
	if !e.retain(active, enrollment.Release) {
		return
	}

	// Release the enrollment resources if the exchange does not succeed.
	succeeded := false
	defer func() {
		if !succeeded {
			e.releaseResources(active)
		}
	}()

	// Assign the source and receiving peers by offering side.
	offer, identity, receiver := enrollment.Offer, enrollment.Identity, enrollment.Receiver
	sourcePeer, receivingPeer := e.peerID, remote
	if !enrollment.Offering {
		sourcePeer, receivingPeer = remote, e.peerID
	}

	// Build the approval proof binding this enrollment to both peers.
	proof, err := ApprovalContext(offer, identity, sourcePeer, receivingPeer)
	if err != nil {
		e.fail(active, StatusFailed, err)
		return
	}

	// Derive the SAS emoji from both pairing keys and peer IDs.
	emoji, err := DeriveSASEmojiForPeer(e.key, e.peerID, remote, nil)
	if err != nil {
		e.fail(active, StatusFailed, err)
		return
	}

	// Publish the offer, identity, and emoji as the verifying snapshot.
	e.update(active, func(a *attempt) {
		// Record the offered account and its provider.
		a.snapshot.AccountID = offer.GetAccountId()
		a.snapshot.AccountName = offer.GetDisplayName()
		a.snapshot.ProviderID = SessionProviderID(offer)
		a.snapshot.Receiving = !enrollment.Offering

		// Record the pairing link, the other client, and the Session it enrolls.
		a.snapshot.RemotePeerID = remote
		a.snapshot.RemoteLabel = enrollment.RemoteLabel
		a.snapshot.SessionPeerID = identity.GetSessionProof().GetResponderPeerId()

		// Show the emoji for both people to compare.
		a.snapshot.Emoji = emoji
		a.snapshot.Status = StatusVerifyingEmoji
	})
	setStatus := func(status Status) { e.update(active, func(a *attempt) { a.snapshot.Status = status }) }

	// Run the emoji approval exchange, then mark the attempt enrolling.
	approvalCtx, cancelApproval := context.WithTimeout(ctx, approvalTimeout)
	status, err := exchangeApproval(approvalCtx, sess, active.confirm, proof, setStatus)
	cancelApproval()
	if err != nil {
		e.fail(active, status, err)
		return
	}
	setStatus(StatusEnrolling)
	result := receivingSessionRef(receiver)

	// Enroll the receiver or receive the account, capturing any merge commit.
	var commitMerge func(context.Context) (*session.SessionRef, error)
	if enrollment.Offering {
		err = e.adapter.EnrollPairingReceiver(ctx, sess, enrollment, e.key, sourcePeer, receivingPeer)
		if err == nil {
			var frame *Frame
			frame, err = ReceiveFrame(sess)
			if err == nil && !frame.GetComplete() {
				err = errors.New("receiving client did not acknowledge account enrollment")
			}
		}
	} else {
		err = receiver.Receive(ctx, sess)
		if err == nil && enrollment.Choice.Merging() {
			merger, ok := e.adapter.(AccountMerger)
			if !ok {
				err = errors.New("the source account provider does not support account merge")
			} else {
				commitMerge, err = merger.MergePairingAccount(ctx, e.session, enrollment.Account, identity.GetSessionRef())
			}
		}
		if err == nil {
			err = sess.SendMsg(&Frame{Body: &Frame_Complete{Complete: true}})
		}
	}
	if err != nil {
		e.fail(active, StatusFailed, err)
		return
	}

	// Fail the attempt if the pairing context ended during enrollment.
	if err := ctx.Err(); err != nil {
		e.fail(active, StatusFailed, err)
		return
	}

	// Commit the account merge and attach the merged session.
	if commitMerge != nil {
		result, err = commitMerge(ctx)
		if err != nil {
			e.fail(active, StatusFailed, errors.Wrap(err, "attach merged account"))
			return
		}
	}

	// Resolve the transport owner and bind the direct link to the enrollment.
	if directLink != nil {
		var owner *transport.SessionTransport
		if enrollment.Offering {
			owner, err = e.transport(ctx, Relay{})
		} else if commitMerge != nil {
			var mounted session.Session
			var release func()
			mounted, release, err = enrollment.Account.(session.SessionProvider).MountSession(ctx, result, nil)
			if err == nil {
				if !e.retain(active, release) {
					return
				}
				owner, err = mounted.(Session).GetPairingTransport(ctx, Relay{})
			}
		} else if receiver.Transport != nil {
			owner, err = receiver.Transport(ctx)
		} else {
			err = errors.New("receiving provider did not supply a Session transport")
		}
		if err == nil && !enrollment.Choice.Merging() {
			directLink, err = BindEnrolledLink(directLink, offer, identity, sourcePeer, receivingPeer)
		}
		if err == nil {
			err = owner.AdoptLink(ctx, directLink)
		}
		if err != nil {
			e.fail(active, StatusFailed, errors.Wrap(err, "retain direct pairing connection"))
			return
		}
	}

	// Both clients acknowledge their final attachment and connection ownership.
	// The earlier receipt only released the source's enrollment operation.
	if enrollment.Offering {
		err = sess.SendMsg(&Frame{Body: &Frame_Complete{Complete: true}})
	}
	if err == nil {
		var frame *Frame
		frame, err = ReceiveFrame(sess)
		if err == nil && !frame.GetComplete() {
			err = errors.New("peer did not finish its account attachment")
		}
	}
	if err == nil && !enrollment.Offering {
		err = sess.SendMsg(&Frame{Body: &Frame_Complete{Complete: true}})
	}
	if err != nil {
		e.fail(active, StatusFailed, err)
		return
	}

	// Publish the confirmed result and mark the attempt succeeded.
	e.update(active, func(a *attempt) {
		a.result = result
		a.snapshot.Status = StatusBothConfirmed
		a.snapshot.ErrMsg = ""
	})
	succeeded = true
}

// exchangeApproval reads the remote decision while the local user decides.
// A remote rejection ends the flow immediately, including before local approval.
func exchangeApproval(ctx context.Context, stream *stream_packet.Session, confirmCh <-chan bool, proof string, setStatus func(Status)) (Status, error) {
	// Read the remote decision while exchanging local approval over the stream.
	type decision struct {
		message Approval
		err     error
	}
	remote := make(chan decision, 1)
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer func() {
		stop()
		if ctx.Err() != nil {
			_ = stream.Close()
		}
	}()
	go func() {
		var message Approval
		err := stream.RecvMsg(&message)
		remote <- decision{message: message, err: err}
	}()

	// Keep the receiving goroutine active before either side sends to a duplex stream.
	var localApproved, remoteApproved bool
	for !localApproved || !remoteApproved {
		select {
		case <-ctx.Done():
			return StatusConfirmationTimeout, errors.New("pairing confirmation timed out")
		case approved := <-confirmCh:
			confirmCh = nil
			if err := stream.SendMsg(&Approval{Confirmed: approved, Rejected: !approved, OperationContext: proof}); err != nil {
				return StatusFailed, err
			}
			if !approved {
				// Keep the connection alive until the peer
				// receives the local rejection and closes its
				// exchange. Closing a WebRTC link immediately
				// after a buffered write can discard that
				// decision.
				if remote != nil {
					result := <-remote
					if result.err != nil || result.message.GetRejected() {
						return StatusPairingRejected, errors.New("pairing rejected locally")
					}
				}
				var receipt Approval
				_ = stream.RecvMsg(&receipt)
				return StatusPairingRejected, errors.New("pairing rejected locally")
			}
			localApproved = true
			setStatus(StatusWaitingForRemote)
		case result := <-remote:
			remote = nil
			if result.err != nil {
				return StatusFailed, result.err
			}
			if result.message.GetOperationContext() != proof {
				return StatusPairingRejected, errors.New("remote approval selected a different account enrollment")
			}
			if result.message.GetRejected() || !result.message.GetConfirmed() {
				return StatusPairingRejected, errors.New("remote client rejected the pairing")
			}
			remoteApproved = true
		}
	}
	return StatusEnrolling, nil
}
