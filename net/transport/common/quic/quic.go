package transport_quic

import (
	"context"
	"net"
	"sync"

	"github.com/quic-go/quic-go"
	"github.com/s4wave/spacewave/net/crypto"
	p2ptls "github.com/s4wave/spacewave/net/crypto/tls"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport"
	"github.com/sirupsen/logrus"
)

// Transport implements a bifrost transport with a Quic-based packet conn.
// Transport UUIDs are deterministic and based on the LocalAddr() of the pconn.
type Transport struct {
	// ctx is the root context.
	ctx context.Context
	// le is the logger.
	le *logrus.Entry
	// peerID is the local peer id.
	peerID peer.ID
	// privKey is the local private key.
	privKey crypto.PrivKey
	// uuid is the unique id.
	uuid uint64
	// laddr is the local address.
	laddr net.Addr
	// handler is the transport handler.
	handler transport.TransportHandler
	// opts are extra options.
	opts *Opts
	// identity is the p2ptls identity.
	identity *p2ptls.Identity
	// dialFn is the dialer function.
	// may be empty
	dialFn DialFunc

	// mtx guards the fields below.
	mtx sync.Mutex
	// links is the links map.
	// maps address string to Link
	links map[string]*Link
	// dialers is the dialers map.
	// maps address to dialer
	dialers map[string]*Dialer
	// sessionCounter is incremented when a link is created.
	sessionCounter uint32
}

// DialFunc is a function to dial a peer with a string address.
// The function should parse the addr to a net.Addr.
type DialFunc func(ctx context.Context, addr string) (*quic.Conn, net.Addr, error)

// NewTransport constructs a new quic-backed based transport.
func NewTransport(
	ctx context.Context,
	le *logrus.Entry,
	uuid uint64,
	laddr net.Addr,
	privKey crypto.PrivKey,
	tc transport.TransportHandler,
	opts *Opts,
	dialFn DialFunc,
) (*Transport, error) {
	// Resolve defaults before deriving the local identity.
	if opts == nil {
		opts = &Opts{}
	}

	// Derive the local peer identity.
	peerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return nil, err
	}

	// Derive a deterministic transport UUID when none was supplied.
	if uuid == 0 {
		uuid = NewTransportUUID("conn", peerID)
	}

	// Derive a local address when none was supplied.
	if laddr == nil {
		laddr = peer.NewNetAddr(peerID)
	}

	// Build the TLS identity used by QUIC sessions.
	identity, err := p2ptls.NewIdentity(privKey)
	if err != nil {
		return nil, err
	}

	// Assemble the transport state and link registries.
	return &Transport{
		ctx:      ctx,
		le:       le,
		laddr:    laddr,
		uuid:     uuid,
		opts:     opts,
		handler:  tc,
		identity: identity,
		peerID:   peerID,
		privKey:  privKey,
		dialFn:   dialFn,
		links:    make(map[string]*Link),
		dialers:  make(map[string]*Dialer),
	}, nil
}

// GetUUID returns a host-unique ID for this transport.
func (t *Transport) GetUUID() uint64 {
	return t.uuid
}

// GetPeerID returns the peer ID.
func (t *Transport) GetPeerID() peer.ID {
	return t.peerID
}

// GetIdentity returns the p2ptls identity.
func (t *Transport) GetIdentity() *p2ptls.Identity {
	return t.identity
}

// LocalAddr returns the local address.
func (t *Transport) LocalAddr() net.Addr {
	return t.laddr
}

