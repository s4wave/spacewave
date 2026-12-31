package duetbridge

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/cmd/internal/matrixroom"
	"github.com/s4wave/spacewave/net/peer"
)

// maxBodyBytes bounds a request body. A text of MaxTextBytes whose every byte
// is escaped as six characters fits.
const maxBodyBytes = 6*duetmail.MaxTextBytes + 4096

// apiError is an error answer to the client.
type apiError struct {
	// status is the HTTP status code.
	status int
	// code is one of the duetmail error codes.
	code string
	// message explains the error to a person.
	message string
}

// Error returns the message.
func (e *apiError) Error() string { return e.message }

// servePairRequest opens a pairing request for the key that signed r.
func (b *Bridge) servePairRequest(w http.ResponseWriter, r *http.Request) {
	// Limit the requests before spending work on a signature.
	if !b.pairLimit.allow(b.clientAddr(r)) {
		b.writeError(w, &apiError{http.StatusTooManyRequests, duetmail.CodeRateLimited, "too many pairing requests, try again in 10 minutes"})
		return
	}
	id, _, err := b.verifySigner(w, r)
	if err != nil {
		b.writeError(w, err)
		return
	}

	// Open the request and return its code.
	req, err := b.pairing.request(id)
	if errors.Is(err, errPairFull) {
		err = &apiError{http.StatusTooManyRequests, duetmail.CodeRateLimited, err.Error()}
	}
	if err != nil {
		b.writeError(w, err)
		return
	}
	writePairStatus(w, &duetmail.PairStatus{Status: req.status, Code: req.code, ExpiresAt: req.expiresAt})
}

// servePairStatus waits for the decision on the signer's pairing request.
func (b *Bridge) servePairStatus(w http.ResponseWriter, r *http.Request) {
	// Check the signer and take one of the places for waiting requests.
	id, _, err := b.verifySigner(w, r)
	if err != nil {
		b.writeError(w, err)
		return
	}
	ctx, release, err := startWait(r, b.pairWaits)
	if err != nil {
		b.writeError(w, err)
		return
	}
	defer release()

	// Answer once the request is decided or the wait is over.
	for {
		status, changed, err := b.pairStatus(id)
		if err != nil {
			b.writeError(w, err)
			return
		}
		if status.Status != duetmail.PairPending || ctx.Err() != nil {
			writePairStatus(w, status)
			return
		}
		select {
		case <-ctx.Done():
		case <-changed:
		}
	}
}

// pairStatus returns the state of id's pairing request and a channel that
// closes when it may have changed.
func (b *Bridge) pairStatus(id peer.ID) (*duetmail.PairStatus, <-chan struct{}, error) {
	// Report a request that waits or was turned down.
	req, ok, changed := b.pairing.get(id)
	if ok && req.status != duetmail.PairApproved {
		return &duetmail.PairStatus{Status: req.status, Code: req.code, ExpiresAt: req.expiresAt}, changed, nil
	}

	// Report a paired key, which outlives its request.
	key, paired, _ := b.keys.get(id)
	if !paired {
		return nil, nil, &apiError{http.StatusNotFound, duetmail.CodeNoRequest, "no pairing request is waiting for this key"}
	}
	return &duetmail.PairStatus{Status: duetmail.PairApproved, ExpiresAt: key.expiresAt}, changed, nil
}

// serveMessages returns the messages after a cursor, waiting for one when
// there is none.
func (b *Bridge) serveMessages(w http.ResponseWriter, r *http.Request) {
	// Check the key and take one of the places for waiting requests.
	id, _, err := b.verifyPaired(w, r)
	if err != nil {
		b.writeError(w, err)
		return
	}
	ctx, release, err := startWait(r, b.messageWaits)
	if err != nil {
		b.writeError(w, err)
		return
	}
	defer release()

	// Check the key again each time, since it may be revoked during the wait.
	for {
		_, paired, keysChanged := b.keys.get(id)
		if !paired {
			b.writeError(w, errNotPaired)
			return
		}
		batch, mailChanged, err := b.mailbox.read(r.URL.Query().Get("after"))
		if err != nil {
			b.writeError(w, &apiError{http.StatusBadRequest, duetmail.CodeBadRequest, err.Error()})
			return
		}
		if len(batch.Messages) != 0 || ctx.Err() != nil {
			batch.Connected = b.connected.Load()
			data, err := batch.MarshalJSON()
			if err != nil {
				b.writeError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, data)
			return
		}
		select {
		case <-ctx.Done():
		case <-keysChanged:
		case <-mailChanged:
		}
	}
}

