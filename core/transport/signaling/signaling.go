// Package signaling serves authenticated signaling tickets and peer sockets.
package signaling

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/aperturerobotics/go-websocket"
	"github.com/aperturerobotics/starpc/srpc"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/transport/reqsig"
	"github.com/s4wave/spacewave/net/peer"
	signaling_rpc "github.com/s4wave/spacewave/net/signaling/rpc"
	signaling_rpc_frame "github.com/s4wave/spacewave/net/signaling/rpc/frame"
	signaling_server "github.com/s4wave/spacewave/net/signaling/rpc/server"
	"github.com/sirupsen/logrus"
)

// ticketLifetime is how long a ticket waits for its socket.
const ticketLifetime = 30 * time.Second

// maxMessage bounds one signaling message.
const maxMessage = 1 << 20

// peerKey identifies the ticket holder on its socket's RPC context.
type peerKey struct{}

// Admitted reports whether a peer holds a connection that admits it to
// signaling, such as a PC's device socket.
type Admitted func(ctx context.Context, pid peer.ID) bool

// ticket binds a ticket to the peer it was issued to.
type ticket struct {
	// peer is the ticket holder.
	peer peer.ID
	// expires is when the ticket stops admitting a socket.
	expires time.Time
}

// Signaling serves the signaling endpoints. A peer signs a ticket request
// with its key, so only keys already authenticated on a device socket or a
// signed-in peer socket are admitted. The service holds every peer's
// signaling socket, so the server that runs it decides how long exchanges
// survive.
type Signaling struct {
	// signingEnv separates request signatures from those of other services.
	signingEnv string
	// admitted admits peers that hold a connection elsewhere.
	admitted Admitted
	// mux serves the signaling RPCs on every socket.
	mux srpc.Mux
	// keys holds the signing keys admitted post-quantum peers uploaded, so
	// their requests name them by peer ID alone.
	keys *reqsig.KeyCache

	// mtx guards tickets and peers.
	mtx sync.Mutex
	// tickets holds each unused ticket by its token.
	tickets map[string]ticket
	// issued lists the tokens of tickets oldest first. Every ticket lives
	// ticketLifetime, so they expire in this order. A redeemed token stays
	// listed until it would have expired.
	issued []string
	// peers counts each key's open peer sockets.
	peers map[peer.ID]int
}

// New constructs the signaling service for the peers admitted reports, and
// for the peers holding a peer socket on it. signingEnv must match the
// transport client's request signing environment.
func New(le *logrus.Entry, admitted Admitted, signingEnv string) *Signaling {
	// Identify each socket's caller by the peer its ticket was issued to.
	// A fresh mux refuses no registration.
	server := signaling_server.NewServerWithIdentify(le, func(ctx context.Context) (peer.ID, error) {
		return ctx.Value(peerKey{}).(peer.ID), nil
	})
	mux := srpc.NewMux()
	_ = signaling_rpc.SRPCRegisterSignaling(mux, server)
	return &Signaling{
		signingEnv: signingEnv,
		admitted:   admitted,
		mux:        mux,
		keys:       reqsig.NewKeyCache(0),
		tickets:    make(map[string]ticket),
		peers:      make(map[peer.ID]int),
	}
}

// admits reports whether pid holds a peer socket here or a connection that
// admitted reports.
func (s *Signaling) admits(ctx context.Context, pid peer.ID) bool {
	return s.HoldsPeer(pid) || s.admitted(ctx, pid)
}

// HoldsPeer reports whether pid holds a peer socket here. A server that serves
// signaling beside this one asks it for a peer whose socket reached this one.
func (s *Signaling) HoldsPeer(pid peer.ID) bool {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.peers[pid] != 0
}

// ServeTicket issues a ticket to a connected peer that signed the request. A
// post-quantum peer may carry its PeerKeyBundle in a SignalTicketRequest body
// so headers stay under proxy limits without caching; older compact requests
// without a body bundle answer 401 peer_key_required so the signer uploads its
// bundle to ServeKeyBundle and sends once more. Any other refusal is 403,
// never 401, because the peer retries 403 and gives up on 401: a desktop asks
// for its ticket before its device socket finishes connecting.
func (s *Signaling) ServeTicket(w http.ResponseWriter, r *http.Request) {
	// Accept only a signed request from an admitted peer.
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	pid, err := verifyTicketRequest(r, time.Now(), s.signingEnv, s.keys)
	if err != nil {
		refuseSigned(w, err)
		return
	}
	if !s.admits(r.Context(), pid) {
		http.Error(w, "Connect this PC first", http.StatusForbidden)
		return
	}

	// Issue a random single-use token.
	var token [24]byte
	if _, err := rand.Read(token[:]); err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	encoded := base64.RawURLEncoding.EncodeToString(token[:])
	s.addTicket(encoded, pid, time.Now())

	// Answer in the binary form the peer decodes.
	data, err := (&api.SignalTicketResponse{Token: encoded}).MarshalVT()
	if err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(data)
}

