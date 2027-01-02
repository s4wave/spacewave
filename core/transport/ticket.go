package transport

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"time"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/transport/reqsig"
	bifrost_crypto "github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// signalTicketTimeout bounds one signaling ticket HTTP exchange.
const signalTicketTimeout = 15 * time.Second

// maxSignalTicketSize bounds the ticket response the peer reads.
const maxSignalTicketSize = 64 * 1024

// errSignalTicketUnauthorized matches a ticket refusal the peer gives up on.
var errSignalTicketUnauthorized = errors.New("signal ticket unauthorized")

// signalTicketHTTPError is a ticket request the server answered without a
// ticket.
type signalTicketHTTPError struct {
	statusCode int
}

// Error reports the refusal's HTTP status.
func (e *signalTicketHTTPError) Error() string {
	return "signal ticket: HTTP " + strconv.Itoa(e.statusCode)
}

// StatusCode returns the refusal's HTTP status.
func (e *signalTicketHTTPError) StatusCode() int {
	return e.statusCode
}

// Is matches errSignalTicketUnauthorized for a 401 refusal.
func (e *signalTicketHTTPError) Is(target error) bool {
	return e.statusCode == http.StatusUnauthorized && target == errSignalTicketUnauthorized
}

// signalURL joins a signaling endpoint path to its relative or absolute base.
func signalURL(baseURL, endpoint string) (*url.URL, error) {
	// Resolve the signaling endpoint path against its configured base URL.
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	u.Path = path.Join(u.Path, endpoint)
	u.RawPath = ""
	return u, nil
}

// signalWebSocketURL builds a signaling WebSocket URL with an encoded ticket.
func signalWebSocketURL(baseURL, ticket string) (string, error) {
	// Build the WebSocket endpoint and encode its authorization ticket.
	u, err := signalURL(baseURL, "/api/signal/ws")
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	}
	query := u.Query()
	query.Set("tk", ticket)
	u.RawQuery = query.Encode()
	return u.String(), nil
}

// acquireSignalTicket POSTs to /signal/ticket with entity-signed headers
// and returns a JWT token for WebSocket authentication. It signs at clock's
// time and learns the server's time from each answer. A request refused while
// the clocks disagreed is signed again once, at the server's time. A
// post-quantum peer uploads its key bundle through uploads when the server
// does not hold its key.
func acquireSignalTicket(
	ctx context.Context,
	baseURL string,
	priv bifrost_crypto.PrivKey,
	pid peer.ID,
	envPfx string,
	clock *serverClock,
	uploads *reqsig.KeyUploader,
) (string, error) {
	// Resolve the signal ticket and key upload endpoints.
	ticketURL, err := signalURL(baseURL, "/api/signal/ticket")
	if err != nil {
		return "", err
	}
	keyURL, err := signalURL(baseURL, reqsig.PeerKeyBundlePath)
	if err != nil {
		return "", err
	}

	// Bound the ticket HTTP exchange so a stalled connection cannot block reconnect.
	reqCtx, reqCancel := context.WithTimeout(ctx, signalTicketTimeout)
	defer reqCancel()
	post := func() (*http.Response, error) {
		return postSignalTicket(reqCtx, ticketURL.String(), keyURL.String(), priv, pid, envPfx, clock, uploads)
	}
	resp, err := post()
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	// A refusal that corrected the clock is signed again at the server's time.
	if resp.StatusCode == http.StatusForbidden && clock.observe(resp) {
		resp.Body.Close()
		resp, err = post()
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
	}
	clock.observe(resp)

	// Require a successful HTTP response before decoding the signal ticket.
	if resp.StatusCode != http.StatusOK {
		return "", &signalTicketHTTPError{statusCode: resp.StatusCode}
	}

	// Decode the binary signal ticket response and require its token.
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSignalTicketSize+1))
	if err != nil {
		return "", errors.Wrap(err, "read signal ticket response")
	}
	if len(data) > maxSignalTicketSize {
		return "", errors.Errorf("signal ticket response exceeds %d bytes", maxSignalTicketSize)
	}
	var result api.SignalTicketResponse
	if err := result.UnmarshalVT(data); err != nil {
		return "", errors.Wrap(err, "decode signal ticket response")
	}
	if result.GetToken() == "" {
		return "", errors.New("signal ticket: empty token")
	}

	return result.GetToken(), nil
}

// postSignalTicket sends one ticket request signed at clock's time. A
// post-quantum peer carries its key bundle in the SignalTicketRequest body so
// headers stay under proxy limits even without a server-side key cache entry;
// against an older server that answers peer_key_required, it falls back to
// uploading to keyURL and sending once more.
func postSignalTicket(
	ctx context.Context,
	ticketURL string,
	keyURL string,
	priv bifrost_crypto.PrivKey,
	pid peer.ID,
	envPfx string,
	clock *serverClock,
	uploads *reqsig.KeyUploader,
) (*http.Response, error) {
	// Carry a post-quantum key bundle in the body when the key has one.
	var body []byte
	var bodyReader io.Reader
	if bundle := reqsig.KeyBundle(priv); bundle != nil {
		var err error
		body, err = (&api.SignalTicketRequest{KeyBundle: bundle}).MarshalVT()
		if err != nil {
			return nil, errors.Wrap(err, "marshal signal ticket request")
		}
		bodyReader = bytes.NewReader(body)
	}

	// Build the request for a binary ticket.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ticketURL, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/octet-stream")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/octet-stream")
	}

	// Authenticate the ticket request with the session peer signature.
	resp, err := doSignedHTTPRequestAt(http.DefaultClient, uploads, keyURL, req, body, priv, pid, envPfx, clock.now)
	if err != nil {
		return nil, errors.Wrap(err, "post signal ticket")
	}
	return resp, nil
}
