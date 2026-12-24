package s4wave_sandbox

import (
	"context"
	"io"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
	stream_srpc "github.com/s4wave/spacewave/net/stream/srpc"
)

// StartCommand starts a command in the sandbox and returns once it runs.
func (r *SandboxResource) StartCommand(ctx context.Context, req *sandbox_command.StartCommandRequest) (*sandbox_command.StartCommandResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	return callHostCommands(ctx, r, req, sandbox_command.SRPCCommandServiceClient.StartCommand)
}

// AwaitCommand streams the command's output from the requested offset and ends
// with its exit. The command keeps running when the stream ends early.
func (r *SandboxResource) AwaitCommand(req *sandbox_command.AwaitCommandRequest, strm SRPCSandboxResourceService_AwaitCommandStream) error {
	// Borrow the route to the Device for the whole stream.
	ctx, cancel := context.WithCancel(strm.Context())
	defer cancel()
	commands, release, err := r.openHostCommands(ctx, cancel)
	if err != nil {
		return err
	}
	defer release()

	// Relay every event.
	events, err := commands.AwaitCommand(ctx, req)
	if err != nil {
		return errors.Wrap(err, "open sandbox command stream")
	}
	return RelayCommandEvents(events, strm.Send)
}

// WriteCommandStdin sends input to an interactive command.
func (r *SandboxResource) WriteCommandStdin(ctx context.Context, req *sandbox_command.WriteCommandStdinRequest) (*sandbox_command.WriteCommandStdinResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	return callHostCommands(ctx, r, req, sandbox_command.SRPCCommandServiceClient.WriteCommandStdin)
}

// CancelCommand asks a command to end.
func (r *SandboxResource) CancelCommand(ctx context.Context, req *sandbox_command.CancelCommandRequest) (*sandbox_command.CancelCommandResponse, error) {
	return callHostCommands(ctx, r, req, sandbox_command.SRPCCommandServiceClient.CancelCommand)
}

// ListCommands lists the commands the sandbox keeps.
func (r *SandboxResource) ListCommands(ctx context.Context, req *sandbox_command.ListCommandsRequest) (*sandbox_command.ListCommandsResponse, error) {
	return callHostCommands(ctx, r, req, sandbox_command.SRPCCommandServiceClient.ListCommands)
}

// callHostCommands makes one request to the Device hosting the sandbox. The call
// fails when the viewer's Session transport stops.
func callHostCommands[Req, Resp any](
	ctx context.Context,
	r *SandboxResource,
	req Req,
	call func(sandbox_command.SRPCCommandServiceClient, context.Context, Req) (Resp, error),
) (Resp, error) {
	// Borrow the route to the Device for this call.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	commands, release, err := r.openHostCommands(ctx, cancel)
	if err != nil {
		var none Resp
		return none, err
	}
	defer release()
	return call(commands, ctx, req)
}

// openHostCommands borrows a client of the hosting Device's command relay until
// release. Each call on it opens one Bifrost stream. A call to a Device that is
// unreachable, or that just stopped the sandbox, waits until ctx ends, so callers
// set a deadline. It calls invalidated when the viewer's Session transport stops.
func (r *SandboxResource) openHostCommands(ctx context.Context, invalidated func()) (sandbox_command.SRPCCommandServiceClient, func(), error) {
	// Refuse outside a Space, whose writers the Device admits.
	if r.spaceID == "" {
		return nil, nil, errors.New("sandbox commands require a Space")
	}

	// Address the Device that runs the sandbox now.
	route, release, err := r.borrowHostRoute(ctx, invalidated)
	if err != nil {
		return nil, nil, err
	}
	client := srpc.NewClient(stream_srpc.NewOpenStreamFunc(
		route.bus,
		CommandProtocolID(r.spaceID, r.objectKey),
		route.localPeer,
		route.devicePeer,
		0,
	))
	return sandbox_command.NewSRPCCommandServiceClient(client), release, nil
}

// CommandEventReceiver is the receiving side of an AwaitCommand stream.
type CommandEventReceiver interface {
	// Recv returns the next event, or io.EOF after the last one.
	Recv() (*sandbox_command.CommandEvent, error)
	// Close ends the stream.
	Close() error
}

// RelayCommandEvents sends every event to send and closes events. It fails when
// events ends before the command's exit, so a caller never takes a lost stream
// for a finished command.
func RelayCommandEvents(events CommandEventReceiver, send func(*sandbox_command.CommandEvent) error) error {
	defer events.Close()
	for {
		event, err := events.Recv()
		if errors.Is(err, io.EOF) {
			return errors.New("sandbox command stream ended before the command")
		}
		if err != nil {
			return err
		}
		if err := send(event); err != nil {
			return err
		}
		if event.GetExited() != nil {
			return nil
		}
	}
}
