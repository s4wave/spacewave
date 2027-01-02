//go:build !js && !wasip1

package proxy_quic

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"net"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/quic-go/quic-go"
	"github.com/s4wave/spacewave/net/crypto"
	p2ptls "github.com/s4wave/spacewave/net/crypto/tls"
	"github.com/s4wave/spacewave/net/peer"
)

// streamOpenTimeout bounds how long an accepted QUIC peer has to open its
// initial bidirectional SRPC stream before being dropped.
const streamOpenTimeout = 5 * time.Second

// Listener accepts direct Bifrost p2p-TLS QUIC connections for RuntimeTarget
// clients and presents each connection's first bidirectional stream as a net.Conn.
// Each handshake constructs a fresh TLS config via GetConfigForClient so multiple
// connections and reconnects never reuse a closed p2ptls verification channel.
type Listener struct {
	// listener is the underlying quic-go UDP listener.
	listener *quic.Listener
	// peerID is the authenticated Bifrost PeerID of this listener.
	peerID peer.ID
	// accepted buffers ready stream connections accepted concurrently.
	accepted chan net.Conn
	// stopCancel stops the background accept loop on Close.
	stopCancel context.CancelFunc
	// closeOnce ensures Close runs once.
	closeOnce sync.Once
}

// Listen opens a Bifrost p2p-TLS QUIC listener on listenAddr using privKey
// (or an ephemeral Ed25519 key when privKey is nil). When allowedPeers is
// non-empty, only peers whose authenticated certificate matches an entry in
// allowedPeers are permitted to complete the TLS handshake.
func Listen(listenAddr string, privKey crypto.PrivKey, allowedPeers ...peer.ID) (*Listener, error) {
	// Generate an ephemeral key when callers do not supply a persistent identity.
	if privKey == nil {
		var err error
		privKey, _, err = crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			return nil, errors.Wrap(err, "generate quic listener key")
		}
	}
	peerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return nil, errors.Wrap(err, "derive quic listener peer id")
	}

	// Build a reusable p2p-TLS identity and per-handshake GetConfigForClient hook.
	identity, err := p2ptls.NewIdentity(privKey)
	if err != nil {
		return nil, errors.Wrap(err, "create p2p-tls listener identity")
	}
	allowed := make(map[peer.ID]struct{}, len(allowedPeers))
	for _, id := range allowedPeers {
		if id != "" {
			allowed[id] = struct{}{}
		}
	}
	tlsConf := buildServerTLSConfig(identity, allowed)

	// Bind the QUIC listener on UDP and start the non-blocking accept loop.
	quicConf := &quic.Config{
		HandshakeIdleTimeout: 5 * time.Second,
		MaxIdleTimeout:       30 * time.Second,
		KeepAlivePeriod:      10 * time.Second,
	}
	lis, err := quic.ListenAddr(listenAddr, tlsConf, quicConf)
	if err != nil {
		return nil, errors.Wrapf(err, "listen quic on %q", listenAddr)
	}
	loopCtx, stopCancel := context.WithCancel(context.Background())
	out := &Listener{
		listener:   lis,
		peerID:     peerID,
		accepted:   make(chan net.Conn, 32),
		stopCancel: stopCancel,
	}
	go out.acceptLoop(loopCtx)
	return out, nil
}

// buildServerTLSConfig returns a TLS config that constructs a fresh per-client
// p2p-TLS verification config on every handshake and optionally enforces allowed.
func buildServerTLSConfig(identity *p2ptls.Identity, allowed map[peer.ID]struct{}) *tls.Config {
	// Construct a fresh single-use p2ptls config inside GetConfigForClient.
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		NextProtos: []string{ALPN},
		GetConfigForClient: func(_ *tls.ClientHelloInfo) (*tls.Config, error) {
			// Allocate a fresh single-use p2ptls config and optionally layer allowlist verification.
			perConn, _ := identity.ConfigForPeer("")
			perConn.NextProtos = []string{ALPN}
			if len(allowed) == 0 {
				return perConn, nil
			}
			baseVerify := perConn.VerifyConnection
			perConn.VerifyConnection = func(cs tls.ConnectionState) error {
				if err := baseVerify(cs); err != nil {
					return err
				}
				return verifyAllowedPeer(cs, allowed)
			}
			return perConn, nil
		},
	}
}

// verifyAllowedPeer confirms the authenticated client certificate matches allowed.
func verifyAllowedPeer(cs tls.ConnectionState, allowed map[peer.ID]struct{}) error {
	// Extract the client's signed public key and check membership in allowed.
	pubKey, bundle, err := p2ptls.PubKeyAndBundleFromCertChain(cs.PeerCertificates)
	if err != nil {
		return err
	}
	for id := range allowed {
		if id.MatchesPublicKey(pubKey) || (bundle != nil && id.MatchesBundle(bundle)) {
			return nil
		}
	}
	return errors.New("quic client peer is not in authorized peer allowlist")
}

// acceptLoop accepts QUIC sessions concurrently so one peer stalling before
// opening its initial stream never blocks Accept for other peers.
func (l *Listener) acceptLoop(ctx context.Context) {
	// Wait for every per-connection goroutine before closing l.accepted so no
	// sender panics on a closed channel, then close any unconsumed connections.
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		close(l.accepted)
		for conn := range l.accepted {
			_ = conn.Close()
		}
	}()
	for {
		qconn, err := l.listener.Accept(ctx)
		if err != nil {
			return
		}
		wg.Add(1)
		go func(c *quic.Conn) {
			// Release the WaitGroup slot when this stream handshake finishes.
			defer wg.Done()

			// Bound initial stream arrival so a stalled peer cannot hold resources.
			streamCtx, cancel := context.WithTimeout(ctx, streamOpenTimeout)
			defer cancel()
			stream, streamErr := c.AcceptStream(streamCtx)
			if streamErr != nil {
				_ = c.CloseWithError(0, "initial stream timeout")
				return
			}
			conn := &streamConn{qconn: c, stream: stream}
			select {
			case l.accepted <- conn:
			case <-ctx.Done():
				_ = conn.Close()
			}
		}(qconn)
	}
}

// Addr returns the bound UDP listener address.
func (l *Listener) Addr() net.Addr { return l.listener.Addr() }

// PeerID returns the listener's Bifrost PeerID.
func (l *Listener) PeerID() peer.ID { return l.peerID }

// Accept waits for the next QUIC client connection and its initial bidirectional stream.
func (l *Listener) Accept(ctx context.Context) (net.Conn, error) {
	// Wait for either the next accepted stream or context/listener shutdown.
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case conn, ok := <-l.accepted:
		if !ok {
			return nil, net.ErrClosed
		}
		return conn, nil
	}
}

// Close closes the underlying QUIC listener and stops accepting new streams.
func (l *Listener) Close() error {
	var err error
	l.closeOnce.Do(func() {
		l.stopCancel()
		err = l.listener.Close()
	})
	return err
}