// addTicket records a ticket issued to pid at now and drops the expired ones.
// Each ticket is listed and dropped once, so a burst of requests costs the same
// however many tickets are live.
func (s *Signaling) addTicket(token string, pid peer.ID, now time.Time) {
	// Drop the redeemed and expired tokens at the front of the issue order.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	for len(s.issued) != 0 {
		oldest, ok := s.tickets[s.issued[0]]
		if ok && !now.After(oldest.expires) {
			break
		}
		delete(s.tickets, s.issued[0])
		s.issued[0] = ""
		s.issued = s.issued[1:]
	}

	// List the new ticket last.
	s.tickets[token] = ticket{peer: pid, expires: now.Add(ticketLifetime)}
	s.issued = append(s.issued, token)
}

// ServeSocket redeems a ticket and serves its holder's signaling RPCs until
// the socket closes.
func (s *Signaling) ServeSocket(w http.ResponseWriter, r *http.Request) {
	// Redeem the ticket once.
	token := r.URL.Query().Get("tk")
	s.mtx.Lock()
	issued, ok := s.tickets[token]
	delete(s.tickets, token)
	s.mtx.Unlock()
	if !ok || time.Now().After(issued.expires) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	// Serve the holder's RPCs, one frame per message, until either side closes.
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxMessage)
	ctx, cancel := context.WithCancel(context.WithValue(r.Context(), peerKey{}, issued.peer))
	defer cancel()
	frames := signaling_rpc_frame.NewConn(ctx, conn)
	_ = frames.ReadPump(signaling_rpc_frame.NewServerAccept(ctx, s.mux))
}

// ServePeer admits the peer that signed r to signaling until its socket
// closes. The caller has checked the request's sign-in. The sign-in ties the
// key to an account. ServeKeyBundle caches only an admitted peer's key, so a
// post-quantum peer opening its first peer socket sends its key headers.
func (s *Signaling) ServePeer(w http.ResponseWriter, r *http.Request) {
	// Accept only a socket the peer's key signed.
	pid, err := VerifyRequest(r, time.Now(), s.signingEnv, s.keys)
	if err != nil {
		refuseSigned(w, err)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()

	// Count the key admitted while the socket is open.
	s.mtx.Lock()
	s.peers[pid]++
	s.mtx.Unlock()
	defer func() {
		s.mtx.Lock()
		defer s.mtx.Unlock()
		if s.peers[pid]--; s.peers[pid] == 0 {
			delete(s.peers, pid)
		}
	}()

	// Answer the peer's pings until either side closes.
	<-conn.CloseRead(r.Context()).Done()
}

// ServeKeyBundle caches the signing key a post-quantum peer uploads to
// reqsig.PeerKeyBundlePath after a peer_key_required refusal. Mount it at
// that path under the signaling base URL. It admits only a peer that admits
// reports, as ServeTicket does, so a stranger can neither fill nor churn the
// cache. A refusal is 403 or 400, never 401, so the uploading transport
// retries rather than giving up. Each upload costs up to two signature
// verifications and, once verified, one admission check.
func (s *Signaling) ServeKeyBundle(w http.ResponseWriter, r *http.Request) {
	// Read the bounded upload body.
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, reqsig.PeerKeyBundleBodyLimit+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "read body")
		return
	}
	if len(body) > reqsig.PeerKeyBundleBodyLimit {
		writeError(w, http.StatusRequestEntityTooLarge, "bad_request", "body too large")
		return
	}

	// Require the bundle to hash to the signer's peer ID and to have signed
	// the upload.
	key, err := reqsig.VerifyUpload(r, body, s.signingEnv, time.Now())
	if errors.Is(err, reqsig.ErrInvalidKeyBundle) {
		writeError(w, http.StatusBadRequest, reqsig.CodeInvalidKeyBundle, err.Error())
		return
	}
	if err != nil {
		refuseSigned(w, err)
		return
	}

	// Cache the key of an admitted peer only.
	if !s.admits(r.Context(), key.PeerID()) {
		writeError(w, http.StatusForbidden, "not_admitted", "Connect this PC first")
		return
	}
	if err := s.keys.Admit(key); err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	data, err := (&api.PutPeerKeyBundleResponse{}).MarshalVT()
	if err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(data)
}

