//go:build !js

package sshdelegate

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/link"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
	"github.com/sirupsen/logrus"
)

// sshDelegateFrameMaxBytes bounds one terminal frame on the delegated stream.
const sshDelegateFrameMaxBytes = 4 * 1024 * 1024

// sshDelegateControllerVersion is the delegated SSH controller version.
var sshDelegateControllerVersion = controller.MustParseVersion("0.0.1")

// SessionRunner executes one authorized delegated SSH session over a framed
// Bifrost stream after receiving the OPEN frame.
type SessionRunner func(
	ctx context.Context,
	openFrame *s4wave_terminal.TerminalFrame,
	session *stream_packet.Session,
) error

// newController constructs the delegated SSH controller on the Session bus b.
// Only an active session of the local Session's account may open a delegated
// SSH terminal stream.
func newController(le *logrus.Entry, b bus.Bus, runner SessionRunner) *sshDelegateController {
	return &sshDelegateController{
		le:     le,
		b:      b,
		runner: runner,
	}
}

// sshDelegateController resolves mounted stream handlers for delegated SSH.
type sshDelegateController struct {
	// le is the logger.
	le *logrus.Entry
	// b is the bus carrying delegated SSH streams.
	b bus.Bus
	// runner executes an authorized delegated SSH session.
	runner SessionRunner
}

// GetControllerInfo returns the controller info.
func (c *sshDelegateController) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		ControllerID,
		sshDelegateControllerVersion,
		"device delegated ssh client controller",
	)
}

// Execute returns immediately because the controller only resolves directives.
func (c *sshDelegateController) Execute(ctx context.Context) error {
	return nil
}

// HandleDirective resolves stream handlers for the delegated SSH protocol.
func (c *sshDelegateController) HandleDirective(ctx context.Context, di directive.Instance) ([]directive.Resolver, error) {
	// Answer only mounted stream requests for the delegated SSH protocol.
	dir, ok := di.GetDirective().(link.HandleMountedStream)
	if !ok || dir.HandleMountedStreamProtocolID() != s4wave_terminal.SshTerminalProtocolID {
		return nil, nil
	}

	// Publish the handler that authorizes peers and runs delegated SSH sessions.
	return directive.Resolvers(directive.NewValueResolver([]link.MountedStreamHandler{&sshDelegateHandler{
		le:     c.le,
		b:      c.b,
		runner: c.runner,
	}})), nil
}

// Close releases nothing because the controller holds no resources.
func (c *sshDelegateController) Close() error {
	return nil
}

// sshDelegateHandler runs one delegated SSH session per mounted stream.
type sshDelegateHandler struct {
	// le is the logger.
	le *logrus.Entry
	// b is the bus holding the peer link.
	b bus.Bus
	// runner executes an authorized delegated SSH session.
	runner SessionRunner
}

// HandleMountedStream refuses an unauthorized peer, validates OPEN, and runs
// the delegated SSH session.
func (h *sshDelegateHandler) HandleMountedStream(ctx context.Context, ms link.MountedStream) error {
	go func() {
		// Admit the stream, frame it, and close it when the session ends.
		strm, err := transport.AuthorizeAccountSessionPeer(ctx, h.b, ms)
		session := stream_packet.NewSession(strm, sshDelegateFrameMaxBytes)
		defer session.Close()

		// Refuse a peer outside the account before touching the link.
		if err != nil {
			h.le.WithError(err).WithField("remote-peer", ms.GetPeerID().String()).Warn("delegated ssh peer refused")
			_ = sendTerminalError(session, "delegated ssh refused: "+err.Error())
			return
		}

		// Retain the peer link while its delegated SSH session runs.
		_, elRef, err := h.b.AddDirective(
			ctx,
			link.NewEstablishLinkWithPeer(ms.GetLink().GetLocalPeer(), ms.GetPeerID()),
			nil,
		)
		if err != nil {
			h.le.WithError(err).Warn("delegated ssh link hold failed")
			return
		}
		defer elRef.Release()

		// Run the delegated SSH protocol until the remote session or stream ends.
		if err := runDelegatedSshSession(ctx, session, h.runner); err != nil && ctx.Err() == nil {
			h.le.WithError(err).Warn("delegated ssh session stopped")
		}
	}()
	return nil
}

// runDelegatedSshSession reads the OPEN frame, validates the target SSH Host
// key, and invokes the configured session runner.
func runDelegatedSshSession(
	ctx context.Context,
	session *stream_packet.Session,
	runner SessionRunner,
) error {
	// Receive the initial OPEN frame. Closing the session on cancellation ends a
	// receive from a peer that never sends one.
	stopClose := context.AfterFunc(ctx, func() { _ = session.Close() })
	openFrame := &s4wave_terminal.TerminalFrame{}
	err := session.RecvMsg(openFrame)
	stopClose()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.Wrap(err, "receive delegated ssh open frame")
	}

	// Require an OPEN frame that names the target SSH Host.
	if openFrame.GetKind() != s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_OPEN {
		return sendTerminalError(session, "expected terminal OPEN frame")
	}
	if openFrame.GetSshHostObjectKey() == "" {
		return sendTerminalError(session, "ssh host object key is required")
	}

	// Reject streams when no runner is attached to dial the target host.
	if runner == nil {
		return sendTerminalError(session, "delegated ssh runner is not configured")
	}
	return runner(ctx, openFrame, session)
}

// sendTerminalError emits a typed terminal ERROR frame on the stream.
func sendTerminalError(session *stream_packet.Session, msg string) error {
	return session.SendMsg(&s4wave_terminal.TerminalFrame{
		Kind:  s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR,
		Error: msg,
	})
}

// _ is a type assertion
var _ controller.Controller = (*sshDelegateController)(nil)
