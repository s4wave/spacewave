// Package guest implements the in-guest GuestBridge starpc server over one
// persistent muxed virtio-vsock or private Unix domain socket connection.
package guest

import (
	"bytes"
	"context"
	"io"
	"maps"
	"math"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
	"github.com/s4wave/spacewave/os/guestbridge"
	guest_command "github.com/s4wave/spacewave/os/guestbridge/guest/command"
)

// outputDrainTimeout bounds how long output that a background child holds open
// delays the exit status of a command.
const outputDrainTimeout = 2 * time.Second

// Server serves GuestBridgeService inside a Linux KVM VM or namespace sandbox.
type Server struct {
	// defaultShell is invoked by AttachTerminal when TerminalOpen.Command is empty.
	defaultShell []string
	// spaceScope enforces single-Space RPC forwarding when configured.
	spaceScope *guestbridge.SpaceScope
	// extraCapabilities lists additional capabilities advertised in Ping.
	extraCapabilities []string
	// ui serves GuestUIInspectionService on the same persistent mux when set.
	ui *uiState
	// commands supervises commands across every connection until Close.
	commands *guest_command.Table

	// mounter makes the mounts of Mount; nil when this platform cannot.
	mounter Mounter

	// mountMtx guards mounts.
	mountMtx sync.Mutex
	// mounts maps each target the host serves to its live mount.
	mounts map[string]*activeMount
}

// NewServer constructs a guest-side GuestBridge server with optional single-Space
// RPC forwarding scope. The caller must Close it to end its commands.
func NewServer(defaultShell []string, spaceScope *guestbridge.SpaceScope, extraCapabilities ...string) *Server {
	shell := slices.Clone(defaultShell)
	if len(shell) == 0 {
		shell = []string{"/bin/sh"}
	}
	return &Server{
		defaultShell:      shell,
		spaceScope:        spaceScope,
		extraCapabilities: slices.Clone(extraCapabilities),
		commands:          guest_command.NewTable(),
		mounter:           newMounter(),
		mounts:            make(map[string]*activeMount),
	}
}

// Close refuses new commands, kills every running one and waits until their
// processes are reaped or ctx ends. Open connections stay open.
func (s *Server) Close(ctx context.Context) error {
	return s.commands.Close(ctx)
}

// SetUIBackend attaches a headless Wayland UI inspection and input backend
// served over the same persistent GuestBridge MuxedConn.
func (s *Server) SetUIBackend(backend *UIBackend) {
	s.ui = newUIState(backend)
}

// ServeRWC serves GuestBridgeService, GuestUIInspectionService and
// CommandService over one persistent muxed ReadWriteCloser until ctx cancels or
// the peer closes the stream. Commands keep running after it returns.
func (s *Server) ServeRWC(ctx context.Context, rwc io.ReadWriteCloser) error {
	// Register the services on one starpc mux.
	mux := srpc.NewMux()
	if err := guestbridge.SRPCRegisterGuestBridgeService(mux, s); err != nil {
		return errors.Wrap(err, "guestbridge: register server")
	}
	if err := guestbridge.SRPCRegisterGuestUIInspectionService(mux, s); err != nil {
		return errors.Wrap(err, "guestbridge: register ui inspection server")
	}
	if err := sandbox_command.SRPCRegisterCommandService(mux, s.commands); err != nil {
		return errors.Wrap(err, "guestbridge: register command server")
	}

	// Open one persistent muxed connection and accept substreams until close.
	mc, err := srpc.NewMuxedConnWithRwc(ctx, rwc, false, nil)
	if err != nil {
		return errors.Wrap(err, "guestbridge: open muxed server connection")
	}
	defer func() {
		if s.ui != nil {
			_, _, _ = s.ui.releaseSession("")
		}
		mc.Close()
	}()
	return srpc.NewServer(mux).AcceptMuxedConn(ctx, mc)
}

// ServeListener accepts persistent muxed GuestBridge connections on ln until
// ctx is canceled or ln is closed.
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	// Close the listener when ctx cancels so Accept unblocks immediately.
	stopClose := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stopClose()

	// Accept each host connection and serve its persistent muxed substreams.
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.Wrap(err, "guestbridge: accept connection")
		}
		wg.Go(func() {
			defer conn.Close()
			_ = s.ServeRWC(ctx, conn)
		})
	}
}

