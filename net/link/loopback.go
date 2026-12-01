package link

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"net"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/stream"
)

// loopbackWindow bounds the unread bytes of each direction of a loopback
// stream, as a link's flow-control window bounds a stream's.
const loopbackWindow = 256 * 1024

// ErrLoopbackUnreliable reports an unreliable stream asked of a loopback link.
var ErrLoopbackUnreliable = errors.New("loopback link does not carry unreliable streams")

// IsLoopback reports whether ml is a peer's link to itself. Protocols that pair
// two peers' sessions over every established link, such as solicitation and
// pubsub, skip such links: the loopback only carries streams a peer opens to its
// own services.
func IsLoopback(ml MountedLink) bool {
	return ml.GetLocalPeer() == ml.GetRemotePeer()
}

// LoopbackAccept mounts the far end of a stream opened on a loopback link, as
// a transport controller mounts a stream a remote peer opened.
type LoopbackAccept func(lnk Link, strm stream.Stream, opts stream.OpenOpts)

// loopbackLink is a peer's link to itself. A transport refuses a dialed link to
// its own peer, so two services of one peer, such as a camera and a detector
// placed on one Device, reach each other on this link instead. OpenStream
// hands the far end of an in-memory pipe to accept, so each side sees an
// ordinary stream on this link, and either side may open further streams on
// it.
//
// The link lives as long as ctx. Close does nothing: the owner of ctx closes
// the link, and whoever accepted a stream closes it when ctx ends.
type loopbackLink struct {
	// ctx bounds the link's life.
	ctx context.Context
	// uuid identifies the link.
	uuid uint64
	// tptUUID identifies the transport the link belongs to.
	tptUUID uint64
	// peerID is the peer at both ends.
	peerID peer.ID
	// accept mounts the far end of each opened stream.
	accept LoopbackAccept
}

// NewLoopbackLink constructs the link of peerID to itself on the transport
// tptUUID, which hands accept the far end of each stream opened on it while
// ctx lasts.
func NewLoopbackLink(ctx context.Context, peerID peer.ID, tptUUID uint64, accept LoopbackAccept) Link {
	var id [8]byte
	_, _ = rand.Read(id[:])
	return &loopbackLink{
		ctx:     ctx,
		uuid:    binary.LittleEndian.Uint64(id[:]),
		tptUUID: tptUUID,
		peerID:  peerID,
		accept:  accept,
	}
}

// GetUUID identifies the link.
func (l *loopbackLink) GetUUID() uint64 {
	return l.uuid
}

// GetTransportUUID returns the transport's ID.
func (l *loopbackLink) GetTransportUUID() uint64 {
	return l.tptUUID
}

// GetRemoteTransportUUID returns the transport's ID, since both ends share it.
func (l *loopbackLink) GetRemoteTransportUUID() uint64 {
	return l.tptUUID
}

// GetLocalPeer returns the peer.
func (l *loopbackLink) GetLocalPeer() peer.ID {
	return l.peerID
}

// GetRemotePeer returns the peer.
func (l *loopbackLink) GetRemotePeer() peer.ID {
	return l.peerID
}

// OpenStream opens a reliable stream and hands its far end to accept.
func (l *loopbackLink) OpenStream(opts stream.OpenOpts) (stream.Stream, error) {
	// Refuse a stream the link cannot carry, or one after the link closed.
	if opts.Unreliable {
		return nil, ErrLoopbackUnreliable
	}
	if l.ctx.Err() != nil {
		return nil, net.ErrClosed
	}

	// Mount the far end as an accepted stream and return the near end.
	near, far := stream.NewPipe(loopbackWindow)
	go l.accept(l, far, opts)
	return near, nil
}

// AcceptStream waits for the link to close. The far end of each stream goes
// to accept directly, so no stream is accepted here.
func (l *loopbackLink) AcceptStream() (stream.Stream, stream.OpenOpts, error) {
	<-l.ctx.Done()
	return nil, stream.OpenOpts{}, net.ErrClosed
}

// Close does nothing: the link closes when its context ends.
func (l *loopbackLink) Close() error {
	return nil
}

// _ is a type assertion
var _ Link = (*loopbackLink)(nil)
