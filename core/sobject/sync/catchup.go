package sobject_sync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"sync"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/net/peer"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	"github.com/sirupsen/logrus"
)

// maxHistoryPageEntries bounds verification work in one history page.
const maxHistoryPageEntries = 128

// maxConfigHashSize bounds a config chain hash a peer references.
const maxConfigHashSize = 128

// catchupTimeout bounds a pinned advertisement and its request through acknowledgment.
const catchupTimeout = 60 * time.Second

// denialGrace bounds how long a failed write waits for frames the peer sent before closing.
const denialGrace = 250 * time.Millisecond

// syncReceive retains an untrusted suffix until its complete target snapshot arrives.
type syncReceive struct {
	// head pins the target and its revision for this request.
	head *SOSyncHead
	// base is the checkpoint held when requesting the suffix.
	base []byte
	// cursor is the hash after the last received entry.
	cursor []byte
	// branch is the sender's record at the requested floor when the chains
	// diverged, and nil when the pages extend base.
	branch []byte
	// changes remains untrusted until the host verifies the complete suffix.
	changes []*sobject.SOConfigChange
	// size counts serialized retained history bytes.
	size int
	// deadline includes history transfer, snapshot validation and persistence.
	deadline time.Time
	// held is the state whose records the request offered, pinned at head
	// receipt, or nil when the request offered none.
	held *sobject.SOState
	// starved is the complete response whose import concurrent local writes
	// starved. It is retained with the pin until retry fires, or nil.
	starved *SOSyncSnapshot
	// starvedRetries counts scheduled retries of starved and sets the backoff.
	starvedRetries int
	// retry fires when starved is due to be imported again.
	retry *time.Timer
}

// newSyncReceive pins the request floor, offered state and original catch-up deadline.
func newSyncReceive(head *SOSyncHead, base []byte, held *sobject.SOState) *syncReceive {
	return &syncReceive{head: head, base: base, cursor: base, deadline: time.Now().Add(catchupTimeout), held: held}
}

// acceptResponse completes the pinned receive and prepares its acknowledgment.
func (r *syncReceive) acceptResponse(ctx context.Context, s *SOSync, snapshot *SOSyncSnapshot) (*SOSyncMessage, bool, error) {
	// Include validation and host persistence in the original request budget.
	requestCtx, requestCancel := context.WithDeadline(ctx, r.deadline)
	err := r.importSnapshot(requestCtx, s, snapshot)
	requestCancel()
	if err != nil {
		return nil, false, err
	}

	// Recheck obsolescence with the stream context after the bounded import.
	recovered := !s.responseObsolete(ctx, r.head)
	return syncAcknowledgment(r.head.GetRevision()), recovered, nil
}

// scheduleRetry retains a starved response and arms its jittered, capped
// backoff. The peer's pin stays in place because no acknowledgment is sent,
// and the receive's catch-up deadline still bounds the whole request, since
// the peer holds its pin only that long.
func (r *syncReceive) scheduleRetry(snapshot *SOSyncSnapshot) {
	// Wait the shared starved-import backoff for this retry.
	delay := sobject.StarvedRetryDelay(r.starvedRetries)
	r.starvedRetries++

	// Retain the response and arm the retry.
	r.starved = snapshot
	if r.retry == nil {
		r.retry = time.NewTimer(delay)
	} else {
		r.retry.Reset(delay)
	}
}

// retryDue returns the channel that fires when a starved response is due,
// or nil while none is retained. A nil receive has none.
func (r *syncReceive) retryDue() <-chan time.Time {
	if r == nil || r.starved == nil {
		return nil
	}
	return r.retry.C
}

// takeStarved returns the retained starved response and clears it.
func (r *syncReceive) takeStarved() *SOSyncSnapshot {
	snapshot := r.starved
	r.starved = nil
	return snapshot
}

// acceptBranch starts a diverged suffix only before any branch or page arrived.
func (r *syncReceive) acceptBranch(branch *SOSyncBranch) error {
	// Reject unsolicited, repeated or misbound branch announcements.
	if r == nil || branch.GetRevision() != r.head.GetRevision() || r.branch != nil ||
		len(r.changes) != 0 || len(branch.GetCursor()) == 0 || len(branch.GetCursor()) > maxConfigHashSize {
		return errors.New("invalid or repeated sync branch")
	}

	// Pin the branch floor as the cursor for its first history page.
	r.branch = bytes.Clone(branch.GetCursor())
	r.cursor = r.branch
	return nil
}

