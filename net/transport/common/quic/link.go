package transport_quic

import (
	"context"
	"crypto"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"

	"github.com/pkg/errors"
	quic "github.com/quic-go/quic-go"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/sirupsen/logrus"
)

// Link represents a Quic-based connection/link.
type Link struct {
	// ctx is the context for this link.
	ctx context.Context
	// ctxCancel cancels the context for this link.
	ctxCancel context.CancelFunc
	// le is the log entry.
	le *logrus.Entry
	// addr is the bound remote address.
	addr net.Addr
	// localAddr is the local address.
	localAddr net.Addr
	// sess is the quic session.
	sess *quic.Conn
	// remotePeerID is the remote peer id.
	remotePeerID peer.ID
	// remotePubKey is the remote public key.
	remotePubKey crypto.PublicKey
	// uuid is the link uuid.
	uuid uint64
	// transportUUID is the transport uuid.
	transportUUID uint64
	// remoteTransportUUID is the remote transport uuid.
	remoteTransportUUID uint64
	// localPeerID is the local peer ID.
	localPeerID peer.ID
	// closed is the closed callback.
	closed func()
	// closedOnce guards closed.
	closedOnce sync.Once
	// dialed indicates the local side dialed the session.
	dialed bool

	// messagesMtx guards messages.
	messagesMtx sync.Mutex
	// messages holds the open message streams by datagram prefix.
	messages map[string]*messageStream
	// receiveOnce starts the datagram receiver with the first message stream.
	receiveOnce sync.Once
	// pathClass is the link's path classification, set at construction.
	pathClass link.Path
}

// NewLink builds a new link.
func NewLink(
	ctx context.Context,
	le *logrus.Entry,
	_ *Opts,
	localTransportUUID uint64,
	localPeerID peer.ID,
	localAddr net.Addr,
	sess *quic.Conn,
	closed func(),
) (*Link, error) {
	// Determine the remote identity from the negotiated session.
	remotePeerID, remotePubKey, err := DetermineSessionIdentity(sess)
	if err != nil {
		return nil, err
	}

	// Build a standalone link from the negotiated endpoint.
	return newLink(ctx, le, localTransportUUID, localPeerID, localAddr, sess,
		sess.RemoteAddr(), remotePeerID, remotePubKey, false, closed)
}

// newLink builds a link from an authenticated session and its address snapshot.
// The link's path class is derived from its remote address once at
// construction: a loopback, link-local, or private-network address is a LAN
// peer reached without a relay, and any other address is direct. Transports
// with their own classification, such as WebRTC, shadow GetPath.
func newLink(
	ctx context.Context,
	le *logrus.Entry,
	localTransportUUID uint64,
	localPeerID peer.ID,
	localAddr net.Addr,
	sess *quic.Conn,
	remoteAddr net.Addr,
	remotePeerID peer.ID,
	remotePubKey crypto.PublicKey,
	dialed bool,
	closed func(),
) (*Link, error) {
	// Each physical connection has its own identity. Manual and signaled
	// WebRTC connections can share both addresses and authenticated peers.
	var linkID [8]byte
	if _, err := rand.Read(linkID[:]); err != nil {
		return nil, err
	}

	// Generate the link identity and context for the new connection.
	nctx, nctxCancel := context.WithCancel(ctx) //nolint:gosec // cancel stored on Link and called by Close
	uuid := binary.LittleEndian.Uint64(linkID[:])
	remoteTransportUUID := NewTransportUUID(remoteAddr.String(), remotePeerID)

	// Assemble the link state with local and remote session metadata.
	return &Link{
		ctx:       nctx,
		ctxCancel: nctxCancel,

		le:                  le.WithField("link-uuid", uuid),
		addr:                remoteAddr,
		uuid:                uuid,
		sess:                sess,
		remotePeerID:        remotePeerID,
		remotePubKey:        remotePubKey,
		closed:              closed,
		localAddr:           localAddr,
		localPeerID:         localPeerID,
		transportUUID:       localTransportUUID,
		remoteTransportUUID: remoteTransportUUID,
		dialed:              dialed,
		pathClass:           addrPath(remoteAddr),
		messages:            make(map[string]*messageStream),
	}, nil
}

// GetPath returns the link's path class derived from its remote address.
func (l *Link) GetPath() link.Path {
	return l.pathClass
}

// addrPath classifies a link's remote address. A loopback, link-local, or
// private address belongs to a shared local network, and any other address is
// a direct WAN peer. A nil or non-IP address reports unknown.
func addrPath(addr net.Addr) link.Path {
	// Read the remote IP from the address.
	ip := ipFromAddr(addr)
	if ip == nil {
		return link.PathUnknown
	}

	// Classify the remote network against the local networks it can share.
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsPrivate() {
		return link.PathLAN
	}
	return link.PathDirect
}

// ipFromAddr returns the IP of a *net.TCPAddr or *net.UDPAddr, or nil.
func ipFromAddr(addr net.Addr) net.IP {
	switch a := addr.(type) {
	case *net.TCPAddr:
		return a.IP
	case *net.UDPAddr:
		return a.IP
	}
	return nil
}

