//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/transport"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/sirupsen/logrus"
)

// sandboxCommandHandler relays CommandService calls from the Space's writers to
// one running sandbox. Each call has its own Bifrost stream. The commands live
// in the sandbox, so a lost stream, link or Session transport ends calls only.
type sandboxCommandHandler struct {
	// ctx ends every call when the sandbox stops.
	ctx context.Context
	// le logs refused peers.
	le *logrus.Entry
	// admit authorizes calling peers as writers of the Space.
	admit transport.StreamAdmission
	// protocolID identifies this sandbox's command stream protocol.
	protocolID protocol.ID
	// attacher reaches the sandbox's command supervisor.
	attacher *guestAttacher
	// waitRevision waits until the sandbox's mounts serve a World revision.
	waitRevision func(ctx context.Context, rev uint64) error
	// mux serves CommandService from this handler.
	mux srpc.Mux
}

// startSandboxCommandHandler serves the sandbox's commands on the Session
// transport of peerID, following it when the Session restarts its transport. It
// serves nothing without a Space, whose writers it admits. It returns once the
// handler serves the transport that runs now, if any. The returned function stops
// it and ends the calls in progress.
func startSandboxCommandHandler(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	peerID peer.ID,
	spaceID string,
	objKey string,
	attacher *guestAttacher,
	waitRevision func(ctx context.Context, rev uint64) error,
) func() {
	// Skip a Worker outside a Session or a Space.
	if b == nil || spaceID == "" {
		return func() {}
	}

	// Build the relay for this sandbox run.
	le = le.WithField("sandbox", objKey)
	runCtx, cancelRun := context.WithCancel(context.WithoutCancel(ctx))
	h := &sandboxCommandHandler{
		ctx:          runCtx,
		le:           le,
		admit:        transport.SpaceWriters(spaceID),
		protocolID:   s4wave_sandbox.CommandProtocolID(spaceID, objKey),
		attacher:     attacher,
		waitRevision: waitRevision,
		mux:          srpc.NewMux(),
	}
	if err := sandbox_command.SRPCRegisterCommandService(h.mux, h); err != nil {
		cancelRun()
		le.WithError(err).Warn("register sandbox command service failed")
		return func() {}
	}

	// Serve each transport the Session runs, one after another.
	ready, done := make(chan struct{}, 1), make(chan struct{})
	go func() {
		defer close(done)
		for runCtx.Err() == nil {
			h.serveTransport(b, peerID, ready)
		}
	}()
	select {
	case <-ready:
	case <-ctx.Done():
	}
	return func() {
		cancelRun()
		<-done
	}
}

// serveTransport waits for the Session's transport and serves its command
// streams until the transport stops or the sandbox does. It signals ready, whose
// buffer holds one signal, once it serves a transport or finds none running.
func (h *sandboxCommandHandler) serveTransport(b bus.Bus, peerID peer.ID, ready chan<- struct{}) {
	// Keep only the first signal.
	signalReady := func() {
		select {
		case ready <- struct{}{}:
		default:
		}
	}
	defer signalReady()

	// Wait for a running transport.
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	st, _, ref, err := bus.ExecWaitValue[*transport.SessionTransport](
		ctx,
		b,
		transport.NewLookupSessionTransport(peerID),
		func(isIdle bool, _ []error) (bool, error) {
			if isIdle {
				signalReady()
			}
			return true, nil
		},
		cancel,
		nil,
	)
	if err != nil {
		if ctx.Err() == nil {
			h.le.WithError(err).Warn("look up session transport for sandbox commands failed")
			cancel()
			<-h.ctx.Done()
		}
		return
	}
	defer ref.Release()

	// Serve its streams until it stops. A transport that is already stopping has
	// no bus and is withdrawn next.
	if child := st.GetChildBus(); child != nil {
		release, err := child.AddHandler(&sandboxCommandStreams{h: h, b: child})
		if err != nil {
			h.le.WithError(err).Warn("register sandbox command handler failed")
		} else {
			defer release()
		}
	}
	signalReady()
	<-ctx.Done()
}

// StartCommand waits for the World revision, then starts the command.
func (h *sandboxCommandHandler) StartCommand(ctx context.Context, req *sandbox_command.StartCommandRequest) (*sandbox_command.StartCommandResponse, error) {
	// Refuse a bad request before waiting for it.
	if err := req.Validate(); err != nil {
		return nil, err
	}

	// Reach the sandbox once its mounts serve the revision. A call that ends
	// while it waits starts nothing.
	commands, err := h.commandsAt(ctx, req.GetMinWorldRevision())
	if err != nil {
		return nil, err
	}
	guestReq := req.CloneVT()
	guestReq.MinWorldRevision = 0
	return commands.StartCommand(ctx, guestReq)
}

// AwaitCommand relays the command's output and exit.
func (h *sandboxCommandHandler) AwaitCommand(req *sandbox_command.AwaitCommandRequest, strm sandbox_command.SRPCCommandService_AwaitCommandStream) error {
	// Follow the command in the sandbox.
	commands, err := h.commandsAt(strm.Context(), 0)
	if err != nil {
		return err
	}
	events, err := commands.AwaitCommand(strm.Context(), req)
	if err != nil {
		return err
	}
	return s4wave_sandbox.RelayCommandEvents(events, strm.Send)
}