// limitDeadline includes this receive's original budget in the exchange timer.
func (r *syncReceive) limitDeadline(deadline time.Time) time.Time {
	if deadline.IsZero() || r.deadline.Before(deadline) {
		return r.deadline
	}
	return deadline
}

// recoveryRequired binds a recovery notification to the pinned request.
func (r *syncReceive) recoveryRequired() *SOSyncMessage {
	return &SOSyncMessage{Body: &SOSyncMessage_RecoveryRequired{RecoveryRequired: &SOSyncRecoveryRequired{Revision: r.head.GetRevision()}}}
}

// matchesRecovery reports whether the peer declined this pinned request.
func (r *syncReceive) matchesRecovery(recovery *SOSyncRecoveryRequired) bool {
	return recovery.GetRevision() == r.head.GetRevision()
}

// appendPage checks target binding, cursor continuity and aggregate budgets.
func (r *syncReceive) appendPage(message *SOSyncMessage) error {
	// Bind the page to the pinned head and cursor and check its entry budget.
	// The stream session already bounds the frame by maxMessageSize.
	page := message.GetHistoryPage()
	if page.GetRevision() != r.head.GetRevision() || !bytes.Equal(page.GetCursor(), r.cursor) || len(page.GetChanges()) == 0 {
		return errors.New("invalid history page")
	}
	if len(page.GetChanges()) > maxHistoryPageEntries {
		return sobject.ErrConfigHistoryUnavailable
	}

	// Append each contiguous change, tracking the aggregate size.
	for _, change := range page.GetChanges() {
		if !bytes.Equal(change.GetPreviousHash(), r.cursor) {
			return errors.New("noncontiguous history page")
		}
		r.size += change.SizeVT()
		if r.size > sobject.MaxConfigSuffixBytes || len(r.changes) == sobject.MaxConfigSuffixEntries {
			return sobject.ErrConfigHistoryUnavailable
		}
		hash, err := sobject.HashSOConfigChange(change)
		if err != nil {
			return err
		}
		r.cursor = hash
		r.changes = append(r.changes, change)
	}
	return nil
}

// importSnapshot verifies the pinned response through the host's atomic import boundary.
func (r *syncReceive) importSnapshot(ctx context.Context, s *SOSync, snapshot *SOSyncSnapshot) error {
	// Verify the snapshot completes the requested history and digest.
	if snapshot.GetRevision() != r.head.GetRevision() || !bytes.Equal(snapshot.GetBaseHash(), r.base) || !bytes.Equal(r.cursor, r.head.GetConfigHash()) {
		return errors.New("snapshot does not complete requested history")
	}

	// Decline a response the local state already surpassed.
	if s.responseObsolete(ctx, r.head) {
		return nil
	}

	// Put back the held records and check the rebuilt state against the
	// advertised digest, which covers its encoding.
	state := &sobject.SOState{}
	if err := state.UnmarshalVT(snapshot.GetSoState()); err != nil {
		return err
	}
	if err := restoreRequestHeld(state, r.held, snapshot); err != nil {
		return err
	}
	data, err := state.MarshalVT()
	if err != nil {
		return err
	}
	if digest := sha256.Sum256(data); !bytes.Equal(digest[:], r.head.GetStateHash()) {
		return errors.New("snapshot differs from advertised content digest")
	}

	// Verify the snapshot matches the pinned advertisement, then import it or
	// merge its diverged branch.
	if state.GetConfig().GetConfigChainSeqno() != r.head.GetConfigSeqno() || !bytes.Equal(state.GetConfig().GetConfigChainHash(), r.head.GetConfigHash()) {
		return errors.New("snapshot differs from pinned advertisement")
	}
	err = s.importResponse(ctx, state, r.branch, r.changes)
	if err != nil && s.responseObsolete(ctx, r.head) {
		return nil
	}
	return err
}