// WaitClosed waits until the link closes or ctx ends.
// It returns nil for link closure, or ctx's cause for caller cancellation.
func (l *Link) WaitClosed(ctx context.Context) error {
	select {
	case <-l.ctx.Done():
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// GetUUID returns the link unique id.
func (l *Link) GetUUID() uint64 {
	return l.uuid
}

// GetTransportUUID returns the unique ID of the transport.
func (l *Link) GetTransportUUID() uint64 {
	return l.transportUUID
}

// GetRemoteTransportUUID returns the unique ID of the remote transport.
// Reported by the remote peer. May be zero or unknown value.
func (l *Link) GetRemoteTransportUUID() uint64 {
	return l.remoteTransportUUID
}

// GetRemotePeer returns the identity of the remote peer if encrypted.
func (l *Link) GetRemotePeer() peer.ID {
	return l.remotePeerID
}

// GetRemotePeerPubKey returns the remote peer public key.
func (l *Link) GetRemotePeerPubKey() crypto.PublicKey {
	return l.remotePubKey
}

// GetLocalPeer returns the identity of the local peer.
func (l *Link) GetLocalPeer() peer.ID {
	return l.localPeerID
}

// LocalAddr returns the local address.
func (l *Link) LocalAddr() net.Addr {
	return l.localAddr
}

// RemoteAddr returns the remote address.
func (l *Link) RemoteAddr() net.Addr {
	return l.addr
}

// OpenStream opens a stream on the link, with the given parameters. An
// unreliable stream is a MessageStream whose control is the opened stream.
func (l *Link) OpenStream(opts stream.OpenOpts) (stream.Stream, error) {
	// OpenStream returns an error if the session hits the stream limit.
	// Returning an error lets the caller back off / know something is wrong
	// rather than potentially waiting forever while the session is at the
	// cap.
	qstream, err := l.sess.OpenStream()
	if err != nil {
		if l.ctx.Err() != nil || l.sess.Context().Err() != nil {
			return nil, fmt.Errorf("%w: %w", link.ErrLinkClosed, err)
		}
		return nil, err
	}
	if !opts.Unreliable {
		return reliableStream{qstream}, nil
	}
	msgs, err := l.newMessageStream(qstream)
	if err != nil {
		qstream.CancelRead(0)
		_ = qstream.Close()
		return nil, err
	}
	return msgs, nil
}

// AcceptStream accepts a stream from the link.
func (l *Link) AcceptStream() (stream.Stream, stream.OpenOpts, error) {
	// Accept the next QUIC stream and handle link cancellation.
	qstream, err := l.sess.AcceptStream(l.ctx)
	if l.ctx.Err() != nil {
		// Close a partially accepted stream after link shutdown.
		if qstream != nil {
			_ = reliableStream{qstream}.Close()
		}
		return nil, stream.OpenOpts{}, context.Canceled
	}

	// Translate clean QUIC closure to EOF and preserve other errors.
	if err != nil {
		if isCleanAcceptClose(err) {
			return nil, stream.OpenOpts{}, io.EOF
		}
		return nil, stream.OpenOpts{}, err
	}

	// Return the accepted stream with default open options.
	return reliableStream{qstream}, stream.OpenOpts{}, nil
}

// Close closes the connection.
func (l *Link) Close() error {
	return l.CloseWithReason("")
}

// CloseWithReason closes the connection and sends reason to the remote peer
// in the QUIC connection close.
func (l *Link) CloseWithReason(reason string) error {
	l.closedOnce.Do(func() {
		// Cancel the link context before invoking the close callback.
		l.ctxCancel()
		if closed := l.closed; closed != nil {
			closed()
		}

		// Close the QUIC session after invoking the close callback.
		if l.sess != nil {
			_ = l.sess.CloseWithError(0, reason)
		}
	})
	return nil
}

// checkRemotePeer rejects reuse of an address by a different peer.
func (l *Link) checkRemotePeer(addr string, desiredPeerID peer.ID) error {
	// Compare the printable identities used in the dial error.
	actual := l.remotePeerID.String()
	desired := desiredPeerID.String()
	if actual != desired {
		return errors.Errorf("already connected to %s with different peer id: %s != requested %s", addr, actual, desired)
	}
	return nil
}

// supersedes reports whether this session replaces a previous session at the
// same address. Opposite directions can coexist during a simultaneous open.
func (l *Link) supersedes(previous *Link) bool {
	return l.dialed == previous.dialed
}

// closeReplaced reports and closes a session superseded at the registered address.
func (l *Link) closeReplaced(le *logrus.Entry, addr string) {
	// Report the peer displaced at this transport address.
	le.WithField("remote-addr", addr).
		WithField("remote-peer", l.remotePeerID.String()).
		Warn("usurping existing session with peer")

	// Retire the session after reporting the replacement.
	_ = l.Close()
}

// _ is a type assertion
var (
	_ link.MessageLink  = (*Link)(nil)
	_ link.PathLink     = (*Link)(nil)
	_ link.ReasonCloser = (*Link)(nil)
)
