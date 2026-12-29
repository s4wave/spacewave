package track

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/stream"
)

// Session is the running Session transport contract that track clients and
// servers resolve through ControllerBus without importing core/transport.
type Session interface {
	// GetChildBus returns the Session transport bus that carries peer links.
	GetChildBus() bus.Bus
	// GetPeerID returns the authenticated Session peer ID.
	GetPeerID() peer.ID
	// RegisterTrackSubscription admits track groups for a viewer before its
	// control stream asks the Device to send them.
	RegisterTrackSubscription(
		ctx context.Context,
		control link.MountedStream,
		readGroup func(context.Context, *GroupReader),
	) (*Subscription, func(), error)
	// AdmitStream tracks and authorizes ms for an active Session of the account.
	AdmitStream(ctx context.Context, ms link.MountedStream) (stream.Stream, error)
	// AdmitSpaceStream tracks and authorizes ms for a reader of spaceID.
	AdmitSpaceStream(ctx context.Context, ms link.MountedStream, spaceID string) (stream.Stream, error)
}

// StreamAdmission admits a Device stream through the Session transport for
// the link local peer, as AuthorizeAccountSessionPeer and SpaceReaders do.
//
// Use and close the returned stream. The transport closes an admitted stream
// if it later refuses the peer. On error the returned stream can carry the
// protocol refusal before the caller closes it.
type StreamAdmission func(ctx context.Context, b bus.Bus, ms link.MountedStream) (stream.Stream, error)

// KeyMounter mounts the key provider for a Space engine ID on b and returns
// the Space ID, key provider, and release callback.
type KeyMounter func(ctx context.Context, b bus.Bus, engineID string) (string, KeyProvider, func(), error)

// LookupSession selects the running Session transport for one authenticated
// Session peer. The resolved value implements Session and is withdrawn when
// that transport stops.
type LookupSession interface {
	directive.Directive

	// LookupTrackSessionPeerID returns the Session whose transport is requested.
	LookupTrackSessionPeerID() peer.ID
}

// lookupSession implements LookupSession.
type lookupSession struct {
	// peerID is the Session whose transport is requested.
	peerID peer.ID
}

// NewLookupSession constructs a LookupSession directive for the Session with
// peer ID id.
func NewLookupSession(id peer.ID) LookupSession {
	return &lookupSession{peerID: id}
}

// ResolveSession borrows the Session transport for id while release is
// retained. It returns nil when no transport runs for that Session. Removing
// a resolved transport calls invalidated so callers end dependent work.
func ResolveSession(ctx context.Context, parent bus.Bus, id peer.ID, invalidated func()) (Session, func(), error) {
	// Wait for the Session transport, or report none once the lookup goes idle.
	resolved, _, ref, err := bus.ExecWaitValue[Session](
		ctx, parent,
		NewLookupSession(id), bus.ReturnIfIdle(true), invalidated, nil)
	if err != nil {
		return nil, nil, err
	}
	if resolved == nil {
		return nil, func() {}, nil
	}
	return resolved, ref.Release, nil
}

// AuthorizeAccountSessionPeer is the StreamAdmission whose Session transport
// admits only active Sessions of the account. A missing transport refuses the
// stream.
func AuthorizeAccountSessionPeer(ctx context.Context, b bus.Bus, ms link.MountedStream) (stream.Stream, error) {
	return admitSessionStream(ctx, b, ms, func(st Session, ctx context.Context, ms link.MountedStream) (stream.Stream, error) {
		return st.AdmitStream(ctx, ms)
	})
}

// SpaceReaders returns the StreamAdmission that admits, besides the account
// Sessions, every Session that spaceID lets read the Space.
func SpaceReaders(spaceID string) StreamAdmission {
	return func(ctx context.Context, b bus.Bus, ms link.MountedStream) (stream.Stream, error) {
		return admitSessionStream(ctx, b, ms, func(st Session, ctx context.Context, ms link.MountedStream) (stream.Stream, error) {
			return st.AdmitSpaceStream(ctx, ms, spaceID)
		})
	}
}

// admitSessionStream admits ms using admit on the Session transport owning
// the link local end, refusing it when no such transport runs.
func admitSessionStream(
	ctx context.Context,
	b bus.Bus,
	ms link.MountedStream,
	admit func(Session, context.Context, link.MountedStream) (stream.Stream, error),
) (stream.Stream, error) {
	// Find the transport owning the local end of the link.
	st, release, err := ResolveSession(ctx, b, ms.GetLink().GetLocalPeer(), nil)
	if err != nil {
		return ms.GetStream(), err
	}
	defer release()
	if st == nil {
		return ms.GetStream(), errors.New("no session transport for the local peer")
	}

	// Track the stream for revocation and apply the admission rule.
	return admit(st, ctx, ms)
}

// LookupTrackSessionPeerID returns the exact Session peer ID requested.
func (d *lookupSession) LookupTrackSessionPeerID() peer.ID { return d.peerID }

// Validate rejects a lookup without an authenticated peer ID.
func (d *lookupSession) Validate() error { return d.peerID.Validate() }

// GetValueOptions releases unused lookups immediately.
func (d *lookupSession) GetValueOptions() directive.ValueOptions {
	return directive.ValueOptions{UnrefDisposeEmptyImmediate: true}
}

// IsEquivalent shares lookups for the same Session peer ID.
func (d *lookupSession) IsEquivalent(other directive.Directive) bool {
	o, ok := other.(LookupSession)
	return ok && o.LookupTrackSessionPeerID() == d.peerID
}

// Superceeds leaves other Sessions independent.
func (d *lookupSession) Superceeds(directive.Directive) bool { return false }

// GetName identifies the lookup in directive diagnostics.
func (d *lookupSession) GetName() string { return "LookupTrackSession" }

// GetDebugVals identifies the requested Session peer ID.
func (d *lookupSession) GetDebugVals() directive.DebugValues {
	return directive.DebugValues{"peer-id": []string{d.peerID.String()}}
}

// _ is a type assertion.
var _ LookupSession = (*lookupSession)(nil)
