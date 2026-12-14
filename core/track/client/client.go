// Package track_client subscribes to a track that another Device serves.
package track_client

import (
	"context"
	"io"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/track"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
)

var (
	// ErrSessionStopped reports that the subscriber's Session transport stopped.
	ErrSessionStopped = errors.New("the subscriber's session transport stopped")
	// errTrackEnded distinguishes a Device closing its track from a failed call.
	errTrackEnded = errors.New("the Device ended the track")
)

// Subscribe opens the track that remotePeer serves on id through the running
// Session transport of localPeer, and passes each packet to recv in order
// until either end closes. window bounds the frames the relay holds; a group
// whose pending frames fill it is cut at its next keyframe.
//
// opened runs once the Device admits the subscription, with the control stream
// on which the track accepts input. opened must not read the stream, and a
// writer it starts must stop when ctx ends.
//
// Subscribe returns nil when the Device ends the track, ErrSessionStopped when
// the Session transport stops, and the cause of ctx when ctx ends.
func Subscribe(
	ctx context.Context,
	b bus.Bus,
	localPeer, remotePeer peer.ID,
	id protocol.ID,
	window int,
	opened func(control stream.Stream) error,
	recv func(*track.Packet) error,
) error {
	return SubscribeWithControl(ctx, b, localPeer, remotePeer, id, window, opened, nil, recv)
}

// SubscribeWithControl behaves like Subscribe while allowing the caller to
// consume server-to-client control notifications (such as cursor-plane updates)
// on the already-open bidirectional control stream via onControlRead. When
// onControlRead returns (including on EOF), the subscription ends.
func SubscribeWithControl(
	ctx context.Context,
	b bus.Bus,
	localPeer, remotePeer peer.ID,
	id protocol.ID,
	window int,
	opened func(control stream.Stream) error,
	onControlRead func(control io.ReadWriteCloser),
	recv func(*track.Packet) error,
) error {
	// End the control stream and relay with the caller or the Session transport.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	st, releaseSession, err := transport.ResolveSessionTransport(ctx, b, localPeer, func() {
		cancel(ErrSessionStopped)
	})
	if err != nil {
		return err
	}
	defer releaseSession()
	if st == nil {
		return ErrSessionStopped
	}
	sessionBus := st.GetChildBus()
	if sessionBus == nil {
		return ErrSessionStopped
	}

	// The control stream holds the link on which the Device sends its groups.
	ms, releaseLink, err := link.OpenStreamWithPeerEx(ctx, sessionBus, id, st.GetPeerID(), remotePeer, 0, stream.OpenOpts{})
	if err != nil {
		return err
	}
	defer releaseLink()
	control := ms.GetStream()
	stopClose := context.AfterFunc(ctx, func() {
		// Closing the control stream releases any blocked input write or read.
		_ = control.Close()
	})
	defer func() {
		if stopClose() {
			// The caller stopped reading while the control stream was still live.
			_ = control.Close()
		}
	}()

	// Register the bounded relay before requesting the first group.
	relay, err := track.NewRelay(ctx, window)
	if err != nil {
		return err
	}
	subscription, releaseSubscription, err := st.RegisterTrackSubscription(ctx, ms, relay.ReadGroup)
	if err != nil {
		return err
	}
	defer releaseSubscription()

	// Wait for the Device to admit the subscription before reporting it open.
	if err := track.WriteSubscription(control, subscription); err != nil {
		return err
	}
	if err := track.ReadAccepted(control); err != nil {
		return errors.Wrap(err, "the Device did not accept the track subscription")
	}

	// Read server-to-client control notifications until EOF, or treat any
	// unexpected byte/closure as track end when onControlRead is nil.
	go func() {
		if onControlRead != nil {
			onControlRead(control)
		} else {
			var extra [1]byte
			_, _ = control.Read(extra[:])
		}
		cancel(errTrackEnded)
	}()
	if err := opened(control); err != nil {
		return err
	}

	// Only this loop calls recv. A blocked recv holds one packet.
	for {
		packet, err := relay.ReadFrame(ctx)
		if err != nil {
			if errors.Is(err, errTrackEnded) {
				return nil
			}
			return err
		}
		if err := recv(packet); err != nil {
			return err
		}
	}
}
