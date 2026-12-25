package sobject_sync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_stateindex "github.com/s4wave/spacewave/core/sobject/stateindex"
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

// stagingIdleTimeout is how long an object's staged pieces outlive the last
// transfer that left its fetch slot without importing. It covers a quick
// reconnect, and bounds how long an abandoned transfer pins up to
// MaxStateBytes.
const stagingIdleTimeout = 2 * time.Minute

// closeGrace bounds how long a failed write waits for frames the peer sent before closing.
const closeGrace = 250 * time.Millisecond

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
	// fetch fetches the advertised state's pieces under TransferProtocolID,
	// and is nil under SyncProtocolID, whose snapshot carries the state.
	fetch *pieceFetch
	// starved is the complete candidate whose import concurrent local writes
	// starved. It is retained with the pin until retry fires, or nil.
	starved *sobject.SOState
	// starvedRetries counts scheduled retries of starved and sets the backoff.
	starvedRetries int
	// retry fires when starved is due to be imported again.
	retry *time.Timer
}

// newSyncReceive pins the request floor, offered state and original catch-up deadline.
func newSyncReceive(head *SOSyncHead, base []byte, held *sobject.SOState) *syncReceive {
	return &syncReceive{head: head, base: base, cursor: base, deadline: time.Now().Add(catchupTimeout), held: held}
}

// acceptResponse imports candidate, the state that completes the pinned
// receive, and prepares its acknowledgment.
func (r *syncReceive) acceptResponse(ctx context.Context, s *SOSync, candidate *sobject.SOState) (*SOSyncMessage, bool, error) {
	// Include validation and host persistence in the original request budget.
	requestCtx, requestCancel := context.WithDeadline(ctx, r.deadline)
	err := r.importCandidate(requestCtx, s, candidate)
	requestCancel()
	if err != nil {
		return nil, false, err
	}

	// Recheck obsolescence with the stream context after the bounded import.
	recovered := !s.responseObsolete(ctx, r.head)
	return syncAcknowledgment(r.head.GetRevision()), recovered, nil
}

// scheduleRetry retains a starved candidate and arms its jittered, capped
// backoff. The peer's pin stays in place because no acknowledgment is sent,
// and the receive's catch-up deadline still bounds the whole request, since
// the peer holds its pin only that long.
func (r *syncReceive) scheduleRetry(candidate *sobject.SOState) {
	// Wait the shared starved-import backoff for this retry.
	delay := sobject.StarvedRetryDelay(r.starvedRetries)
	r.starvedRetries++

	// Retain the candidate and arm the retry.
	r.starved = candidate
	if r.retry == nil {
		r.retry = time.NewTimer(delay)
	} else {
		r.retry.Reset(delay)
	}
}

// retryDue returns the channel that fires when a starved candidate is due,
// or nil while none is retained. A nil receive has none.
func (r *syncReceive) retryDue() <-chan time.Time {
	if r == nil || r.starved == nil {
		return nil
	}
	return r.retry.C
}

// takeStarved returns the retained starved candidate and clears it.
func (r *syncReceive) takeStarved() *sobject.SOState {
	candidate := r.starved
	r.starved = nil
	return candidate
}

// fetched reports whether a transfer under TransferProtocolID has every
// piece and the history reached the pinned head, so its candidate is
// complete.
func (r *syncReceive) fetched() bool {
	return r.fetch != nil && r.fetch.done() && bytes.Equal(r.cursor, r.head.GetConfigHash())
}