// DialPeer dials a peer given an address. The yielded link should be
// emitted to the transport handler. DialPeer should return nil if the link
// was established. DialPeer will then not be called again for the same peer
// ID and address tuple until the yielded link is lost.
func (t *Transport) DialPeer(ctx context.Context, peerID peer.ID, as string) (link.Link, bool, error) {
	// Reject dialing when this transport has no dial function.
	if t.dialFn == nil {
		return nil, false, ErrDialUnimplemented
	}

	// Reject duplicate links for the same address and peer.
	ok, err := t.checkAlreadyConnected(as, peerID)
	if ok || err != nil {
		// returns an error if already connected w/ different peer id
		return nil, false, err
	}

	// Join the dial to this address and leave it once this caller is done.
	dl, err := t.joinDialer(peerID, as)
	if err != nil {
		return nil, false, err
	}
	defer t.leaveDialer(dl)

	// Await the registered dialer result.
	lnk, err := dl.result.Await(ctx)
	if err != nil {
		return nil, false, err
	}

	return lnk, false, err
}

// joinDialer counts a caller on the dialer to an address, starting one when
// none runs.
func (t *Transport) joinDialer(peerID peer.ID, as string) (*Dialer, error) {
	// Reuse or register the address dialer under the transport lock.
	t.mtx.Lock()
	defer t.mtx.Unlock()
	// TODO: possibly override the prior dialer
	// if dl.peerID != peerID
	dl, ok := t.dialers[as]
	if !ok {
		var err error
		dl, err = NewDialer(t.ctx, t, peerID, as)
		if err != nil {
			return nil, err
		}
		t.dialers[as] = dl

		// start a separate goroutine to execute the dialer.
		go dl.Execute()
	}
	dl.waiters++
	return dl, nil
}

// leaveDialer drops a caller from a dialer. A dial that nobody waits for ends,
// so that it cannot open a link nobody asked for.
func (t *Transport) leaveDialer(dl *Dialer) {
	// Count the caller out under the transport lock.
	t.mtx.Lock()
	defer t.mtx.Unlock()
	dl.waiters--
	if dl.waiters != 0 {
		return
	}

	// Cancel the dial and let the next caller start its own.
	dl.ctxCancel()
	if t.dialers[dl.addr] == dl {
		delete(t.dialers, dl.addr)
	}
}

// checkAlreadyConnected checks whether the address already serves the requested peer.
func (t *Transport) checkAlreadyConnected(addr string, peerID peer.ID) (bool, error) {
	// Look up the link registered at the requested address.
	lnk, ok := t.LookupLinkWithAddr(addr)
	if !ok {
		return false, nil
	}

	// Ask the link to reject a different peer at the same address.
	err := lnk.checkRemotePeer(addr, peerID)
	return err == nil, err
}

// CancelDialer cancels the dialer to a given address.
func (t *Transport) CancelDialer(as string) {
	t.mtx.Lock()
	d, ok := t.dialers[as]
	if ok {
		if d.ctxCancel != nil {
			d.ctxCancel()
		}
		delete(t.dialers, as)
	}
	t.mtx.Unlock()
}

// Execute executes the transport as configured, returning any fatal error.
func (t *Transport) Execute(ctx context.Context) error {
	// note: usually implemented in a higher level layer: pconn or conn
	return nil
}

// HandleConn handles an incoming or outgoing packet connection.
//
// dial indicates if this is the originator (outgoing) conn or not
// ctx is used for the negotiation phase only
// if peerID is empty, allows any peer ID on the remote end
// raddr can be nil if peerID is NOT empty
func (t *Transport) HandleConn(ctx context.Context, dial bool, pc net.PacketConn, raddr net.Addr, peerID peer.ID) (*Link, error) {
	// Resolve a missing remote address from the expected peer identity.
	if raddr == nil {
		if len(peerID) == 0 {
			return nil, ErrRemoteUnspecified
		}
		raddr = peer.NewNetAddr(peerID)
	}

	// Negotiate a session as a dialer or listener.
	var sess *quic.Conn
	var err error
	t.le.Debugf("negotiating quic session with: %s", raddr.String())
	if dial {
		sess, _, err = DialSession(
			ctx,
			t.le,
			t.opts,
			pc,
			t.identity,
			raddr,
			peerID,
		)
	} else {
		sess, err = ListenSession(
			ctx,
			t.le,
			t.opts,
			pc,
			t.identity,
			peerID,
		)
	}
	if err != nil {
		return nil, err
	}

	// Build the link from the negotiated session and publish failures cleanly.
	lnk, err := t.HandleSession(ctx, sess, dial)
	if err != nil {
		t.le.WithError(err).Warn("cannot build link for session")
		_ = sess.CloseWithError(500, "cannot build link")
		return nil, err
	}

	return lnk, nil
}