// syncResponse holds one bounded response while the writer drains its frames.
type syncResponse struct {
	// revision identifies the pinned advertisement.
	revision uint64
	// cursor is the head before the next page.
	cursor []byte
	// branch announces a diverged chain before the first page, then clears.
	branch *SOSyncBranch
	// changes contains the unsent suffix, in causal order.
	changes []*sobject.SOConfigChange
	// snapshot completes the response after all history pages.
	snapshot *SOSyncSnapshot
}

// syncIncoming is one received frame or the terminal read failure.
type syncIncoming struct {
	// message is nil on read failure.
	message *SOSyncMessage
	// err terminates the exchange when transport stops.
	err error
}

// handleDenial reports a peer's explicit rejection and ends the exchange.
func (s *SOSync) handleDenial(remoteID peer.ID, authorization *SOSyncAuthorization) error {
	if !authorization.GetAccepted() {
		s.observer.PeerAdmission(remoteID, false)
	}
	return ErrAccessDenied
}

// drainDenial prefers a denial the peer sent before closing over the write
// failure its close caused. The reader delivers frames in order, so frames
// received before the close precede its terminal error. Returns writeErr when
// no denial arrives within denialGrace.
func (s *SOSync) drainDenial(ctx context.Context, incoming <-chan syncIncoming, remoteID peer.ID, writeErr error) error {
	timer := time.NewTimer(denialGrace)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return writeErr
		case <-timer.C:
			return writeErr
		case received := <-incoming:
			if received.err != nil {
				return writeErr
			}
			if authorization := received.message.GetAuthorization(); authorization != nil {
				return s.handleDenial(remoteID, authorization)
			}
		}
	}
}

// synchronize owns head negotiation, bounded catch-up and continuing state
// updates. One reader and one writer make simultaneous catch-up safe on
// unbuffered transports. Only this loop owns requests and cursors. Every
// worker is joined before return.
func (s *SOSync) synchronize(ctx context.Context, le *logrus.Entry, sess *stream_packet.Session, remoteID peer.ID) error {
	// Retain the host's authority watch for the complete stream lifetime.
	states, release, err := s.soHost.GetHeldCtr(ctx, nil)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := context.WithCancel(ctx)
	incoming := make(chan syncIncoming, 1)
	outbound := make(chan syncOutgoing)
	sent := make(chan error, 1)
	changed := make(chan struct{}, 1)

	// Bound read-ahead to one frame and keep transport failures observable.
	reader := routine.NewRoutineContainer()
	reader.SetRoutine(func(ctx context.Context) error {
		defer sess.Close()
		for {
			message := &SOSyncMessage{}
			err := sess.RecvMsg(message)
			if errors.Is(err, stream_packet.ErrMessageTooLarge) {
				err = errors.Wrap(sobject.ErrConfigHistoryUnavailable, "peer snapshot exceeds frame budget")
			}
			select {
			case incoming <- syncIncoming{message: message, err: err}:
			case <-ctx.Done():
				return ctx.Err()
			}
			if err != nil {
				return err
			}
		}
	})

	// Recheck current admission immediately before each serialized outbound frame.
	// A failed write leaves the session open so the loop can drain delivered frames.
	writer := routine.NewRoutineContainer()
	writer.SetRoutine(func(ctx context.Context) error {
		return s.writeMessages(ctx, sess, remoteID, states, outbound, sent)
	})

	// Coalesce state changes while a prior advertisement is pinned by its receiver.
	watcher := routine.NewRoutineContainer()
	watcher.SetRoutine(func(ctx context.Context) error {
		var previous *sobject.SOHeld
		for {
			current, err := states.WaitValueChange(ctx, previous, nil)
			if err != nil {
				return err
			}
			select {
			case changed <- struct{}{}:
			default:
			}
			previous = current
		}
	})
	workers := []*routine.RoutineContainer{reader, writer, watcher}
	for _, worker := range workers {
		worker.SetContext(ctx, false)
	}
	defer func() {
		cancel()
		sess.Close()
		joinSyncWorkers(workers...)
	}()

	// Keep at most one advertisement, response, incoming suffix and control frame.
	x := &syncExchange{sync: s, remoteID: remoteID}
	timer := time.NewTimer(catchupTimeout)
	timer.Stop()
	defer timer.Stop()
	for {
		if err := x.advance(ctx, le, sess, states, incoming, outbound, sent, changed, timer); err != nil {
			return err
		}
	}
}

