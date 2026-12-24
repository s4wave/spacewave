package transport

import (
	"context"
	"slices"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
)

// ErrNoPeerAuthorizer reports that remote peers are refused when the
// transport's owner supplied no rule for admitting them.
var ErrNoPeerAuthorizer = errors.New("session transport has no peer authorizer")

// PeerAuthorizationWatch runs until ctx ends and calls changed after each
// change that may alter which peers the authorizer admits. It returns nil
// when no change can occur.
type PeerAuthorizationWatch func(ctx context.Context, changed func()) error

// SpaceAuthorizer admits a remote peer that the current config of the Space
// with shared object ID spaceID lets read the Space's state.
type SpaceAuthorizer func(ctx context.Context, spaceID string, remotePeer peer.ID) error

// SpaceMemberWait waits until the Space authorizers can answer for remotePeer:
// until the Space spaceID, or any Space when spaceID is empty, admits it as a
// reader, or until the owner has read each of those Spaces or failed to. It
// returns only ctx's error.
type SpaceMemberWait func(ctx context.Context, spaceID string, remotePeer peer.ID) error

// StreamRefuser reports a refusal to the remote peer in the protocol's own
// framing. The stream closes after it returns.
type StreamRefuser func(ctx context.Context, ms link.MountedStream, err error)

// WithPeerAuthorizer supplies the rule that admits remote peers to links and
// services that require authorization, such as the UDP listener.
func WithPeerAuthorizer(authorize transport_controller.PeerAuthorizer) SessionTransportOption {
	return func(t *SessionTransport) {
		t.authorizePeer = authorize
	}
}

// WithPeerAuthorizationWatch supplies the events that change the authorizer's
// answers. While the transport runs, each event re-authorizes the open gated
// links and admitted streams and closes those of refused peers.
func WithPeerAuthorizationWatch(watch PeerAuthorizationWatch) SessionTransportOption {
	return func(t *SessionTransport) {
		t.watchPeers = watch
	}
}

// WithLinkAuthorizer supplies a rule that admits peers the peer authorizer
// refuses, such as the members of the Spaces the owner serves, to the links of
// a listener started without NamedOnly. The rule grants no service authority:
// ServeAuthorized and AdmitStream still apply only the peer authorizer.
func WithLinkAuthorizer(authorize transport_controller.PeerAuthorizer) SessionTransportOption {
	return func(t *SessionTransport) {
		t.authorizeLink = authorize
	}
}

// WithSpaceAuthorizer supplies the rule AdmitSpaceStream applies to peers the
// peer authorizer refuses. It grants authority over one Space's streams only.
func WithSpaceAuthorizer(authorize SpaceAuthorizer) SessionTransportOption {
	return func(t *SessionTransport) {
		t.authorizeSpace = authorize
	}
}

// WithSpaceWriterAuthorizer supplies the rule AdmitSpaceWriterStream applies
// to peers the peer authorizer refuses. It admits only writers and owners of
// one Space to privileged streams such as remote shell.
func WithSpaceWriterAuthorizer(authorize SpaceAuthorizer) SessionTransportOption {
	return func(t *SessionTransport) {
		t.authorizeSpaceWriter = authorize
	}
}

// WithSpaceMemberWatch supplies the events that change the members of the
// owner's Spaces, which the link authorizer and the Space authorizer both
// read. Each event re-authorizes as a peer authorization watch event does.
func WithSpaceMemberWatch(watch PeerAuthorizationWatch) SessionTransportOption {
	return func(t *SessionTransport) {
		t.watchSpaceMembers = watch
	}
}

// WithSpaceMemberWait supplies the wait that a new link or stream makes when its
// peer is refused, so that a member who dials while the owner's Spaces still
// mount is admitted once they are read. Reauthorize never waits: the Space
// authorizers must answer at once, or one Space that never mounts would keep
// every removed member's links open.
func WithSpaceMemberWait(wait SpaceMemberWait) SessionTransportOption {
	return func(t *SessionTransport) {
		t.awaitSpaceMember = wait
	}
}