// refuseSigned answers a signed request that failed verification. A request
// signed at a time out of range says so, since its signer's clock is wrong
// rather than its key. The Date header gives the signer the server's time. A
// post-quantum peer whose key the cache lacks gets 401 peer_key_required.
func refuseSigned(w http.ResponseWriter, err error) {
	if errors.Is(err, reqsig.ErrPeerKeyRequired) {
		writeError(w, http.StatusUnauthorized, reqsig.CodePeerKeyRequired, err.Error())
		return
	}
	if errors.Is(err, reqsig.ErrTimeOutOfRange) {
		http.Error(w, "Request time is out of range", http.StatusForbidden)
		return
	}
	http.Error(w, "Forbidden", http.StatusForbidden)
}

// writeError writes a JSON ErrorResponse, the form the signing clients
// parse.
func writeError(w http.ResponseWriter, status int, code, message string) {
	// Encode the refusal as JSON and write it with its status.
	data, _ := (&api.ErrorResponse{Code: code, Message: message}).MarshalJSON()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// verifyTicketRequest verifies a POST /api/signal/ticket request, accepting an
// optional SignalTicketRequest body carrying the signer's PeerKeyBundle so a
// post-quantum peer does not need a prior key upload.
func verifyTicketRequest(r *http.Request, now time.Time, signingEnv string, keys *reqsig.KeyCache) (peer.ID, error) {
	// Read the bounded ticket request body and decode any optional key bundle.
	body, err := io.ReadAll(io.LimitReader(r.Body, reqsig.PeerKeyBundleBodyLimit+1))
	if err != nil {
		return "", err
	}
	if len(body) > reqsig.PeerKeyBundleBodyLimit {
		return "", reqsig.ErrInvalidKeyBundle
	}
	var bundle *peer.PeerKeyBundle
	if len(body) > 0 {
		req := &api.SignalTicketRequest{}
		if err := req.UnmarshalVT(body); err != nil {
			return "", reqsig.ErrInvalidKeyBundle
		}
		bundle = req.GetKeyBundle()
	}

	// Verify the signature under the body bundle or the cached/header/inline key.
	pid, err := keys.VerifyWithBodyBundle(r, body, signingEnv, now, bundle)
	if errors.Is(err, reqsig.ErrPeerKeyRequired) && !signedNear(r, now) {
		return "", reqsig.ErrTimeOutOfRange
	}
	return pid, err
}

// VerifyRequest returns the peer whose key signed r at a time near now, in
// the request signing form peers use for the configured service. It reads at
// most 4096 bytes of the body. A post-quantum peer sending no key headers
// resolves through keys, and one keys lacks returns reqsig.ErrPeerKeyRequired.
// A miss signed at a time out of range returns reqsig.ErrTimeOutOfRange
// instead, so the signer corrects its clock before it uploads its key.
func VerifyRequest(r *http.Request, now time.Time, signingEnv string, keys *reqsig.KeyCache) (peer.ID, error) {
	// Read the small body these routes take, then verify the signature over it.
	body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		return "", err
	}
	pid, err := keys.Verify(r, body, signingEnv, now)

	// Report a miss from a wrong clock as the clock, which the signer repairs
	// from the Date header before its upload would be refused for the same.
	if errors.Is(err, reqsig.ErrPeerKeyRequired) && !signedNear(r, now) {
		return "", reqsig.ErrTimeOutOfRange
	}
	return pid, err
}

// signedNear reports whether r's X-Timestamp is within reqsig.ClockSkew of
// now.
func signedNear(r *http.Request, now time.Time) bool {
	// Compare the claimed signing time with the server's clock.
	timestamp, err := strconv.ParseInt(r.Header.Get("X-Timestamp"), 10, 64)
	if err != nil {
		return false
	}
	skew := now.Sub(time.UnixMilli(timestamp))
	return skew <= reqsig.ClockSkew && skew >= -reqsig.ClockSkew
}
