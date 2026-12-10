//go:build !js && !wasip1

// Package proxy_quic provides direct Bifrost p2p-TLS QUIC dialing and listening
// for Spacewave LAN RuntimeTarget connections.
package proxy_quic

import (
	"context"
	"crypto/rand"
	"net"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/quic-go/quic-go"
	"github.com/s4wave/spacewave/net/crypto"
	p2ptls "github.com/s4wave/spacewave/net/crypto/tls"
	"github.com/s4wave/spacewave/net/peer"
)

// ALPN identifies direct Spacewave RuntimeTarget QUIC connections.
const ALPN = "spacewave-runtime-quic"

// Dial dials a remote Spacewave daemon at host:port over direct LAN QUIC
// authenticated with Bifrost p2p-TLS using an ephemeral client identity.
func Dial(ctx context.Context, host, expectedPeerID string) (net.Conn, error) {
	return DialWithKey(ctx, host, expectedPeerID, nil)
}

// DialWithKey dials a remote Spacewave daemon at host:port over direct LAN QUIC
// authenticated with Bifrost p2p-TLS. When expectedPeerID is non-empty, the
// server certificate must match expectedPeerID. When privKey is nil, an
// ephemeral Ed25519 key is generated for the connection.
func DialWithKey(ctx context.Context, host, expectedPeerID string, privKey crypto.PrivKey) (net.Conn, error) {
	// Validate host and optional expected server peer identity.
	if host == "" {
		return nil, errors.New("quic host:port is required")
	}
	var remotePeer peer.ID
	if expectedPeerID != "" {
		decoded, err := peer.IDB58Decode(expectedPeerID)
		if err != nil {
			return nil, errors.Wrapf(err, "decode quic peer id %q", expectedPeerID)
		}
		remotePeer = decoded
	}

	// Build a Bifrost p2p-TLS identity for the client handshake.
	if privKey == nil {
		var err error
		privKey, _, err = crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			return nil, errors.Wrap(err, "generate ephemeral quic client key")
		}
	}
	identity, err := p2ptls.NewIdentity(privKey)
	if err != nil {
		return nil, errors.Wrap(err, "create p2p-tls client identity")
	}
	tlsConf, _ := identity.ConfigForPeer(remotePeer)
	tlsConf.NextProtos = []string{ALPN}

	// Dial the QUIC connection and open one bidirectional stream for SRPC muxing.
	quicConf := &quic.Config{
		HandshakeIdleTimeout: 5 * time.Second,
		MaxIdleTimeout:       30 * time.Second,
		KeepAlivePeriod:      10 * time.Second,
	}
	qconn, err := quic.DialAddr(ctx, host, tlsConf, quicConf)
	if err != nil {
		return nil, errors.Wrapf(err, "dial quic runtime target %q", host)
	}
	stream, err := qconn.OpenStreamSync(ctx)
	if err != nil {
		_ = qconn.CloseWithError(0, "open stream failed")
		return nil, errors.Wrapf(err, "open quic stream to %q", host)
	}
	return &streamConn{qconn: qconn, stream: stream}, nil
}

// streamConn adapts one bidirectional quic.Stream and its parent quic.Conn
// to net.Conn so srpc.NewClientWithConn multiplexes seamlessly over QUIC.
type streamConn struct {
	// qconn is the parent QUIC connection closed with the stream.
	qconn *quic.Conn
	// stream is the bidirectional QUIC stream carrying SRPC frames.
	stream *quic.Stream
	// closeOnce ensures Close tears down stream and connection once.
	closeOnce sync.Once
}

// Read reads bytes from the QUIC stream.
func (c *streamConn) Read(p []byte) (int, error) { return c.stream.Read(p) }

// Write writes bytes to the QUIC stream.
func (c *streamConn) Write(p []byte) (int, error) { return c.stream.Write(p) }

// Close closes the QUIC stream and its underlying QUIC connection.
func (c *streamConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		_ = c.stream.Close()
		err = c.qconn.CloseWithError(0, "closed")
	})
	return err
}

// LocalAddr returns the local UDP address of the QUIC connection.
func (c *streamConn) LocalAddr() net.Addr { return c.qconn.LocalAddr() }

// RemoteAddr returns the remote UDP address of the QUIC connection.
func (c *streamConn) RemoteAddr() net.Addr { return c.qconn.RemoteAddr() }

// SetDeadline sets both read and write deadlines on the QUIC stream.
func (c *streamConn) SetDeadline(t time.Time) error { return c.stream.SetDeadline(t) }

// SetReadDeadline sets the read deadline on the QUIC stream.
func (c *streamConn) SetReadDeadline(t time.Time) error { return c.stream.SetReadDeadline(t) }

// SetWriteDeadline sets the write deadline on the QUIC stream.
func (c *streamConn) SetWriteDeadline(t time.Time) error { return c.stream.SetWriteDeadline(t) }

// _ verifies streamConn implements net.Conn.
var _ net.Conn = (*streamConn)(nil)