// Ping reports liveness, protocol version, guest PID, and enabled capabilities.
func (s *Server) Ping(_ context.Context, req *guestbridge.PingRequest) (*guestbridge.PingResponse, error) {
	// Collect active GuestBridge capabilities from configured subsystems.
	caps := []string{
		guestbridge.CapabilityExec,
		guestbridge.CapabilityTerminal,
		guestbridge.CapabilityCommand,
	}
	if s.spaceScope != nil && s.spaceScope.AllowedSpaceID() != "" {
		caps = append(caps, guestbridge.CapabilitySpaceRPC)
	}
	if s.ui != nil {
		caps = append(caps, guestbridge.CapabilityUIInspect)
	}
	if s.mounter != nil {
		caps = append(caps, guestbridge.CapabilityMount)
	}
	caps = append(caps, s.extraCapabilities...)
	return &guestbridge.PingResponse{
		Nonce:           req.GetNonce(),
		ProtocolVersion: guestbridge.ProtocolVersion,
		Capabilities:    caps,
		GuestPid:        clampInt32(os.Getpid()),
		SpaceId:         s.spaceScope.AllowedSpaceID(),
	}, nil
}

// Exec runs one command inside the guest and streams stdout, stderr, and the
// terminal exit code over the starpc stream.
func (s *Server) Exec(req *guestbridge.ExecRequest, stream guestbridge.SRPCGuestBridgeService_ExecStream) error {
	// Validate the command arguments before spawning a child process.
	argv := req.GetArgv()
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return errors.New("guestbridge: exec argv is required")
	}

	// Build the child command with explicit working directory, env, and stdin.
	ctx := stream.Context()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // authorized guest command over GuestBridge
	if wd := strings.TrimSpace(req.GetWorkdir()); wd != "" {
		cmd.Dir = wd
	}
	if env := req.GetEnv(); len(env) > 0 {
		cmd.Env = formatEnv(env)
	}
	guest_command.AvoidMountDeadlock(cmd)
	if len(req.GetStdin()) > 0 {
		cmd.Stdin = bytes.NewReader(req.GetStdin())
	}

	// Attach streaming stdout and stderr writers serialized onto the starpc stream.
	var sendMtx sync.Mutex
	sendEvent := func(ev *guestbridge.ExecEvent) error {
		sendMtx.Lock()
		defer sendMtx.Unlock()
		return stream.Send(ev)
	}
	cmd.Stdout = &streamChunkWriter{
		send: func(p []byte) error {
			return sendEvent(&guestbridge.ExecEvent{
				Payload: &guestbridge.ExecEvent_Stdout{Stdout: p},
			})
		},
	}
	cmd.Stderr = &streamChunkWriter{
		send: func(p []byte) error {
			return sendEvent(&guestbridge.ExecEvent{
				Payload: &guestbridge.ExecEvent_Stderr{Stderr: p},
			})
		},
	}

	// Stop waiting for output a while after the command exits or is canceled, in
	// case a background child holds the pipes open.
	cmd.WaitDelay = outputDrainTimeout

	// Run the command and send its final exit status frame.
	runErr := cmd.Run()
	if errors.Is(runErr, exec.ErrWaitDelay) {
		runErr = nil
	}
	exitCode := int32(0)
	errMsg := ""
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = clampInt32(exitErr.ExitCode())
		} else {
			exitCode = -1
			errMsg = runErr.Error()
		}
	}
	return sendEvent(&guestbridge.ExecEvent{
		Payload: &guestbridge.ExecEvent_Exit{
			Exit: &guestbridge.ExecExit{
				ExitCode:     exitCode,
				ErrorMessage: errMsg,
			},
		},
	})
}