// AdmitLink applies AuthorizeLink to a new link, and applies it again after the
// owner has read its Spaces when it refuses the peer.
func (t *SessionTransport) AdmitLink(ctx context.Context, remotePeer peer.ID) error {
	err := t.AuthorizeLink(ctx, remotePeer)
	if err == nil || t.authorizeLink == nil || t.awaitSpaceMember == nil {
		return err
	}
	if err := t.awaitSpaceMember(ctx, "", remotePeer); err != nil {
		return err
	}
	return t.AuthorizeLink(ctx, remotePeer)
}

// AuthorizeLink admits a remote peer to a listener's link when the peer
// authorizer or the link authorizer admits it. It returns the peer
// authorizer's refusal when no link authorizer is set.
func (t *SessionTransport) AuthorizeLink(ctx context.Context, remotePeer peer.ID) error {
	err := t.AuthorizePeer(ctx, remotePeer)
	if err == nil || t.authorizeLink == nil || ctx.Err() != nil {
		return err
	}
	return t.authorizeLink(ctx, remotePeer)
}

// AuthorizePeer applies the owner's admission rule to a remote peer. Without
// a rule every peer is refused.
func (t *SessionTransport) AuthorizePeer(ctx context.Context, remotePeer peer.ID) error {
	if t.authorizePeer == nil {
		return ErrNoPeerAuthorizer
	}
	return t.authorizePeer(ctx, remotePeer)
}

// AuthorizeSpacePeer admits a remote peer to the streams of the Space spaceID
// when the peer authorizer or the Space authorizer admits it. It returns the
// peer authorizer's refusal when no Space authorizer is set.
func (t *SessionTransport) AuthorizeSpacePeer(ctx context.Context, spaceID string, remotePeer peer.ID) error {
	err := t.AuthorizePeer(ctx, remotePeer)
	if err == nil || t.authorizeSpace == nil || ctx.Err() != nil {
		return err
	}
	return t.authorizeSpace(ctx, spaceID, remotePeer)
}

// AuthorizeSpaceWriterPeer admits a remote peer to write-privileged streams of
// the Space spaceID when the peer authorizer or the Space writer authorizer
// admits it. It returns the peer authorizer's refusal when no Space writer
// authorizer is set.
func (t *SessionTransport) AuthorizeSpaceWriterPeer(ctx context.Context, spaceID string, remotePeer peer.ID) error {
	err := t.AuthorizePeer(ctx, remotePeer)
	if err == nil || t.authorizeSpaceWriter == nil || ctx.Err() != nil {
		return err
	}
	return t.authorizeSpaceWriter(ctx, spaceID, remotePeer)
}

// authorizeStream applies the rule a stream was admitted under again. A
// stream from this transport's own peer is admitted: it can only arrive on the
// loopback link, since the link handshake proves the peer's key and the
// transport refuses a dialed link to itself, so it comes from this process.
func (t *SessionTransport) authorizeStream(ctx context.Context, key streamAdmission) error {
	// The Session reads its own streams.
	if key.remotePeer == t.peerID {
		return nil
	}

	// Apply the account's rule, or the Space's.
	if key.spaceID == "" {
		return t.AuthorizePeer(ctx, key.remotePeer)
	}
	if key.writeAccess {
		return t.AuthorizeSpaceWriterPeer(ctx, key.spaceID, key.remotePeer)
	}
	return t.AuthorizeSpacePeer(ctx, key.spaceID, key.remotePeer)
}