// syncExchange is the negotiation state owned exclusively by synchronize's loop.
// Worker routines receive frames and results through channels and never mutate this state.
type syncExchange struct {
	// sync supplies held-state verification, history and participant observers.
	sync *SOSync
	// remoteID is the participant established by the stream's mutual authentication.
	remoteID peer.ID
	// advertised pins the local checkpoint until its acknowledgment.
	advertised *sobject.SOState
	// durability is the pinned commit prefix, attached only to its first head.
	durability kvtx.DurabilityPosition
	// lastAdvertised suppresses repeated advertisement of an unchanged checkpoint.
	lastAdvertised *sobject.SOState
	// revision identifies the current local advertisement without reuse.
	revision uint64
	// remoteRevision rejects repeated or reordered remote advertisements.
	remoteRevision uint64
	// advertisementDeadline bounds the local response through acknowledgment.
	advertisementDeadline time.Time
	// requested admits at most one history request for the pinned advertisement.
	requested bool
	// receiving retains the untrusted remote suffix and its original deadline.
	receiving *syncReceive
	// response retains the pinned local suffix while pages drain.
	response *syncResponse
	// control precedes response data at the next available writer handoff.
	control *SOSyncMessage
	// outgoing is the frame prepared for the next writer handoff.
	outgoing *SOSyncMessage
	// inFlight is the handed-off frame awaiting its writer result.
	inFlight *SOSyncMessage
	// terminal prevents further data admission while recovery notification drains.
	terminal error
}

// advance reads current authority, prepares output and handles one selected
// channel event. Only synchronize calls advance in production. Its worker
// channels retain the existing ownership. Authority without content admits,
// requests and imports, but is never advertised.
func (x *syncExchange) advance(
	ctx context.Context, le *logrus.Entry, sess *stream_packet.Session,
	states ccontainer.Watchable[*sobject.SOHeld], incoming <-chan syncIncoming,
	outbound chan<- syncOutgoing, sent <-chan error, changed <-chan struct{}, timer *time.Timer,
) error {
	// Controls precede response pages. A new head waits for the previous
	// acknowledgment.
	held := states.GetValue()
	current := held.GetState()
	if err := x.sync.authorizeParticipants(current, x.remoteID); err != nil {
		_ = sendAccessDenied(sess)
		return err
	}

	// Capture the accepted state and receipt together before pinning a new
	// head. Only content is advertised.
	var advertise *sobject.SOState
	if held.HasContent() {
		advertise = current
		if x.advertised == nil && x.outgoing == nil && x.inFlight == nil && x.control == nil && x.response == nil && current != x.lastAdvertised {
			state, position, err := x.sync.soHost.GetSyncSnapshot(ctx)
			if err != nil {
				return err
			}
			advertise, x.durability = state, position
		}
	}
	if err := x.prepareSend(advertise); err != nil {
		return err
	}

	// One timer covers both directions without extending the budget on each page.
	deadline := x.advertisementDeadline
	if x.receiving != nil {
		deadline = x.receiving.limitDeadline(deadline)
	}
	var expired <-chan time.Time
	if !deadline.IsZero() {
		timer.Reset(time.Until(deadline))
		expired = timer.C
	} else {
		timer.Stop()
	}
	var send chan<- syncOutgoing
	if x.outgoing != nil && x.inFlight == nil {
		send = outbound
	}

	// Wait for the next exchange event and update the exchange state.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-expired:
		return context.DeadlineExceeded
	case <-changed:
		// The next iteration reads the latest authoritative state.
	case send <- syncOutgoing{message: x.outgoing, durability: x.outgoingDurability()}:
		x.inFlight, x.outgoing = x.outgoing, nil
	case err := <-sent:
		// Complete a sent frame or drain the peer's denial response.
		if err != nil {
			return x.sync.drainDenial(ctx, incoming, x.remoteID, err)
		}
		if x.inFlight.GetRecoveryRequired() != nil {
			return x.terminal
		}
		x.inFlight = nil
	case <-x.receiving.retryDue():
		// Import the retained starved response again under the authority
		// this iteration checked.
		if err := x.acceptSnapshot(ctx, x.receiving.takeStarved()); err != nil {
			return err
		}
	case received := <-incoming:
		// Re-check authority and consume the received frame.
		if received.err != nil {
			if x.terminal != nil {
				return x.terminal
			}
			return received.err
		}
		current = states.GetValue().GetState()
		if err := x.sync.authorizeParticipants(current, x.remoteID); err != nil {
			_ = sendAccessDenied(sess)
			return err
		}
		if err := x.receive(ctx, le, current, received.message); err != nil {
			return err
		}
	}
	return nil
}