// HandleSession handles a new Quic session, creating & registering a link.
// dial indicates this side dialed the session.
func (t *Transport) HandleSession(ctx context.Context, sess *quic.Conn, dial bool) (*Link, error) {
	// Allocate a session ID before constructing the link.
	t.mtx.Lock()
	sessID := t.sessionCounter
	t.sessionCounter++
	t.mtx.Unlock()

	// Keep the registry address, then resolve the authenticated endpoint.
	as := sess.RemoteAddr().String()
	le := t.le.WithField("session-id", sessID)
	remotePeerID, remotePubKey, err := DetermineSessionIdentity(sess)
	if err != nil {
		return nil, err
	}
	raddr := sess.RemoteAddr()

	// Construct the link with a callback that retires its address entry.
	var lnk *Link
	lnk, err = newLink(
		t.ctx,
		le,
		t.uuid,
		t.peerID,
		t.laddr,
		sess,
		raddr,
		remotePeerID,
		remotePubKey,
		dial,
		func() {
			if lnk != nil {
				go t.handleLinkLost(as, lnk)
			}
		},
	)
	if err != nil {
		return nil, err
	}

	// Register the link and replace any prior session at this address.
	t.mtx.Lock()

	// Clear any ongoing dial attempt for this address.
	if raddr != nil {
		rs := raddr.String()
		delete(t.dialers, rs)
	}

	// A prior session dialed the same way is one the dialer gave up on, so it
	// closes. One dialed the other way is a simultaneous open, where the
	// remote also holds both sessions: closing either here closes the one the
	// remote kept, and both sides redial forever. Both stay open.
	elnk := t.links[as]
	if elnk != nil && !lnk.supersedes(elnk) {
		elnk = nil
	}
	t.links[as] = lnk
	go t.handler.HandleLinkEstablished(lnk)
	t.mtx.Unlock()

	// Close the replaced session before returning its successor.
	if elnk != nil {
		elnk.closeReplaced(t.le, as)
	}
	return lnk, nil
}

// LookupLinkWithAddr returns the live link with the given remote addr. A link
// that closed but is not yet removed from the address index is not returned.
func (t *Transport) LookupLinkWithAddr(as string) (*Link, bool) {
	// Read the address entry, then drop it when its link has closed.
	t.mtx.Lock()
	lnk, ok := t.links[as]
	t.mtx.Unlock()
	if !ok || lnk.ctx.Err() != nil {
		return nil, false
	}
	return lnk, true
}

// LookupLinkWithPeer returns any link with the given remote peer.
func (t *Transport) LookupLinkWithPeer(p peer.ID) (*Link, bool) {
	t.mtx.Lock()
	defer t.mtx.Unlock()

	for _, lnk := range t.links {
		if lnk.GetRemotePeer() == p {
			return lnk, true
		}
	}
	return nil, false
}

// Close closes the transport, returning any errors closing.
func (t *Transport) Close() error {
	return nil
}

// handleLinkLost is called when a link is lost.
func (t *Transport) handleLinkLost(addrStr string, lnk *Link) {
	t.mtx.Lock()
	if t.links[addrStr] == lnk {
		delete(t.links, addrStr)
	}
	t.mtx.Unlock()

	// Notify the handler even if a newer link replaced this address entry:
	// the handler tracks each established link by its unique link UUID.
	if t.handler != nil {
		t.handler.HandleLinkLost(lnk)
	}
}

// _ is a type assertion
var _ transport.Transport = (*Transport)(nil)
