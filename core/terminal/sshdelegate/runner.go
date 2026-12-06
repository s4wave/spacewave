//go:build !js

package sshdelegate

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
)

// NewBusSessionRunner builds the default production SessionRunner that resolves
// the active Space World engine on b and delegates to NewWorldSessionRunner.
func NewBusSessionRunner(b bus.Bus) SessionRunner {
	return func(
		ctx context.Context,
		openFrame *s4wave_terminal.TerminalFrame,
		session *stream_packet.Session,
	) error {
		// Resolve the mounted World engine on the Device bus.
		engine, _, rel, err := world.ExLookupWorldEngine(ctx, b, false, "", nil)
		if err != nil {
			_ = sendTerminalError(session, "resolve space world engine: "+err.Error())
			return errors.Wrap(err, "resolve space world engine")
		}
		defer rel.Release()

		// Open a read-only WorldState view for SshHost lookup and delegate.
		rtx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			_ = sendTerminalError(session, "open world transaction: "+err.Error())
			return errors.Wrap(err, "open world transaction")
		}
		defer rtx.Discard()
		return NewWorldSessionRunner(b, rtx, engine)(ctx, openFrame, session)
	}
}

// NewWorldSessionRunner builds a SessionRunner backed by a Space World,
// reusing sdk/terminal.ConnectSshHostStream for SshHost lookup, Secret
// decryption, TOFU host-key pinning, and PTY framing.
func NewWorldSessionRunner(
	b bus.Bus,
	ws world.WorldState,
	engine world.Engine,
) SessionRunner {
	return func(
		ctx context.Context,
		openFrame *s4wave_terminal.TerminalFrame,
		session *stream_packet.Session,
	) error {
		// Build the ephemeral Terminal request from the received OPEN frame.
		req := &s4wave_terminal.Terminal{
			Name:             openFrame.GetSshHostObjectKey(),
			TargetKind:       s4wave_terminal.TerminalTargetKind_TERMINAL_TARGET_KIND_SSH_HOST,
			SshHostObjectKey: openFrame.GetSshHostObjectKey(),
			Command:          openFrame.GetCommand(),
			Environment:      openFrame.GetEnvironment(),
			Cols:             openFrame.GetCols(),
			Rows:             openFrame.GetRows(),
		}

		// Bridge the framed Bifrost stream into the native SSH terminal client.
		adapter := &packetTerminalStream{ctx: ctx, session: session}
		if err := s4wave_terminal.ConnectSshHostStream(ctx, b, ws, engine, adapter, req); err != nil {
			_ = sendTerminalError(session, err.Error())
			return err
		}
		return nil
	}
}

// packetTerminalStream adapts a stream_packet.Session to the SRPC terminal
// stream interface expected by sdk/terminal.ConnectSshHostStream.
type packetTerminalStream struct {
	// ctx is the stream lifecycle context.
	ctx context.Context
	// session is the framed Bifrost packet session.
	session *stream_packet.Session
}

// Context returns the stream context.
func (s *packetTerminalStream) Context() context.Context {
	return s.ctx
}

// Send writes a TerminalFrame onto the framed Bifrost stream.
func (s *packetTerminalStream) Send(msg *s4wave_terminal.TerminalFrame) error {
	return s.session.SendMsg(msg)
}

// SendAndClose writes a final TerminalFrame and closes the stream.
func (s *packetTerminalStream) SendAndClose(msg *s4wave_terminal.TerminalFrame) error {
	if err := s.session.SendMsg(msg); err != nil {
		return err
	}
	return s.session.Close()
}

// MsgSend writes a protobuf message onto the framed Bifrost stream.
func (s *packetTerminalStream) MsgSend(msg srpc.Message) error {
	return s.session.SendMsg(msg)
}

// Recv reads the next TerminalFrame from the framed Bifrost stream.
func (s *packetTerminalStream) Recv() (*s4wave_terminal.TerminalFrame, error) {
	frame := &s4wave_terminal.TerminalFrame{}
	if err := s.session.RecvMsg(frame); err != nil {
		return nil, err
	}
	return frame, nil
}

// RecvTo decodes the next TerminalFrame into msg from the framed Bifrost stream.
func (s *packetTerminalStream) RecvTo(msg *s4wave_terminal.TerminalFrame) error {
	return s.session.RecvMsg(msg)
}

// MsgRecv reads the next protobuf message from the framed Bifrost stream.
func (s *packetTerminalStream) MsgRecv(msg srpc.Message) error {
	return s.session.RecvMsg(msg)
}

// CloseSend is a no-op because the handler owns closing the packet session.
func (s *packetTerminalStream) CloseSend() error {
	return nil
}

// Close closes the underlying packet session.
func (s *packetTerminalStream) Close() error {
	return s.session.Close()
}