// prepareSend fills the next writer slot without replacing a queued or in-flight frame.
func (x *syncExchange) prepareSend(current *sobject.SOState) error {
	var err error
	if x.outgoing == nil && x.inFlight == nil {
		switch {
		case x.control != nil:
			x.outgoing, x.control = x.control, nil
		case x.response != nil:
			x.outgoing, err = x.response.nextMessage()
			if err != nil {
				return err
			}
			if x.outgoing.GetSnapshot() != nil {
				x.response = nil
			}
		case x.advertised == nil && current != nil && current != x.lastAdvertised && !current.EqualVT(x.lastAdvertised):
			x.revision++
			if x.revision == 0 {
				return errors.New("sync revision exhausted")
			}
			digest, err := x.sync.digest.get(current)
			if err != nil {
				return err
			}
			x.advertised, x.lastAdvertised = current, current
			x.advertisementDeadline = time.Now().Add(catchupTimeout)
			x.requested = false
			x.outgoing = &SOSyncMessage{Body: &SOSyncMessage_Head{Head: &SOSyncHead{
				Revision: x.revision, ConfigHash: bytes.Clone(current.GetConfig().GetConfigChainHash()),
				ConfigSeqno: current.GetConfig().GetConfigChainSeqno(), StateHash: digest,
			}}}
		}
	}
	return nil
}