// Reauthorize applies the admission rule again to every gated link and
// admitted stream, and closes those whose remote peer it now refuses.
func (t *SessionTransport) Reauthorize(ctx context.Context) {
	// Recheck the links of every gated transport.
	var controllers []*transport_controller.Controller
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		controllers = slices.Clone(t.linkControllers)
	})
	for _, ctrl := range controllers {
		ctrl.Reauthorize(ctx)
	}

	// Capture the admitted streams of each remote peer and rule.
	streams := make(map[streamAdmission][]*admittedStream)
	t.streamsMtx.Lock()
	for strm := range t.streams {
		streams[strm.streamAdmission] = append(streams[strm.streamAdmission], strm)
	}
	t.streamsMtx.Unlock()

	// Close the streams each rule now refuses, unless ctx ended the check.
	for key, peerStreams := range streams {
		err := t.authorizeStream(ctx, key)
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		for _, strm := range peerStreams {
			t.le.WithError(err).
				WithField("protocol-id", strm.protocolID).
				WithField("remote-peer", key.remotePeer.String()).
				Warn("remote peer no longer authorized, closing stream")
			_ = strm.Close()
		}
	}
}

// ServeAuthorized handles protocolID streams to this transport's peer. Each
// stream reaches handler only after AdmitStream admits its remote peer, and
// closes if a later Reauthorize refuses the peer. A refused stream goes to
// refuse, when set, and then closes. Handlers see the stream as a plain
// stream.Stream and must close it when done. The handler stays registered
// until release is called or the transport stops.
func (t *SessionTransport) ServeAuthorized(
	protocolID protocol.ID,
	handler link.MountedStreamHandler,
	refuse StreamRefuser,
) (func(), error) {
	b := t.GetChildBus()
	if b == nil {
		return nil, errors.New("session transport is not running")
	}
	authorized := &authorizedStreamHandler{t: t, next: handler, refuse: refuse}
	return b.AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
		dir, ok := di.GetDirective().(link.HandleMountedStream)
		if !ok ||
			dir.HandleMountedStreamProtocolID() != protocolID ||
			dir.HandleMountedStreamLocalPeerID() != t.peerID {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]link.MountedStreamHandler{authorized}), nil)
	}))
}

// authorizedStreamHandler admits a stream's remote peer before handing it on.
type authorizedStreamHandler struct {
	// t supplies the admission rule and tracks admitted streams.
	t *SessionTransport
	// next handles admitted streams.
	next link.MountedStreamHandler
	// refuse reports refusals to the remote peer. Nil closes without a report.
	refuse StreamRefuser
}

// HandleMountedStream authorizes the remote peer without blocking the caller.
func (h *authorizedStreamHandler) HandleMountedStream(ctx context.Context, ms link.MountedStream) error {
	go func() {
		// Admit the stream, reporting a refusal to the peer before closing.
		le := h.t.le.
			WithField("protocol-id", ms.GetProtocolID()).
			WithField("remote-peer", ms.GetPeerID().String())
		strm, err := h.t.AdmitStream(ctx, ms)
		admitted := &admittedMountedStream{MountedStream: ms, strm: strm}
		if err != nil {
			le.WithError(err).Warn("refused stream")
			if h.refuse != nil {
				h.refuse(ctx, admitted, err)
			}
			_ = strm.Close()
			return
		}

		// Hand the admitted stream on, closing it if the handler fails.
		if err := h.next.HandleMountedStream(ctx, admitted); err != nil {
			le.WithError(err).Warn("handle admitted stream")
			_ = strm.Close()
		}
	}()
	return nil
}

// AdmitStream tracks the stream of ms, then authorizes its remote peer. The
// caller uses the returned stream in place of ms.GetStream(): a later
// Reauthorize that refuses the peer closes it, and closing it ends the
// tracking. A refused stream is returned too, so the caller can report the
// refusal before closing it.
func (t *SessionTransport) AdmitStream(ctx context.Context, ms link.MountedStream) (stream.Stream, error) {
	return t.admit(ctx, ms, "", false)
}

// AdmitSpaceStream admits the stream of ms as AdmitStream does, by
// AuthorizeSpacePeer for the Space spaceID instead of the peer authorizer
// alone, so a reader of that Space from another account is admitted.
func (t *SessionTransport) AdmitSpaceStream(ctx context.Context, ms link.MountedStream, spaceID string) (stream.Stream, error) {
	if spaceID == "" {
		return ms.GetStream(), errors.New("space stream admission needs a space id")
	}
	return t.admit(ctx, ms, spaceID, false)
}