// serveSend sends one text to the room.
func (b *Bridge) serveSend(w http.ResponseWriter, r *http.Request) {
	// Read the text and the ID that makes a repeat safe.
	id, v, err := b.verifyPaired(w, r)
	if err != nil {
		b.writeError(w, err)
		return
	}
	clientMsgID, text := duetmail.String(v, "client_msg_id"), duetmail.String(v, "text")
	if clientMsgID == "" || len(clientMsgID) > duetmail.MaxClientMsgIDBytes || text == "" || !utf8.ValidString(text) {
		b.writeError(w, &apiError{http.StatusBadRequest, duetmail.CodeBadRequest, "want a client_msg_id of up to 128 bytes and a UTF-8 text"})
		return
	}
	if len(text) > duetmail.MaxTextBytes {
		b.writeError(w, &apiError{http.StatusRequestEntityTooLarge, duetmail.CodeTooLarge, "the text is over 60000 bytes"})
		return
	}

	// Send it once. The send goes on when the client disconnects, so that its
	// outcome is saved for the repeat.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 45*time.Second)
	defer cancel()
	eventID, repeat, err := b.sent.send(ctx, id, clientMsgID, text, func(ctx context.Context, txnID string) (string, error) {
		return b.matrix.SendText(ctx, b.conf.Room, txnID, text)
	})
	if err != nil {
		b.writeError(w, sendError(err))
		return
	}

	// Return the event.
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("client_msg_id", arena.NewString(clientMsgID))
	obj.Set("event_id", arena.NewString(eventID))
	obj.Set("repeat", duetmail.Bool(&arena, repeat))
	writeJSON(w, http.StatusOK, obj.MarshalTo(nil))
}

// sendError picks the answer for a failed send.
func sendError(err error) error {
	// Report the failures that a repeat of the same request cannot fix.
	if errors.Is(err, errSendConflict) {
		return &apiError{http.StatusConflict, duetmail.CodeConflict, err.Error()}
	}
	var status *matrixroom.StatusError
	if errors.As(err, &status) && status.Status == http.StatusRequestEntityTooLarge {
		return &apiError{http.StatusRequestEntityTooLarge, duetmail.CodeTooLarge, "the homeserver refused the text as too large"}
	}
	return err
}

// serveAck saves the client's read position.
func (b *Bridge) serveAck(w http.ResponseWriter, r *http.Request) {
	// Save the position.
	_, v, err := b.verifyPaired(w, r)
	if err != nil {
		b.writeError(w, err)
		return
	}
	cursor, err := b.mailbox.ack(duetmail.String(v, "cursor"))
	if errors.Is(err, errBadCursor) {
		err = &apiError{http.StatusBadRequest, duetmail.CodeBadRequest, err.Error()}
	}
	if err != nil {
		b.writeError(w, err)
		return
	}

	// Return the saved position, which may be ahead of the one asked for.
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("cursor", arena.NewString(cursor))
	writeJSON(w, http.StatusOK, obj.MarshalTo(nil))
}

// errNotPaired answers a key that is unknown, revoked or expired.
var errNotPaired = &apiError{http.StatusUnauthorized, duetmail.CodeNotPaired, "this key is not paired, or was revoked or expired"}

// verifyPaired checks that a paired key signed r, that r is new, and returns
// the key's peer ID with the parsed body.
func (b *Bridge) verifyPaired(w http.ResponseWriter, r *http.Request) (peer.ID, *fastjson.Value, error) {
	// Refuse an unknown key before reading the body.
	auth, err := duetmail.ParseAuth(r)
	if err != nil {
		return "", nil, &apiError{http.StatusUnauthorized, duetmail.CodeBadSignature, err.Error()}
	}
	if _, ok, _ := b.keys.get(auth.Peer); !ok {
		return "", nil, errNotPaired
	}

	// Check the signature, then use up the nonce. In this order only a paired
	// key can fill the replay window.
	v, err := b.verifyRequest(w, r, auth)
	if err != nil {
		return "", nil, err
	}
	err = b.replay.accept(auth)
	if errors.Is(err, errReplayed) {
		err = &apiError{http.StatusUnauthorized, duetmail.CodeReplayed, err.Error()}
	}
	if errors.Is(err, errReplayFull) {
		err = &apiError{http.StatusTooManyRequests, duetmail.CodeRateLimited, err.Error()}
	}
	return auth.Peer, v, err
}