// receive consumes one frame after the owner has checked current participant authority.
// Terminal recovery still observes explicit denials while discarding later data frames.
func (x *syncExchange) receive(ctx context.Context, le *logrus.Entry, current *sobject.SOState, message *SOSyncMessage) error {
	// Handle an explicit denial before any other body type.
	var err error
	if authorization, ok := message.GetBody().(*SOSyncMessage_Authorization); ok {
		return x.sync.handleDenial(x.remoteID, authorization.Authorization)
	}

	// Drain already-sent frames without admitting new data after recovery becomes terminal.
	if x.terminal != nil {
		return nil
	}

	// A retained starved response completed the receive, so no later data
	// frame may change what its retry imports.
	if x.receiving != nil && x.receiving.starved != nil {
		switch message.GetBody().(type) {
		case *SOSyncMessage_Branch, *SOSyncMessage_HistoryPage, *SOSyncMessage_Snapshot:
			return errors.Wrap(sobject.ErrConfigHistoryUnavailable, "peer sent data after its complete snapshot")
		}
	}

	// Consume the frame by its body type.
	switch body := message.GetBody().(type) {
	case *SOSyncMessage_Head:
		head := body.Head
		if len(head.GetConfigHash()) == 0 {
			return sobject.ErrConfigHistoryUnavailable
		}
		if head.GetRevision() <= x.remoteRevision || len(head.GetConfigHash()) > maxConfigHashSize ||
			len(head.GetStateHash()) != sha256.Size || x.receiving != nil || x.control != nil {
			return errors.New("invalid or overlapping sync head")
		}
		x.remoteRevision = head.GetRevision()
		x.sync.observer.PeerState(x.remoteID, bytes.Clone(head.GetStateHash()))
		digest, err := x.sync.digest.get(current)
		if err != nil {
			return err
		}
		if bytes.Equal(head.GetStateHash(), digest) {
			x.sync.observer.PeerRecovery(x.remoteID, false)
		}
		// Decline an equal state, or one behind the held config. A peer behind
		// the config first catches up from this side, then advertises its merged
		// state again.
		config := current.GetConfig()
		if bytes.Equal(head.GetStateHash(), digest) || head.GetConfigSeqno() < config.GetConfigChainSeqno() {
			x.control = syncAcknowledgment(head.GetRevision())
			return nil
		}

		// Pin the head and request the config history behind it. The floor
		// bounds the branch a diverged peer sends instead. The request offers
		// the records current holds, so the snapshot omits them.
		base := bytes.Clone(config.GetConfigChainHash())
		request := &SOSyncHistoryRequest{Revision: head.GetRevision(), BaseHash: base, FloorSeqno: x.sync.soHost.CheckpointFloor(ctx, current)}
		if err := offerHeld(current, request); err != nil {
			return err
		}
		var held *sobject.SOState
		if request.Held != nil {
			held = current
		}
		x.receiving = newSyncReceive(head, base, held)
		x.control = &SOSyncMessage{Body: &SOSyncMessage_HistoryRequest{HistoryRequest: request}}
	case *SOSyncMessage_HistoryRequest:
		request := body.HistoryRequest
		if x.advertised == nil || request.GetRevision() != x.revision || x.requested ||
			len(request.GetBaseHash()) == 0 || len(request.GetBaseHash()) > maxConfigHashSize {
			return errors.New("invalid or repeated sync request")
		}
		x.requested = true
		requestCtx, requestCancel := context.WithDeadline(ctx, x.advertisementDeadline)
		x.response, err = x.sync.prepareResponse(requestCtx, x.advertised, request)
		requestCancel()
		if err != nil {
			x.terminal = sobject.ErrConfigHistoryUnavailable
			if errors.Is(err, sobject.ErrStateTooLarge) {
				x.terminal = err
			}
			x.control = &SOSyncMessage{Body: &SOSyncMessage_RecoveryRequired{RecoveryRequired: &SOSyncRecoveryRequired{Revision: x.revision}}}
		}
	case *SOSyncMessage_Branch:
		if err := x.receiving.acceptBranch(body.Branch); err != nil {
			return err
		}
	case *SOSyncMessage_HistoryPage:
		if x.receiving == nil {
			return errors.New("unsolicited history page")
		}
		if err := x.receiving.appendPage(message); err != nil {
			if !errors.Is(err, sobject.ErrConfigHistoryUnavailable) {
				return err
			}
			x.terminal = err
			x.control = x.receiving.recoveryRequired()
		}
	case *SOSyncMessage_Snapshot:
		if x.receiving == nil || x.control != nil {
			return errors.Wrap(sobject.ErrConfigHistoryUnavailable, "peer did not use requested snapshot protocol")
		}
		return x.acceptSnapshot(ctx, body.Snapshot)
	case *SOSyncMessage_Ack:
		if x.advertised == nil || body.Ack.GetRevision() != x.revision || x.response != nil {
			return errors.New("invalid sync acknowledgment")
		}
		x.advertised = nil
		x.advertisementDeadline = time.Time{}
	case *SOSyncMessage_RecoveryRequired:
		matchesRequest := x.receiving != nil && x.receiving.matchesRecovery(body.RecoveryRequired)
		matchesAdvertisement := x.advertised != nil && body.RecoveryRequired.GetRevision() == x.revision
		if !matchesRequest && !matchesAdvertisement {
			return errors.New("unsolicited recovery response")
		}
		return sobject.ErrConfigHistoryUnavailable
	default:
		return errors.New("unexpected authenticated sync message")
	}
	return nil
}

// acceptSnapshot imports the pinned response and queues its acknowledgment.
// A starved import keeps the pin, the received suffix and the response, and
// schedules a retry instead of ending the exchange.
func (x *syncExchange) acceptSnapshot(ctx context.Context, snapshot *SOSyncSnapshot) error {
	// Import the response; retain it for a later retry when starved.
	ack, recovered, err := x.receiving.acceptResponse(ctx, x.sync, snapshot)
	if errors.Is(err, sobject.ErrPeerImportStarved) {
		x.receiving.scheduleRetry(snapshot)
		return nil
	}
	if err != nil {
		return err
	}

	// Acknowledge the accepted snapshot and clear the pinned receive.
	if x.receiving.retry != nil {
		x.receiving.retry.Stop()
	}
	if recovered {
		x.sync.observer.PeerRecovery(x.remoteID, false)
	}
	x.control = ack
	x.receiving = nil
	return nil
}

