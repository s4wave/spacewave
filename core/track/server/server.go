//go:build !js

// Package track_server serves tracks on a Device Session.
package track_server

import (
	"context"
	"errors"
	"io"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/core/track"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/sirupsen/logrus"
)

// Control holds an admitted viewer's control stream after the subscription,
// such as to read the viewer's input, and returns when the stream ends. It
// writes nothing to the stream. The subscription lasts until it returns.
type Control func(ctx context.Context, control io.ReadWriteCloser)

// Server serves a shared track for one controller execution.
type Server struct {
	// ctx ends every control stream when the source stops.
	ctx context.Context
	// le reports failures on incoming streams.
	le *logrus.Entry
	// b is the Session bus that owns the incoming links.
	b bus.Bus
	// admit decides which peers may subscribe.
	admit transport.StreamAdmission
	// track fans one source out to admitted viewers.
	track *track.Track
	// protocol identifies this track's control stream.
	protocol protocol.ID
	// window bounds each viewer's pending frames, including the active write.
	window int
	// control holds each admitted viewer's control stream. Nil makes the track
	// view-only.
	control Control
}

// Serve runs the track and publishes its handler on the Device's Session bus.
// admit decides which peers may subscribe, such as
// transport.AuthorizeAccountSessionPeer for the Device's own account. It takes
// ownership of source. control holds each admitted viewer's control stream;
// nil ends a subscription when its viewer sends any data or closes.
func Serve(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	admit transport.StreamAdmission,
	id protocol.ID,
	source track.Source,
	window int,
	control Control,
) error {
	// Bind the source and control streams to this controller execution.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &Server{
		ctx: ctx, le: le, b: b, admit: admit, track: track.NewTrack(source),
		protocol: id, window: window, control: control,
	}

	// Publish the handler while the track runs and withdraw it on return.
	release, err := b.AddHandler(s)
	if err != nil {
		return errors.Join(err, source.Close())
	}
	defer release()
	return s.track.Run(ctx)
}

// HandleDirective offers the track handler only for its control protocol.
func (s *Server) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	dir, ok := di.GetDirective().(link.HandleMountedStream)
	if !ok || dir.HandleMountedStreamProtocolID() != s.protocol {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]link.MountedStreamHandler{s}), nil)
}

// HandleMountedStream serves the viewer asynchronously on the mounted link.
func (s *Server) HandleMountedStream(ctx context.Context, ms link.MountedStream) error {
	// The subscription and its ordered input share a reliable stream.
	if ms.GetOpenOpts().Unreliable {
		return errors.New("track control requires a reliable stream")
	}

	// Leave mounted stream dispatch free to admit more viewers.
	go s.serve(ctx, ms)
	return nil
}

// serve admits one peer and holds its subscription until the control stream ends.
func (s *Server) serve(linkCtx context.Context, ms link.MountedStream) {
	// End stream work when either the source or the link stops.
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	stopOnLinkEnd := context.AfterFunc(linkCtx, cancel)
	defer stopOnLinkEnd()

	// Refuse peers the track does not admit before reading their requests.
	control, err := s.admit(ctx, s.b, ms)
	stopClose := context.AfterFunc(ctx, func() { _ = control.Close() })
	defer func() {
		if stopClose() {
			_ = control.Close()
		}
	}()
	if err != nil {
		if ctx.Err() == nil {
			s.le.WithError(err).WithField("remote-peer", ms.GetPeerID()).Warn("track peer refused")
		}
		return
	}

	// Decode the subscription and retain the link used for its group streams.
	subscription, err := track.ReadSubscription(control)
	if err != nil {
		return
	}
	_, ref, err := s.b.AddDirective(ctx, link.NewEstablishLinkWithPeer(ms.GetLink().GetLocalPeer(), ms.GetPeerID()), nil)
	if err != nil {
		return
	}
	defer ref.Release()

	// Start sending groups only after the peer and request are admitted.
	release, err := s.track.Subscribe(ctx, ms, subscription, s.window)
	if err != nil {
		return
	}
	defer release()

	// Confirm admission before input travels on this subscription.
	if err := track.WriteAccepted(control); err != nil {
		return
	}

	// View-only subscriptions end on extra data or EOF.
	if s.control == nil {
		var extra [1]byte
		_, _ = io.ReadFull(control, extra[:])
		return
	}
	s.control(ctx, control)
}

// _ is a type assertion.
var (
	_ directive.Handler         = (*Server)(nil)
	_ link.MountedStreamHandler = (*Server)(nil)
)