// release drops the pieces the transfer fetched, once its candidate was
// imported, declined or refused.
func (r *syncReceive) release() {
	if r.fetch != nil {
		r.fetch.release()
	}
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

// snapshotCandidate checks that a snapshot under SyncProtocolID completes
// the pinned request, and returns the state it carries, with the held
// records put back and checked against the advertised digest.
func (r *syncReceive) snapshotCandidate(snapshot *SOSyncSnapshot) (*sobject.SOState, error) {
	// Verify the snapshot completes the requested history.
	if snapshot.GetRevision() != r.head.GetRevision() || !bytes.Equal(snapshot.GetBaseHash(), r.base) || !bytes.Equal(r.cursor, r.head.GetConfigHash()) {
		return nil, errors.New("snapshot does not complete requested history")
	}

	// Put back the held records and check the rebuilt state against the
	// advertised digest, which covers its encoding.
	state := &sobject.SOState{}
	if err := state.UnmarshalVT(snapshot.GetSoState()); err != nil {
		return nil, err
	}
	if err := restoreRequestHeld(state, r.held, snapshot); err != nil {
		return nil, err
	}
	data, err := state.MarshalVT()
	if err != nil {
		return nil, err
	}
	if digest := sha256.Sum256(data); !bytes.Equal(digest[:], r.head.GetStateHash()) {
		return nil, errors.New("snapshot differs from advertised content digest")
	}
	return state, nil
}

// importCandidate imports a candidate that completes the pinned request
// through the host's atomic import boundary. A candidate is untrusted: its
// content matches the advertised digest or descriptor, which grants no
// authority, and the host verifies it from held authority.
func (r *syncReceive) importCandidate(ctx context.Context, s *SOSync, state *sobject.SOState) error {
	// Decline a response the local state already surpassed.
	if s.responseObsolete(ctx, r.head) {
		return nil
	}

	// Verify the candidate matches the pinned advertisement, then import it
	// or merge its diverged branch.
	if state.GetConfig().GetConfigChainSeqno() != r.head.GetConfigSeqno() || !bytes.Equal(state.GetConfig().GetConfigChainHash(), r.head.GetConfigHash()) {
		return errors.New("snapshot differs from pinned advertisement")
	}
	err := s.importResponse(ctx, state, r.branch, r.changes)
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
	// snapshot completes the response after all history pages under
	// SyncProtocolID, and is nil under TransferProtocolID, whose receiver
	// fetches the state's pieces instead.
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

// drainClose prefers the terminal frame the peer sent before closing, a
// denial or a recovery notice, over the write failure its close caused. The
// peer closes as soon as either frame is delivered, so this side's next write
// can fail while the frame waits in incoming. The reader delivers frames in
// order, so frames received before the close precede its terminal error.
// Returns writeErr when no terminal frame arrives within closeGrace.
func (x *syncExchange) drainClose(ctx context.Context, incoming <-chan syncIncoming, writeErr error) error {
	timer := time.NewTimer(closeGrace)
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
			switch body := received.message.GetBody().(type) {
			case *SOSyncMessage_Authorization:
				return x.sync.handleDenial(x.remoteID, body.Authorization)
			case *SOSyncMessage_RecoveryRequired:
				if x.solicitedRecovery(body.RecoveryRequired) {
					return sobject.ErrConfigHistoryUnavailable
				}
			}
		}
	}
}

// solicitedRecovery reports whether recovery answers this side's pinned
// request or declines its pinned advertisement.
func (x *syncExchange) solicitedRecovery(recovery *SOSyncRecoveryRequired) bool {
	return (x.receiving != nil && x.receiving.matchesRecovery(recovery)) ||
		(x.advertised != nil && recovery.GetRevision() == x.revision)
}