// writeMessages serializes frames under freshly observed participant authority.
// A head waits once for its pinned commit. Control frames and later pages
// share that completed fence; current authority is checked again after waiting.
// The caller owns state retention, outbound/result channels and transport closure.
// Cancellation interrupts channel waits. Closing transport releases a blocked
// write.
// Failures are reported once unless cancellation wins the result-channel wait.
func (s *SOSync) writeMessages(
	ctx context.Context,
	sess *stream_packet.Session,
	remoteID peer.ID,
	states ccontainer.Watchable[*sobject.SOHeld],
	outbound <-chan syncOutgoing,
	sent chan<- error,
) error {
	for {
		var outgoing syncOutgoing
		select {
		case outgoing = <-outbound:
		case <-ctx.Done():
			return ctx.Err()
		}
		// The frame captured its state before this wait, so the wait
		// covers that state.
		err := s.authorizeParticipants(states.GetValue().GetState(), remoteID)
		if err == nil {
			err = outgoing.durability.Wait(ctx)
			if err == nil {
				err = s.authorizeParticipants(states.GetValue().GetState(), remoteID)
			}
			if err == nil {
				err = sess.SendMsg(outgoing.message)
			}
		} else {
			_ = sendAccessDenied(sess)
		}
		select {
		case sent <- err:
		case <-ctx.Done():
			return ctx.Err()
		}
		if err != nil {
			return err
		}
	}
}

// syncAcknowledgment releases a peer's pinned snapshot without adding authority.
func syncAcknowledgment(revision uint64) *SOSyncMessage {
	return &SOSyncMessage{Body: &SOSyncMessage_Ack{Ack: &SOSyncAck{Revision: revision}}}
}

// prepareResponse reads a bounded suffix and serializes exactly the advertised
// state. When the held chain does not reach the requested base, the chains
// diverged, and the response carries the held branch above the requested
// floor so the requester can merge.
func (s *SOSync) prepareResponse(ctx context.Context, state *sobject.SOState, request *SOSyncHistoryRequest) (*syncResponse, error) {
	// Read the config history suffix, or the branch, and enforce its size budget.
	head := state.GetConfig().GetConfigChainHash()
	cursor := bytes.Clone(request.GetBaseHash())
	var branch *SOSyncBranch
	changes, err := s.soHost.ReadConfigHistory(ctx, request.GetBaseHash(), head)
	if errors.Is(err, sobject.ErrConfigHistoryUnavailable) {
		cursor, changes, err = s.soHost.ReadConfigBranch(ctx, head, request.GetFloorSeqno())
		branch = &SOSyncBranch{Revision: request.GetRevision(), Cursor: bytes.Clone(cursor)}
	}
	if err != nil {
		return nil, err
	}
	for _, change := range changes {
		if change.SizeVT()+256 > maxMessageSize {
			return nil, sobject.ErrConfigHistoryUnavailable
		}
	}

	// Invitations are local capabilities. Peers do not import them. The
	// records the receiver holds stay behind, referenced by index.
	snapshot := &SOSyncSnapshot{Revision: request.GetRevision(), BaseHash: bytes.Clone(request.GetBaseHash())}
	state = state.Clone()
	state.Invites = nil
	if err := omitRequestHeld(state, request, snapshot); err != nil {
		return nil, err
	}
	snapshot.SoState, err = state.MarshalVT()
	if err != nil {
		return nil, err
	}

	// Reject a snapshot that exceeds the frame budget.
	if size := (&SOSyncMessage{Body: &SOSyncMessage_Snapshot{Snapshot: snapshot}}).SizeVT(); size > maxMessageSize {
		return nil, errors.Wrapf(sobject.ErrStateTooLarge, "%d bytes", size)
	}

	// Return the response with its page cursor.
	return &syncResponse{revision: request.GetRevision(), cursor: cursor, branch: branch, changes: changes, snapshot: snapshot}, nil
}