// verifySigner checks that r carries a signature by the key it names, which
// need not be paired. A repeat within a minute is accepted, because these
// requests change nothing but the signer's own pairing request.
func (b *Bridge) verifySigner(w http.ResponseWriter, r *http.Request) (peer.ID, *fastjson.Value, error) {
	auth, err := duetmail.ParseAuth(r)
	if err != nil {
		return "", nil, &apiError{http.StatusUnauthorized, duetmail.CodeBadSignature, err.Error()}
	}
	v, err := b.verifyRequest(w, r, auth)
	return auth.Peer, v, err
}

// verifyRequest checks the time and the signature of auth and parses the body,
// which is nil for a request without one.
func (b *Bridge) verifyRequest(w http.ResponseWriter, r *http.Request, auth *duetmail.Auth) (*fastjson.Value, error) {
	// Check the time first, since it costs nothing.
	if !auth.InTime(b.clock()) {
		return nil, &apiError{http.StatusUnauthorized, duetmail.CodeBadTime, "the signing time is over a minute from the server's time, " + duetmail.FormatTime(b.clock())}
	}

	// Check the signature over the exact body.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		return nil, &apiError{http.StatusRequestEntityTooLarge, duetmail.CodeTooLarge, "the request body is too large or was cut short"}
	}
	if err := auth.Verify(r, body, b.audience); err != nil {
		return nil, &apiError{http.StatusUnauthorized, duetmail.CodeBadSignature, err.Error()}
	}

	// Parse the body only now that its sender is known.
	if len(body) == 0 {
		return nil, nil
	}
	var parser fastjson.Parser
	v, err := parser.ParseBytes(body)
	if err != nil {
		return nil, &apiError{http.StatusBadRequest, duetmail.CodeBadRequest, "the request body is not valid JSON"}
	}
	return v, nil
}

// startWait reads the wait parameter of r and takes a place in slots. The
// returned context ends when the wait is over or the client disconnects.
func startWait(r *http.Request, slots chan struct{}) (context.Context, func(), error) {
	// Read the wait in seconds, holding it to the longest allowed.
	var wait time.Duration
	if raw := r.URL.Query().Get("wait"); raw != "" {
		seconds, err := strconv.ParseUint(raw, 10, 16)
		if err != nil {
			return nil, nil, &apiError{http.StatusBadRequest, duetmail.CodeBadRequest, "wait must be a number of seconds"}
		}
		wait = min(time.Duration(seconds)*time.Second, duetmail.MaxWait)
	}

	// Take a place, or ask the client to come back.
	select {
	case slots <- struct{}{}:
	default:
		return nil, nil, &apiError{http.StatusServiceUnavailable, duetmail.CodeUnavailable, "too many requests are waiting"}
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	return ctx, func() {
		cancel()
		<-slots
	}, nil
}

// writePairStatus answers with the state of a pairing request.
func writePairStatus(w http.ResponseWriter, s *duetmail.PairStatus) {
	// Encode every field, so the client can rely on each one.
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("status", arena.NewString(s.Status))
	obj.Set("code", arena.NewString(s.Code))
	obj.Set("expires_at", arena.NewString(duetmail.FormatTime(s.ExpiresAt)))
	writeJSON(w, http.StatusOK, obj.MarshalTo(nil))
}

// writeError answers with err. It logs an unexpected error and tells the
// client only that the bridge could not do it now.
func (b *Bridge) writeError(w http.ResponseWriter, err error) {
	// Hide the cause of an error that is not meant for the client.
	var answer *apiError
	if !errors.As(err, &answer) {
		b.le.WithError(err).Warn("a client request failed")
		answer = &apiError{http.StatusServiceUnavailable, duetmail.CodeUnavailable, "the bridge could not do this now"}
	}

	// Write the code and the message.
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("error", arena.NewString(answer.code))
	obj.Set("message", arena.NewString(answer.message))
	writeJSON(w, answer.status, obj.MarshalTo(nil))
}

// writeJSON writes one JSON answer.
func writeJSON(w http.ResponseWriter, status int, data []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n')) //nolint:gosec // The answer is JSON and sent with nosniff.
}