// AdmitSpaceWriterStream admits the stream of ms as AdmitStream does, by
// AuthorizeSpaceWriterPeer for the Space spaceID instead of the peer
// authorizer alone, so a writer or owner of that Space from another account is
// admitted.
func (t *SessionTransport) AdmitSpaceWriterStream(ctx context.Context, ms link.MountedStream, spaceID string) (stream.Stream, error) {
	if spaceID == "" {
		return ms.GetStream(), errors.New("space stream admission needs a space id")
	}
	return t.admit(ctx, ms, spaceID, true)
}

// admit tracks the stream of ms, then authorizes it for spaceID, or for the
// account when spaceID is empty. Tracking first lets a Reauthorize meanwhile
// check it. A wait for the owner to read the Space comes before the tracking,
// since a Reauthorize would refuse the stream until then.
func (t *SessionTransport) admit(ctx context.Context, ms link.MountedStream, spaceID string, writeAccess bool) (stream.Stream, error) {
	// Wait only for a peer that the Space's current answer refuses.
	key := streamAdmission{remotePeer: ms.GetPeerID(), spaceID: spaceID, writeAccess: writeAccess}
	if spaceID != "" && t.awaitSpaceMember != nil && t.authorizeStream(ctx, key) != nil {
		if err := t.awaitSpaceMember(ctx, spaceID, key.remotePeer); err != nil {
			return ms.GetStream(), err
		}
	}

	// Track the stream, then authorize it.
	strm := t.trackStream(ms, key)
	return strm, t.authorizeStream(ctx, key)
}

// trackStream records ms, admitted under key, until its stream closes.
func (t *SessionTransport) trackStream(ms link.MountedStream, key streamAdmission) *admittedStream {
	// Wrap the stream so its Close leaves the tracked set.
	strm := &admittedStream{
		Stream:          ms.GetStream(),
		t:               t,
		streamAdmission: key,
		protocolID:      ms.GetProtocolID(),
	}

	// Add it to the set Reauthorize checks.
	t.streamsMtx.Lock()
	if t.streams == nil {
		t.streams = make(map[*admittedStream]struct{})
	}
	t.streams[strm] = struct{}{}
	t.streamsMtx.Unlock()
	return strm
}

// streamAdmission is the peer a stream was admitted for and the rule that
// admitted it.
type streamAdmission struct {
	// remotePeer is the peer the stream was admitted for.
	remotePeer peer.ID
	// spaceID is the Space whose participants the stream admits, or empty for
	// the peer authorizer alone.
	spaceID string
	// writeAccess requires writer/owner authority in spaceID rather than read
	// authority alone.
	writeAccess bool
}

// admittedStream is a gated stream that leaves the tracked set on Close.
type admittedStream struct {
	stream.Stream
	// t tracks the stream.
	t *SessionTransport
	// streamAdmission is the peer and rule the stream was admitted under.
	streamAdmission
	// protocolID is the stream's protocol, for logs.
	protocolID protocol.ID
}

// Close forgets the stream and closes it.
func (s *admittedStream) Close() error {
	s.t.streamsMtx.Lock()
	delete(s.t.streams, s)
	s.t.streamsMtx.Unlock()
	return s.Stream.Close()
}

// admittedMountedStream presents a mounted stream through its tracked stream.
type admittedMountedStream struct {
	link.MountedStream
	// strm is the tracked stream.
	strm stream.Stream
}

// GetStream returns the tracked stream.
func (m *admittedMountedStream) GetStream() stream.Stream {
	return m.strm
}

// _ is a type assertion
var (
	_ link.MountedStreamHandler = (*authorizedStreamHandler)(nil)
	_ link.MountedStream        = (*admittedMountedStream)(nil)
	_ stream.Stream             = (*admittedStream)(nil)
)