// nextMessage emits the branch announcement, one causal page or the final
// snapshot without exceeding a frame budget.
func (r *syncResponse) nextMessage() (*SOSyncMessage, error) {
	// Announce a diverged chain first, and finish with the snapshot once
	// every page has been emitted.
	if r.branch != nil {
		branch := r.branch
		r.branch = nil
		return &SOSyncMessage{Body: &SOSyncMessage_Branch{Branch: branch}}, nil
	}
	if len(r.changes) == 0 {
		return &SOSyncMessage{Body: &SOSyncMessage_Snapshot{Snapshot: r.snapshot}}, nil
	}

	// Fill one page within the frame budget, advancing the cursor.
	page := &SOSyncHistoryPage{Revision: r.revision, Cursor: bytes.Clone(r.cursor)}
	message := &SOSyncMessage{Body: &SOSyncMessage_HistoryPage{HistoryPage: page}}
	for len(r.changes) != 0 && len(page.Changes) < maxHistoryPageEntries {
		page.Changes = append(page.Changes, r.changes[0])
		if message.SizeVT() > maxMessageSize {
			page.Changes = page.Changes[:len(page.Changes)-1]
			break
		}
		hash, err := sobject.HashSOConfigChange(r.changes[0])
		if err != nil {
			return nil, err
		}
		r.cursor = hash
		r.changes = r.changes[1:]
	}

	// Reject a change that cannot fit in any page.
	if len(page.Changes) == 0 {
		return nil, sobject.ErrConfigHistoryUnavailable
	}
	return message, nil
}

// importResponse imports a verified response candidate or merges its diverged branch.
func (s *SOSync) importResponse(ctx context.Context, state *sobject.SOState, branch []byte, changes []*sobject.SOConfigChange) error {
	if branch != nil {
		return s.soHost.MergePeerBranch(ctx, state, branch, changes, s.localObjectKey, s.validateSnapshotAccess)
	}
	return s.soHost.ImportPeerSnapshot(ctx, state, changes, s.localObjectPeerID, s.validateSnapshotAccess)
}

// stateDigest memoizes the sync digest of the most recent state it hashed.
// Watched states are immutable once published, so the pointer identifies the
// value, and the streams of one host share each digest.
type stateDigest struct {
	// mtx guards state and sum, and holds concurrent callers for one hash.
	mtx sync.Mutex
	// state is the last state hashed.
	state *sobject.SOState
	// sum is the digest of state. Callers must not modify it.
	sum []byte
}

// get returns the sync digest of state, hashing it only when it differs from
// the last state hashed.
func (d *stateDigest) get(state *sobject.SOState) ([]byte, error) {
	// Reuse the digest of the same state.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	if state != nil && state == d.state {
		return d.sum, nil
	}

	// Hash the new state and remember it.
	sum, err := syncStateHash(state)
	if err != nil {
		return nil, err
	}
	d.state, d.sum = state, sum
	return sum, nil
}

// StateHash returns the sync digest of state, the StateHash a peer advertises
// for it.
func StateHash(state *sobject.SOState) ([]byte, error) {
	return syncStateHash(state)
}

// syncStateHash detects unchanged content without treating the advertised digest as authority.
func syncStateHash(state *sobject.SOState) ([]byte, error) {
	// Require a resolvable configuration history for the digest.
	if len(state.GetConfig().GetConfigChainHash()) == 0 {
		return nil, sobject.ErrConfigHistoryUnavailable
	}

	// Strip local capabilities and hash the remaining state. The digest never
	// travels with the state, so a state larger than one frame still has one.
	state = state.Clone()
	state.Invites = nil
	data, err := state.MarshalVT()
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(data)
	return digest[:], nil
}

// responseObsolete permits declining a delayed response after the held config
// moved past it. A conflicting config at the same sequence still fails at the
// host boundary.
func (s *SOSync) responseObsolete(ctx context.Context, head *SOSyncHead) bool {
	current, err := s.soHost.GetHeldState(ctx)
	if err != nil {
		return false
	}
	return current.GetState().GetConfig().GetConfigChainSeqno() > head.GetConfigSeqno()
}

// syncOutgoing pairs a wire frame with its process-local advertisement fence.
type syncOutgoing struct {
	// message is the only value serialized on the transport.
	message *SOSyncMessage
	// durability is nonzero only for the first advertisement of a pinned state.
	durability kvtx.DurabilityPosition
}

// outgoingDurability returns the pinned fence only for its advertisement.
func (x *syncExchange) outgoingDurability() kvtx.DurabilityPosition {
	if x.outgoing.GetHead() != nil {
		return x.durability
	}
	return kvtx.DurabilityPosition{}
}