// WriteCommandStdin waits for the World revision, then sends the input.
func (h *sandboxCommandHandler) WriteCommandStdin(
	ctx context.Context,
	req *sandbox_command.WriteCommandStdinRequest,
) (*sandbox_command.WriteCommandStdinResponse, error) {
	// Refuse a bad request before waiting for it.
	if err := req.Validate(); err != nil {
		return nil, err
	}

	// Reach the sandbox once its mounts serve the revision.
	commands, err := h.commandsAt(ctx, req.GetMinWorldRevision())
	if err != nil {
		return nil, err
	}
	guestReq := req.CloneVT()
	guestReq.MinWorldRevision = 0
	return commands.WriteCommandStdin(ctx, guestReq)
}

// CancelCommand relays the cancellation at once, whatever the World revision.
func (h *sandboxCommandHandler) CancelCommand(ctx context.Context, req *sandbox_command.CancelCommandRequest) (*sandbox_command.CancelCommandResponse, error) {
	commands, err := h.commandsAt(ctx, 0)
	if err != nil {
		return nil, err
	}
	return commands.CancelCommand(ctx, req)
}

// ListCommands relays the sandbox's command list.
func (h *sandboxCommandHandler) ListCommands(ctx context.Context, req *sandbox_command.ListCommandsRequest) (*sandbox_command.ListCommandsResponse, error) {
	commands, err := h.commandsAt(ctx, 0)
	if err != nil {
		return nil, err
	}
	return commands.ListCommands(ctx, req)
}

// commandsAt waits until the sandbox's mounts serve rev, then returns a client
// of its command supervisor, waiting for a booting guest.
func (h *sandboxCommandHandler) commandsAt(ctx context.Context, rev uint64) (sandbox_command.SRPCCommandServiceClient, error) {
	// Wait first, so the attached guest connection is as fresh as the call.
	if err := h.waitRevision(ctx, rev); err != nil {
		return nil, err
	}

	// Attach to the guest's supervisor.
	sess, err := h.attacher.attach(ctx, &forge_sandbox.Attachment{
		Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_COMMAND,
	})
	if err != nil {
		return nil, err
	}
	if sess.Commands == nil {
		return nil, errors.Wrap(forge_sandbox.ErrUnsupportedOperation, "sandbox runtime returned no command service")
	}
	return sess.Commands, nil
}

// sandboxCommandStreams accepts the handler's streams on one Session transport.
type sandboxCommandStreams struct {
	// h serves the streams.
	h *sandboxCommandHandler
	// b is the transport's bus.
	b bus.Bus
}

// HandleDirective offers this handler only for its sandbox protocol ID.
func (s *sandboxCommandStreams) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	dir, ok := di.GetDirective().(link.HandleMountedStream)
	if !ok || dir.HandleMountedStreamProtocolID() != s.h.protocolID {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]link.MountedStreamHandler{s}), nil)
}

// HandleMountedStream accepts one reliable command stream asynchronously.
func (s *sandboxCommandStreams) HandleMountedStream(ctx context.Context, ms link.MountedStream) error {
	if ms.GetOpenOpts().Unreliable {
		return errors.New("sandbox commands require a reliable stream")
	}
	go s.serve(ctx, ms)
	return nil
}

// serve admits the calling peer and serves its one call. It ends with the
// sandbox, the link, or the peer's right to write to the Space.
func (s *sandboxCommandStreams) serve(linkCtx context.Context, ms link.MountedStream) {
	// Bind the call to both the sandbox run and the mounted link.
	ctx, cancel := context.WithCancel(s.h.ctx)
	defer cancel()
	stopOnLinkEnd := context.AfterFunc(linkCtx, cancel)
	defer stopOnLinkEnd()

	// Authorize the peer before reading its request. A revoked peer has its
	// stream closed, which ends the call's context.
	strm, err := s.h.admit(ctx, s.b, ms)
	stopClose := context.AfterFunc(ctx, func() { _ = strm.Close() })
	defer func() {
		if stopClose() {
			_ = strm.Close()
		}
	}()
	if err != nil {
		if ctx.Err() == nil {
			s.h.le.WithError(err).WithField("remote-peer", ms.GetPeerID()).Warn("sandbox command peer refused")
		}
		return
	}

	// Hold the link while the call runs.
	_, linkRef, err := s.b.AddDirective(ctx, link.NewEstablishLinkWithPeer(ms.GetLink().GetLocalPeer(), ms.GetPeerID()), nil)
	if err != nil {
		s.h.le.WithError(err).Warn("hold link for sandbox command failed")
		return
	}
	defer linkRef.Release()
	srpc.NewServer(s.h.mux).HandleStream(ctx, strm)
}

// _ is a type assertion.
var (
	_ sandbox_command.SRPCCommandServiceServer = (*sandboxCommandHandler)(nil)
	_ directive.Handler                        = (*sandboxCommandStreams)(nil)
	_ link.MountedStreamHandler                = (*sandboxCommandStreams)(nil)
)