// synchronize owns head negotiation, bounded catch-up and continuing state
// updates. One reader and one writer make simultaneous catch-up safe on
// unbuffered transports. Only this loop owns requests and cursors. Every
// worker is joined before return.
func (s *SOSync) synchronize(ctx context.Context, le *logrus.Entry, sess *stream_packet.Session, remoteID peer.ID, transfer bool) error {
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
	x := &syncExchange{sync: s, remoteID: remoteID, transfer: transfer}
	defer x.leaveSlot()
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
	// transfer selects TransferProtocolID over SyncProtocolID.
	transfer bool
	// advertised pins the local checkpoint until its acknowledgment.
	advertised *sobject.SOState
	// durability is the pinned commit prefix, attached only to its first head.
	durability kvtx.DurabilityPosition
	// lastAdvertised suppresses repeated advertisement of an unchanged checkpoint.
	lastAdvertised *sobject.SOState
	// full reports whether the last snapshot taken left out held operations.
	full bool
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
	// waiting is the remote head this side pinned under TransferProtocolID
	// and fetches once it holds its SOSync's fetch slot, or nil.
	waiting *SOSyncHead
	// waitDeadline is the catch-up deadline of waiting, which the transfer
	// keeps once it starts.
	waitDeadline time.Time
	// fetching reports whether this exchange holds its SOSync's fetch slot.
	fetching bool
	// response retains the pinned local suffix while pages drain.
	response *syncResponse
	// serve serves the pieces of the pinned advertisement under
	// TransferProtocolID, and is nil otherwise.
	serve *pieceServe
	// control precedes response data at the next available writer handoff.
	control *SOSyncMessage
	// outgoing is the frame prepared for the next writer handoff.
	outgoing *SOSyncMessage
	// inFlight is the handed-off frame awaiting its writer result.
	inFlight *SOSyncMessage
	// terminal prevents further data admission while recovery notification drains.
	terminal error
}

