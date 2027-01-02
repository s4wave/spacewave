package pairing

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/core/transport/reqsig"
	"github.com/s4wave/spacewave/net/httpclient"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
)

// Relay supplies the configured code and signaling service as one signing scope.
type Relay struct {
	// URL is the base URL that serves the /api/pair routes.
	URL string
	// SigningEnvPrefix scopes request signatures to the relay's environment.
	SigningEnvPrefix string
	// Client performs relay requests. A nil Client uses http.DefaultClient.
	Client *http.Client
}

// client returns the HTTP client for relay requests.
func (r Relay) client() *http.Client {
	if r.Client != nil {
		return r.Client
	}
	return http.DefaultClient
}

// GenerateCode publishes a code after the Session transport is ready to accept
// an authenticated peer. Local and cloud accounts use the same relay contract.
func (e *Engine) GenerateCode(ctx context.Context, relay Relay) (string, error) {
	// Replace any active attempt and ready the Session transport.
	e.Clear()
	st, err := e.transport(ctx, relay)
	if err != nil {
		return "", err
	}

	// Draw the code from uppercase letters and digits.
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	code := make([]byte, 8)
	for i := range code {
		index, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		code[i] = alphabet[index.Int64()]
	}

	// Register the code with a request signed by this Session peer. A post-quantum
	// peer carries its key bundle in the body so headers stay under proxy limits
	// without requiring a server-side key cache entry.
	body, err := (&api.PairingRequest{
		Code:      string(code),
		PeerId:    e.peerID.String(),
		KeyBundle: reqsig.KeyBundle(e.key),
	}).MarshalVT()
	if err != nil {
		return "", err
	}
	endpoint, err := url.JoinPath(relay.URL, "/api/pair")
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}

	// Sign and send the registration request to the relay.
	req.Header.Set("Content-Type", "application/octet-stream")
	keyURL, err := url.JoinPath(relay.URL, reqsig.PeerKeyBundlePath)
	if err != nil {
		return "", err
	}
	resp, err := transport.DoSignedHTTPRequest(relay.client(), &e.keyUploads, keyURL, req, body, e.key, e.peerID, relay.SigningEnvPrefix)
	if err != nil {
		return "", errors.Wrap(err, "register pairing code")
	}
	defer httpclient.DrainAndCloseResponseBody(resp)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return "", errors.Errorf("pairing code registration failed: HTTP %d", resp.StatusCode)
	}

	// Wait for the peer that resolves the code until the last client that
	// could resolve it has had its connect window.
	parentCtx, active := e.begin(true, true, "", string(code), "", StatusCodeGenerated)
	go e.runRelay(parentCtx, active, st, codeLifetime+connectTimeout)
	return string(code), nil
}

// CompletePeer links to the peer that registered a code and retains the link
// through enrollment. The caller resolved the code, so the relay is used only
// for signaling. Label identifies this client on the other client's approval
// screen and in that client's Session list. An empty label uses the machine
// name.
func (e *Engine) CompletePeer(ctx context.Context, relay Relay, remotePeer peer.ID, offerCurrent bool, label string) error {
	// Replace any active attempt and ready the Session transport.
	e.Clear()
	st, err := e.transport(ctx, relay)
	if err != nil {
		return err
	}

	// Hold the link in the background until the exchange ends.
	parentCtx, active := e.begin(false, offerCurrent, label, "", remotePeer, StatusWaitingForPeer)
	go e.runRelay(parentCtx, active, st, connectTimeout)
	return nil
}

// runRelay keeps link establishment and solicitation on one transport
// lifetime. The other client must open the pairing stream within wait; the
// exchange that follows keeps its own bounds.
func (e *Engine) runRelay(ctx context.Context, active *attempt, st *transport.SessionTransport, wait time.Duration) {
	// Cancel the attempt's transport work when its captured bus generation stops.
	err := st.WithChildBus(ctx, func(ctx context.Context, b bus.Bus) error {
		// Bound the wait for the other client on the captured bus lifetime.
		connectCtx, cancelConnect := context.WithTimeout(ctx, wait)
		defer cancelConnect()

		// The receiving client first connects to the peer that registered the
		// code, and later accepts the pairing stream from that peer alone.
		var expected peer.ID
		if !active.offering {
			expected = active.snapshot.RemotePeerID
			_, release, err := link.EstablishLinkWithPeerEx(connectCtx, b, e.peerID, expected, false)
			if err != nil {
				return connectError(connectCtx, err)
			}
			defer release()
			e.update(active, func(a *attempt) { a.snapshot.Status = StatusPeerConnected })
		}

		// Solicit on the same captured bus even if the Session replaces its transport.
		return connectError(connectCtx, e.runSolicit(ctx, connectCtx, active, b, expected))
	})

	// Publish a connect deadline as a timeout and any other end as a failure.
	if err != nil {
		status := StatusFailed
		if errors.Is(err, ErrConnectTimeout) {
			status = StatusConnectionTimeout
		}
		e.fail(active, status, err)
	}
}

// ErrConnectTimeout is returned when the other client does not open the
// pairing stream before the connect deadline.
var ErrConnectTimeout = errors.New("the other device did not connect in time")

// connectError reports a connect-phase error as ErrConnectTimeout when the
// connect deadline ended the wait.
func connectError(connectCtx context.Context, err error) error {
	if err != nil && errors.Is(connectCtx.Err(), context.DeadlineExceeded) {
		return ErrConnectTimeout
	}
	return err
}

// maxRelayResponseBytes caps the response body read from a pairing relay.
const maxRelayResponseBytes = 1 << 20

// ResolveCode consumes a code at the relay and returns the peer that
// registered it. The relay deletes the code, so a code resolves once.
func ResolveCode(ctx context.Context, relay Relay, code string) (peer.ID, error) {
	// Fetch the registration for the code.
	endpoint, err := url.JoinPath(relay.URL, "/api/pair", code)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	resp, err := relay.client().Do(req)
	if err != nil {
		return "", errors.Wrap(err, "resolve pairing code")
	}
	defer httpclient.DrainAndCloseResponseBody(resp)
	if resp.StatusCode != http.StatusOK {
		return "", errors.Errorf("pairing code lookup failed: HTTP %d", resp.StatusCode)
	}

	// Read the bounded response body and parse the registering peer.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRelayResponseBytes+1))
	if err != nil {
		return "", err
	}
	if len(body) > maxRelayResponseBytes {
		return "", errors.New("pairing code response exceeds maximum size")
	}
	response := &api.PairingResponse{}
	if err := response.UnmarshalVT(body); err != nil {
		return "", err
	}
	remotePeer, err := peer.ParsePeerID(response.GetPeerId())
	return remotePeer, err
}
