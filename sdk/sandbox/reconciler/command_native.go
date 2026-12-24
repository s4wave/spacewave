//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/sirupsen/logrus"
)

// sandboxCommandHandler relays CommandService calls from the Space's writers to
// one running sandbox. The commands live in the sandbox, so they outlast the
// streams that carry the calls.
type sandboxCommandHandler struct {
	// attacher reaches the sandbox's command supervisor.
	attacher *guestAttacher
	// waitRevision waits until the sandbox's mounts serve a World revision.
	waitRevision func(ctx context.Context, rev uint64) error
}

// startSandboxCommandHandler serves the sandbox's commands to the Space's writers
// as startSandboxStreams does, until the returned function stops it.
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
	// Register the relay for this sandbox run.
	le = le.WithField("sandbox", objKey)
	mux := srpc.NewMux()
	if err := sandbox_command.SRPCRegisterCommandService(mux, &sandboxCommandHandler{
		attacher:     attacher,
		waitRevision: waitRevision,
	}); err != nil {
		le.WithError(err).Warn("register sandbox command service failed")
		return func() {}
	}

	// Serve it to the Space's writers.
	return startSandboxStreams(ctx, le, b, peerID, spaceID, s4wave_sandbox.CommandProtocolID(spaceID, objKey), mux)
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

// _ is a type assertion.
var _ sandbox_command.SRPCCommandServiceServer = (*sandboxCommandHandler)(nil)