// logFull warns when the snapshot sent starts to leave out operations of held,
// the state this side held just before it took the snapshot, and notes when a
// snapshot carries them all again. It skips a pair with different checkpoints,
// whose operation counts do not compare.
func (x *syncExchange) logFull(le *logrus.Entry, held, sent *sobject.SOState) {
	// Report only a change.
	full := len(sent.GetOps()) < len(held.GetOps())
	if full == x.full || !bytes.Equal(held.GetCheckpoint().GetInner(), sent.GetCheckpoint().GetInner()) {
		return
	}
	x.full = full

	// Name how many operations the peer does and does not get.
	le = le.WithField("held-operations", len(held.GetOps())).WithField("sent-operations", len(sent.GetOps()))
	if full {
		le.Warn("sync snapshot is full; the peer gets the other operations after a checkpoint")
		return
	}
	le.Info("sync snapshot carries every operation again")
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
			state, position, err := x.sync.soHost.GetSyncSnapshot(ctx, x.transfer)
			if err != nil {
				return err
			}
			advertise, x.durability = state, position
			x.logFull(le, current, state)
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
	if x.waiting != nil && (deadline.IsZero() || x.waitDeadline.Before(deadline)) {
		deadline = x.waitDeadline
	}

	// Arm the timer for that deadline, or stop it when nothing is due.
	var expired <-chan time.Time
	if !deadline.IsZero() {
		timer.Reset(time.Until(deadline))
		expired = timer.C
	} else {
		timer.Stop()
	}

	// Enable a send only with no frame in flight, and the fetch slot only for
	// a waiting head with no control frame pending.
	var send chan<- syncOutgoing
	if x.outgoing != nil && x.inFlight == nil {
		send = outbound
	}
	var acquire chan<- struct{}
	if x.waiting != nil && x.control == nil {
		acquire = x.sync.fetchSlot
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
		// Complete a sent frame, or prefer the peer's terminal frame over the
		// write failure its close caused.
		if err != nil {
			return x.drainClose(ctx, incoming, err)
		}
		if x.inFlight.GetRecoveryRequired() != nil {
			return x.terminal
		}
		x.inFlight = nil
	case acquire <- struct{}{}:
		// Fetch the waiting head against the state held now. The slot frees
		// only after the previous holder's import commits, and select may
		// pick this case before changed, so current read above can predate
		// that commit: read it again.
		x.fetching = true
		x.sync.holdStaging()
		if err := x.startTransfer(ctx, states.GetValue().GetState()); err != nil {
			return err
		}
	case <-x.receiving.retryDue():
		// Import the retained starved candidate again under the authority
		// this iteration checked.
		if err := x.acceptCandidate(ctx, x.receiving.takeStarved()); err != nil {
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

// prepareSend fills the next writer slot without replacing a queued or
// in-flight frame. Controls go first, then response pages, then the pieces
// the peer requested, then this side's piece requests, then a new head.
func (x *syncExchange) prepareSend(current *sobject.SOState) error {
	// Keep a queued or in-flight frame, and send a control first.
	if x.outgoing != nil || x.inFlight != nil {
		return nil
	}
	if x.control != nil {
		x.outgoing, x.control = x.control, nil
		return nil
	}

	// Drain the response, which ends with the snapshot under SyncProtocolID
	// and with its last page under TransferProtocolID.
	var err error
	if x.response != nil {
		x.outgoing, err = x.response.nextMessage()
		if err != nil {
			return err
		}
		if x.outgoing == nil || x.outgoing.GetSnapshot() != nil || x.response.drained() {
			x.response = nil
		}
		if x.outgoing != nil {
			return nil
		}
	}

	// Serve a requested piece, then request a lacking one.
	if x.serve != nil {
		if x.outgoing, err = x.serve.next(); x.outgoing != nil || err != nil {
			return err
		}
	}
	if x.receiving != nil && x.receiving.fetch != nil && x.receiving.starved == nil {
		if x.outgoing = x.receiving.fetch.nextRequest(); x.outgoing != nil {
			return nil
		}
	}

	// Advertise a changed state once the previous head was acknowledged.
	if x.advertised != nil || current == nil || current == x.lastAdvertised || current.EqualVT(x.lastAdvertised) {
		return nil
	}
	return x.advertise(current)
}

// advertise pins current and queues its head. Under TransferProtocolID it
// also pins current's index, which names the pieces the peer may request.
func (x *syncExchange) advertise(current *sobject.SOState) error {
	// Name the state by its digest or its index descriptor.
	x.revision++
	if x.revision == 0 {
		return errors.New("sync revision exhausted")
	}
	stateHash, err := x.stateHash(current)
	if err != nil {
		return err
	}
	if x.transfer {
		index, err := x.sync.stateIndex(current)
		if err != nil {
			return err
		}
		x.serve = &pieceServe{revision: x.revision, index: index}
	}

	// Pin the state and queue its head.
	x.advertised, x.lastAdvertised = current, current
	x.advertisementDeadline = time.Now().Add(catchupTimeout)
	x.requested = false
	x.outgoing = &SOSyncMessage{Body: &SOSyncMessage_Head{Head: &SOSyncHead{
		Revision: x.revision, ConfigHash: bytes.Clone(current.GetConfig().GetConfigChainHash()),
		ConfigSeqno: current.GetConfig().GetConfigChainSeqno(), StateHash: stateHash,
	}}}
	return nil
}

// stateHash returns the hash a head names state by: the sync digest under
// SyncProtocolID, and the index descriptor's hash under TransferProtocolID.
func (x *syncExchange) stateHash(state *sobject.SOState) ([]byte, error) {
	// Name the state by its digest under SyncProtocolID, else by its index.
	if !x.transfer {
		return x.sync.digest.get(state, func(_ []byte, state *sobject.SOState) ([]byte, error) { return syncStateHash(state) })
	}
	index, err := x.sync.stateIndex(state)
	if err != nil {
		return nil, err
	}
	root := index.Root()
	return root[:], nil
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
		case *SOSyncMessage_Branch, *SOSyncMessage_HistoryPage, *SOSyncMessage_Snapshot, *SOSyncMessage_Piece:
			return errors.Wrap(sobject.ErrConfigHistoryUnavailable, "peer sent data after its complete snapshot")
		}
	}

	// A head waiting for the fetch slot has no request out, so no data
	// answers it yet.
	if x.waiting != nil {
		switch message.GetBody().(type) {
		case *SOSyncMessage_Branch, *SOSyncMessage_HistoryPage, *SOSyncMessage_Piece:
			return errors.New("sync data before its request")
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
			len(head.GetStateHash()) != sha256.Size || x.receiving != nil || x.waiting != nil || x.control != nil {
			return errors.New("invalid or overlapping sync head")
		}
		x.remoteRevision = head.GetRevision()
		x.sync.observer.PeerState(x.remoteID, bytes.Clone(head.GetStateHash()))
		if declined, err := x.decline(current, head); declined || err != nil {
			return err
		}

		// Under TransferProtocolID, pin the head until this side holds the
		// fetch slot, which admits one transfer per object at a time.
		if x.transfer {
			x.waiting, x.waitDeadline = head, time.Now().Add(catchupTimeout)
			return nil
		}

		// Pin the head and request the config history behind it. The
		// request offers the records current holds, so the snapshot omits
		// them.
		base, request := x.historyRequest(ctx, current, head)
		index, err := x.sync.stateIndex(current)
		if err != nil {
			return err
		}
		offerHeld(index, request)
		var held *sobject.SOState
		if request.Held.SizeVT() != 0 {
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
		x.response, err = x.sync.prepareResponse(requestCtx, x.advertised, request, !x.transfer)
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
		return x.completeTransfer(ctx)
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
			return nil
		}
		return x.completeTransfer(ctx)
	case *SOSyncMessage_Snapshot:
		if x.receiving == nil || x.transfer || x.control != nil {
			return errors.Wrap(sobject.ErrConfigHistoryUnavailable, "peer did not use requested snapshot protocol")
		}
		candidate, err := x.receiving.snapshotCandidate(body.Snapshot)
		if err != nil {
			return err
		}
		return x.acceptCandidate(ctx, candidate)
	case *SOSyncMessage_PieceRequest:
		if x.serve == nil || !x.requested {
			return errors.New("unsolicited piece request")
		}
		return x.serve.request(body.PieceRequest)
	case *SOSyncMessage_Piece:
		if x.receiving == nil || x.receiving.fetch == nil {
			return errors.New("unsolicited piece")
		}
		if err := x.receiving.fetch.receive(body.Piece); err != nil {
			return err
		}
		return x.completeTransfer(ctx)
	case *SOSyncMessage_Ack:
		if x.advertised == nil || body.Ack.GetRevision() != x.revision || x.response != nil {
			return errors.New("invalid sync acknowledgment")
		}
		x.advertised, x.serve = nil, nil
		x.advertisementDeadline = time.Time{}
	case *SOSyncMessage_RecoveryRequired:
		if !x.solicitedRecovery(body.RecoveryRequired) {
			return errors.New("unsolicited recovery response")
		}
		return sobject.ErrConfigHistoryUnavailable
	default:
		return errors.New("unexpected authenticated sync message")
	}
	return nil
}

// decline acknowledges head without a request when current already holds its
// state, or when head is behind the held config: a peer behind the config
// first catches up from this side, then advertises its merged state again.
// It reports whether it declined.
func (x *syncExchange) decline(current *sobject.SOState, head *SOSyncHead) (bool, error) {
	// Compare the advertised digest with the held state's.
	digest, err := x.stateHash(current)
	if err != nil {
		return false, err
	}
	equal := bytes.Equal(head.GetStateHash(), digest)
	if equal {
		x.sync.observer.PeerRecovery(x.remoteID, false)
	}

	// Acknowledge an equal or older state.
	if !equal && head.GetConfigSeqno() >= current.GetConfig().GetConfigChainSeqno() {
		return false, nil
	}
	x.control = syncAcknowledgment(head.GetRevision())
	return true, nil
}

// historyRequest requests the config history behind head from current's
// config. The floor bounds the branch a diverged peer sends instead. It
// returns the base the history extends.
func (x *syncExchange) historyRequest(ctx context.Context, current *sobject.SOState, head *SOSyncHead) ([]byte, *SOSyncHistoryRequest) {
	base := bytes.Clone(current.GetConfig().GetConfigChainHash())
	return base, &SOSyncHistoryRequest{Revision: head.GetRevision(), BaseHash: base, FloorSeqno: x.sync.soHost.CheckpointFloor(ctx, current)}
}

// startTransfer starts fetching the waiting head under TransferProtocolID
// once this side holds the fetch slot, against current, the state held now.
// Another transfer may have committed the head's state while it waited, so it
// declines again first. A state whose pieces are all held or staged, with no
// history to fetch, imports at once without a request.
func (x *syncExchange) startTransfer(ctx context.Context, current *sobject.SOState) error {
	// Take the waiting head, and decline it if current caught up.
	head, deadline := x.waiting, x.waitDeadline
	x.waiting, x.waitDeadline = nil, time.Time{}
	if declined, err := x.decline(current, head); declined || err != nil {
		x.leaveSlot()
		return err
	}

	// Walk the advertised state against current's index, within the head's
	// original deadline.
	base, request := x.historyRequest(ctx, current, head)
	held, err := x.sync.stateIndex(current)
	if err != nil {
		return err
	}
	fetch, err := newPieceFetch(head.GetRevision(), head.GetStateHash(), held, x.sync.staging)
	if err != nil {
		return err
	}
	x.receiving = newSyncReceive(head, base, nil)
	x.receiving.deadline = deadline
	x.receiving.fetch = fetch

	// Note the transfer for diagnostics.
	x.sync.le.WithField("remote-peer", x.remoteID.String()).WithField("revision", head.GetRevision()).
		Debug("fetching shared object state in pieces")

	// Request the history, or import a state already complete.
	if x.receiving.fetched() {
		return x.completeTransfer(ctx)
	}
	x.control = &SOSyncMessage{Body: &SOSyncMessage_HistoryRequest{HistoryRequest: request}}
	return nil
}

// completeTransfer imports the candidate of a transfer under
// TransferProtocolID once it has every piece and the history reached the
// pinned head, and does nothing before then.
func (x *syncExchange) completeTransfer(ctx context.Context) error {
	if !x.receiving.fetched() {
		return nil
	}
	candidate, err := x.receiving.fetch.assemble()
	if err != nil {
		x.release()
		return err
	}
	return x.acceptCandidate(ctx, candidate)
}

// acceptCandidate imports the candidate completing the pinned response and
// queues its acknowledgment. A starved import keeps the pin, the received
// suffix, the candidate and the fetched pieces, and schedules a retry instead
// of ending the exchange. Any other result drops the fetched pieces.
func (x *syncExchange) acceptCandidate(ctx context.Context, candidate *sobject.SOState) error {
	// Import the candidate; retain it for a later retry when starved.
	ack, recovered, err := x.receiving.acceptResponse(ctx, x.sync, candidate)
	if errors.Is(err, sobject.ErrPeerImportStarved) {
		x.receiving.scheduleRetry(candidate)
		return nil
	}
	x.release()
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

// release drops the pieces the receive fetched and leaves the fetch slot,
// once its candidate was imported, declined or refused.
func (x *syncExchange) release() {
	x.receiving.release()
	x.leaveSlot()
}

// leaveSlot returns the fetch slot when this exchange holds it. A transfer
// whose stream ends leaves the slot with its pieces still staged, until the
// slot stays free for stagingIdle.
func (x *syncExchange) leaveSlot() {
	if x.fetching {
		x.sync.expireStaging()
		<-x.sync.fetchSlot
		x.fetching = false
	}
}

// holdStaging keeps the staged pieces while the caller holds the fetch slot.
// An expiry already running may still drop them; a Walk keeps every piece it
// read, so that costs only pieces it had not read yet.
func (s *SOSync) holdStaging() {
	if s.stagingExpiry != nil {
		s.stagingExpiry.Stop()
	}
}

// expireStaging drops every staged piece once stagingIdle passes unless a
// transfer takes the fetch slot first. The caller holds the slot.
func (s *SOSync) expireStaging() {
	if s.stagingExpiry == nil {
		s.stagingExpiry = time.AfterFunc(s.stagingIdle, s.dropStaging)
		return
	}
	s.stagingExpiry.Reset(s.stagingIdle)
}

// dropStaging drops every staged piece.
func (s *SOSync) dropStaging() {
	s.staging.Retain(func(sobject_stateindex.Hash) bool { return false })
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
func (s *SOSync) prepareResponse(ctx context.Context, state *sobject.SOState, request *SOSyncHistoryRequest, snapshot bool) (*syncResponse, error) {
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

	// Under TransferProtocolID the receiver fetches the state's pieces, so the
	// response ends with its last page.
	response := &syncResponse{revision: request.GetRevision(), cursor: cursor, branch: branch, changes: changes}
	if !snapshot {
		return response, nil
	}

	// Invitations are local capabilities. Peers do not import them. The
	// records the receiver holds stay behind, referenced by index.
	response.snapshot = &SOSyncSnapshot{Revision: request.GetRevision(), BaseHash: bytes.Clone(request.GetBaseHash())}
	whole := *state
	whole.Invites = nil
	omitted := whole
	if held := request.GetHeld(); held.SizeVT() != 0 {
		index, err := s.stateIndex(state)
		if err != nil {
			return nil, err
		}
		response.snapshot.Restore = omitRequestHeld(&omitted, index, held)
	}
	response.snapshot.SoState, err = omitted.MarshalVT()
	if err != nil {
		return nil, err
	}

	// Send the whole state when the runs that put the omitted records back
	// take as many bytes as the records: a run is larger than a small record.
	if response.snapshot.Restore.SizeVT() != 0 && len(response.snapshot.SoState)+response.snapshot.Restore.SizeVT() >= whole.SizeVT() {
		response.snapshot.Restore = nil
		response.snapshot.SoState, err = whole.MarshalVT()
		if err != nil {
			return nil, err
		}
	}

	// Reject a snapshot that exceeds the frame budget.
	if size := (&SOSyncMessage{Body: &SOSyncMessage_Snapshot{Snapshot: response.snapshot}}).SizeVT(); size > maxMessageSize {
		return nil, errors.Wrapf(sobject.ErrStateTooLarge, "%d bytes", size)
	}
	return response, nil
}

// nextMessage emits the branch announcement, one causal page or the final
// snapshot without exceeding a frame budget. It returns nil once a response
// without a snapshot emitted its last page.
func (r *syncResponse) nextMessage() (*SOSyncMessage, error) {
	// Announce a diverged chain first, and finish with the snapshot, if any,
	// once every page has been emitted.
	if r.branch != nil {
		branch := r.branch
		r.branch = nil
		return &SOSyncMessage{Body: &SOSyncMessage_Branch{Branch: branch}}, nil
	}
	if len(r.changes) == 0 {
		if r.snapshot == nil {
			return nil, nil
		}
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

// drained reports whether a response without a snapshot emitted its last
// message, so the acknowledgment may follow it at once.
func (r *syncResponse) drained() bool {
	return r.branch == nil && len(r.changes) == 0 && r.snapshot == nil
}

// importResponse imports a verified response candidate or merges its diverged branch.
func (s *SOSync) importResponse(ctx context.Context, state *sobject.SOState, branch []byte, changes []*sobject.SOConfigChange) error {
	if branch != nil {
		return s.soHost.MergePeerBranch(ctx, state, branch, changes, s.localObjectKey, s.validateSnapshotAccess)
	}
	return s.soHost.ImportPeerSnapshot(ctx, state, changes, s.localObjectPeerID, s.validateSnapshotAccess)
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
	shared := *state
	shared.Invites = nil
	data, err := shared.MarshalVT()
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
