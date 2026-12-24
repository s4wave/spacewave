//go:build !js

package git_cli

import (
	"context"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/daemon"
	"github.com/s4wave/spacewave/os/guestbridge"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
	s4wave_mount "github.com/s4wave/spacewave/sdk/mount"
)

const (
	// gitSocketVar overrides the socket that serves the Git RPCs of the checkout:
	// a path, or a GuestBridge address.
	gitSocketVar = "SPACEWAVE_GIT_SOCKET"
	// daemonSocketVar is the socket of the local Spacewave daemon.
	daemonSocketVar = "SPACEWAVE_SOCKET_PATH"
	// spaceVar names the Space that holds the worktree, for the daemon.
	spaceVar = "SPACEWAVE_SPACE"
	// sessionVar is the index of the Session that lists the Space.
	sessionVar = "SPACEWAVE_SESSION_INDEX"
)

// connect opens the Git services of the checkout. Inside a sandbox the host
// serves them on a socket. Elsewhere the local daemon does.
func (c *command) connect(ctx context.Context) error {
	// Keep an open connection.
	if c.co.worktree != nil {
		return nil
	}

	// Use the socket of the sandbox.
	socket := c.vars[gitSocketVar]
	if socket == "" && c.vars[daemonSocketVar] == "" {
		if _, err := os.Stat(guestbridge.GitSocketPath); err == nil {
			socket = guestbridge.GitSocketPath
		}
	}
	if socket != "" {
		return c.co.connectBridge(ctx, socket)
	}

	// Use the daemon.
	socket = c.vars[daemonSocketVar]
	if socket == "" {
		return errNoConnection
	}
	session := uint64(1)
	if value := c.vars[sessionVar]; value != "" {
		var err error
		session, err = strconv.ParseUint(value, 10, 32)
		if err != nil {
			return errors.Wrap(err, sessionVar)
		}
	}
	return c.co.connectDaemon(ctx, socket, uint32(session), c.vars[spaceVar])
}

// orRealGit returns err, or for a checkout that nothing serves the reason to run
// a command that only reads in the real Git.
func (c *command) orRealGit(err error) error {
	if errors.Is(err, errNoConnection) {
		return unsupportedError("git " + c.name + " without a Spacewave connection")
	}
	return err
}

// connectBridge connects to a GuestBridge that forwards the Git RPCs of the
// worktree.
func (co *checkout) connectBridge(ctx context.Context, socket string) error {
	// Dial the socket.
	if !strings.Contains(socket, "://") {
		socket = "unix://" + socket
	}
	addr, err := guestbridge.ParseAddress(socket)
	if err != nil {
		return err
	}
	client, err := guestbridge_host.Dial(ctx, addr)
	if err != nil {
		return errors.Wrap(err, "connect to "+socket)
	}
	co.rels = append(co.rels, func() { _ = client.Close() })

	// Learn the Space that each call has to name.
	pong, err := client.Ping(ctx, "")
	if err != nil {
		return errors.Wrap(err, "connect to "+socket)
	}
	if pong.GetSpaceId() == "" {
		return errors.Errorf("%s does not serve a Space", socket)
	}
	forward := &bridgeClient{bridge: client, spaceID: pong.GetSpaceId()}
	co.worktree = s4wave_git.NewSRPCGitWorktreeResourceServiceClient(forward)
	co.repo = s4wave_git.NewSRPCGitRepoResourceServiceClient(forward)
	return nil
}

// connectDaemon connects to the worktree through the local daemon.
func (co *checkout) connectDaemon(ctx context.Context, socket string, session uint32, space string) error {
	// Connect to the daemon.
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return errors.Wrap(err, "connect to the Spacewave daemon")
	}
	client, err := daemon.NewClient(ctx, conn)
	if err != nil {
		return errors.Wrap(err, "connect to the Spacewave daemon")
	}
	co.rels = append(co.rels, client.Close)

	// Mount the worktree object.
	object, err := s4wave_mount.MountObject(ctx, client.Resources(), client.Root(), s4wave_mount.Target{
		SessionIdx: session,
		Space:      space,
		ObjectKey:  co.worktreeKey,
	})
	if err != nil {
		return err
	}
	co.rels = append(co.rels, object.Release)
	worktree := s4wave_git.NewSRPCGitWorktreeResourceServiceClient(object.TypedClient)

	// Open the repository it links.
	resp, err := worktree.GetRepoResource(ctx, &s4wave_git.GetRepoResourceRequest{})
	if err != nil {
		return errors.Wrap(err, "open the repository")
	}

	// Connect to it.
	ref := client.Resources().CreateResourceReference(resp.GetResourceId())
	co.rels = append(co.rels, ref.Release)
	repo, err := ref.GetClient()
	if err != nil {
		return errors.Wrap(err, "open the repository")
	}
	co.worktree = worktree
	co.repo = s4wave_git.NewSRPCGitRepoResourceServiceClient(repo)
	return nil
}

// bridgeClient sends unary RPCs through GuestBridge.ForwardSpaceRPC.
type bridgeClient struct {
	// bridge is the connection to the GuestBridge.
	bridge *guestbridge_host.Client
	// spaceID is the Space that the GuestBridge forwards to.
	spaceID string
}

// ExecCall executes one RPC.
func (b *bridgeClient) ExecCall(ctx context.Context, service, method string, in, out srpc.Message) error {
	// Forward the encoded request.
	payload, err := in.MarshalVT()
	if err != nil {
		return err
	}
	resp, err := b.bridge.ForwardSpaceRPC(ctx, &guestbridge.SpaceRPCRequest{
		SpaceId:   b.spaceID,
		ServiceId: service,
		MethodId:  method,
		Payload:   payload,
	})
	if err != nil {
		return err
	}

	// Decode the response of the method, or its error.
	if message := resp.GetErrorMessage(); message != "" {
		return errors.New(message)
	}
	return out.UnmarshalVT(resp.GetPayload())
}

// NewStream refuses a streaming RPC, which GuestBridge does not forward.
func (b *bridgeClient) NewStream(context.Context, string, string, srpc.Message) (srpc.Stream, error) {
	return nil, srpc.ErrUnimplemented
}

// _ is a type assertion.
var _ srpc.Client = (*bridgeClient)(nil)