// AttachTerminal opens a bidirectional interactive PTY session and streams I/O
// and resize events without polling.
func (s *Server) AttachTerminal(stream guestbridge.SRPCGuestBridgeService_AttachTerminalStream) error {
	// Receive the initial OPEN frame describing command, environment, and size.
	ctx := stream.Context()
	first, err := stream.Recv()
	if err != nil {
		return errors.Wrap(err, "guestbridge: receive terminal open frame")
	}
	if first.GetKind() != guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_OPEN {
		return errors.New("guestbridge: first terminal frame must be OPEN")
	}

	// Build the command from the OPEN frame or fall back to the default shell.
	open := first.GetOpen()
	argv := open.GetCommand()
	if len(argv) == 0 {
		argv = s.defaultShell
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // authorized guest command over GuestBridge
	if wd := strings.TrimSpace(open.GetWorkdir()); wd != "" {
		cmd.Dir = wd
	}
	if env := open.GetEnv(); len(env) > 0 {
		cmd.Env = formatEnv(env)
	}
	guest_command.AvoidMountDeadlock(cmd)

	// Start the command attached to a PTY (or pipe fallback on non-Unix).
	termProc, err := startPTY(cmd, open.GetCols(), open.GetRows())
	if err != nil {
		_ = stream.Send(&guestbridge.TerminalFrame{
			Kind:         guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR,
			ErrorMessage: err.Error(),
		})
		return err
	}
	defer termProc.Close()

	// Notify the host that the PTY is attached before pumping frames.
	var sendMtx sync.Mutex
	sendFrame := func(frame *guestbridge.TerminalFrame) error {
		sendMtx.Lock()
		defer sendMtx.Unlock()
		return stream.Send(frame)
	}
	if err := sendFrame(&guestbridge.TerminalFrame{
		Kind: guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_READY,
	}); err != nil {
		return err
	}

	// Pump PTY output to the host stream in the background.
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		buf := make([]byte, 8192)
		for {
			n, readErr := termProc.Read(buf)
			if n > 0 {
				chunk := slices.Clone(buf[:n])
				if err := sendFrame(&guestbridge.TerminalFrame{
					Kind: guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_OUTPUT,
					Data: chunk,
				}); err != nil {
					return
				}
			}
			if readErr != nil {
				return
			}
		}
	}()

	// Pump host INPUT, RESIZE, and CLOSE frames into the PTY until EOF or exit.
	inDone := make(chan struct{})
	go func() {
		defer close(inDone)
		for {
			frame, recvErr := stream.Recv()
			if recvErr != nil {
				_ = termProc.Terminate()
				return
			}
			switch frame.GetKind() {
			case guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_INPUT:
				if len(frame.GetData()) > 0 {
					_, _ = termProc.Write(frame.GetData())
				}
			case guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_RESIZE:
				_ = termProc.Resize(frame.GetCols(), frame.GetRows())
			case guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_CLOSE:
				_ = termProc.Terminate()
				return
			}
		}
	}()

	// Wait for the child process to exit and drain buffered PTY output before
	// closing the master fd, bounded in case a grandchild holds the slave open.
	exitCode, waitErr := termProc.Wait()
	drainTimer := time.NewTimer(outputDrainTimeout) //gostyle:timer deadline
	select {
	case <-outDone:
	case <-ctx.Done():
	case <-drainTimer.C:
	}
	drainTimer.Stop()
	_ = termProc.Close()
	<-outDone
	if waitErr != nil && exitCode == -1 {
		_ = sendFrame(&guestbridge.TerminalFrame{
			Kind:         guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR,
			ErrorMessage: waitErr.Error(),
		})
	}
	return sendFrame(&guestbridge.TerminalFrame{
		Kind:     guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_EXIT,
		ExitCode: exitCode,
	})
}

// ForwardSpaceRPC forwards one capability-scoped Space RPC to the single
// designated Space configured on this bridge, rejecting any out-of-scope Space.
func (s *Server) ForwardSpaceRPC(ctx context.Context, req *guestbridge.SpaceRPCRequest) (*guestbridge.SpaceRPCResponse, error) {
	return s.spaceScope.Forward(ctx, req)
}

// streamChunkWriter adapts an io.Writer to chunked starpc stream sends.
type streamChunkWriter struct {
	// send transmits one cloned byte slice on the Exec stream.
	send func([]byte) error
}

// Write transmits a copy of p as one stream chunk.
func (w *streamChunkWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := w.send(slices.Clone(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

// formatEnv converts an environment map into sorted KEY=VALUE entries merged
// with the current process PATH when PATH is not overridden.
func formatEnv(env map[string]string) []string {
	// Merge inherited PATH with explicit env entries and sort by key.
	merged := make(map[string]string, len(env)+1)
	if pathVal := os.Getenv("PATH"); pathVal != "" {
		merged["PATH"] = pathVal
	}
	maps.Copy(merged, env)
	keys := slices.Sorted(maps.Keys(merged))
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

// clampInt32 converts an int to int32 without overflow.
func clampInt32(n int) int32 {
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	if n < math.MinInt32 {
		return math.MinInt32
	}
	return int32(n)
}

// _ is a type assertion.
var _ guestbridge.SRPCGuestBridgeServiceServer = (*Server)(nil)
