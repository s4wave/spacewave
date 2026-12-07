//go:build !js

package spacewave_cli

import (
	"context"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
	"golang.org/x/term"
)

// sshArgs selects a Device and optional command for spacewave ssh.
type sshArgs struct {
	statePath  string
	sessionIdx uint
	spaceID    string
}

// newSSHCommand builds the top-level spacewave ssh command.
func newSSHCommand() *cli.Command {
	args := &sshArgs{}
	return &cli.Command{
		Name:      "ssh",
		Usage:     "open an interactive remote shell on a Spacewave Device over WebRTC",
		ArgsUsage: "<device> [command...]",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
	}
}

// newDeviceSSHCommand builds the spacewave device ssh (alias: shell) subcommand.
func newDeviceSSHCommand() *cli.Command {
	cmd := newSSHCommand()
	cmd.Aliases = []string{"shell"}
	return cmd
}

// BuildFlags returns flags for spacewave ssh.
func (a *sshArgs) BuildFlags() []cli.Flag {
	return append(
		clientFlags(&a.statePath, &a.sessionIdx),
		&cli.StringFlag{
			Name:        "space",
			Usage:       "Space ID or name (default: the only Space)",
			EnvVars:     []string{"SPACEWAVE_SPACE"},
			Destination: &a.spaceID,
		},
	)
}

// Run opens a remote-shell PTY stream to the selected Device via TerminalResourceService.
func (a *sshArgs) Run(c *cli.Context) error {
	// Require a Device name, label, or key, plus an optional remote command.
	if c.NArg() < 1 {
		return errors.New("ssh requires <device> [command...]")
	}
	target := c.Args().Get(0)
	command := strings.Join(c.Args().Slice()[1:], " ")

	// Resolve the target Device in the Space World.
	ctx := c.Context
	cols, rows := terminalDimensions()
	engine, release, spaceID, err := mountSpaceWorldEngine(ctx, c, a.statePath, a.sessionIdx, a.spaceID)
	if err != nil {
		return err
	}
	devKey, dev, err := resolveDeviceInWorld(ctx, engine, target)
	if err != nil {
		release()
		return err
	}
	if dev.GetPeerId() == "" {
		release()
		return errors.Errorf("device %s has no peer ID", devKey)
	}

	// Upsert the reusable CLI Terminal object and release the World engine.
	termKey := "terminals/cli-" + strings.TrimPrefix(devKey, "devices/")
	if err := upsertCLITerminal(ctx, engine, termKey, devKey, dev.GetLabel(), dev.GetPeerId(), command, cols, rows); err != nil {
		release()
		return err
	}
	release()

	// Mount the Terminal resource and stream the interactive PTY over WebRTC.
	uri := fsURI{sessionIdx: sessionIndex32(a.sessionIdx), spaceID: spaceID, objectKey: termKey}
	mount, err := mountObjectChain(c, a.statePath, uri, nil)
	if err != nil {
		return err
	}
	defer mount.release()
	return runInteractiveTerminal(ctx, mount)
}

// upsertCLITerminal creates or updates the Terminal object for a CLI ssh session.
func upsertCLITerminal(
	ctx context.Context,
	engine world.Engine,
	termKey, devKey, label, peerID, command string,
	cols, rows uint32,
) error {
	// Write the Terminal object targeting devKey/peerID inside one write transaction.
	now := timestamppb.New(time.Now())
	name := label
	if name == "" {
		name = strings.TrimPrefix(devKey, "devices/")
	}
	termObj := &s4wave_terminal.Terminal{
		Name:            "cli:" + name,
		TargetKind:      s4wave_terminal.TerminalTargetKind_TERMINAL_TARGET_KIND_DEVICE,
		DeviceObjectKey: devKey,
		DevicePeerId:    peerID,
		Command:         command,
		Cols:            cols,
		Rows:            rows,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	return world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Create the Terminal object when absent, otherwise update its root block.
		obj, found, err := ws.GetObject(ctx, termKey)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		if !found {
			created, _, err := world.CreateWorldObject(ctx, ws, termKey, func(cursor *block.Cursor) error {
				cursor.SetBlock(termObj, true)
				return nil
			})
			world.ReleaseObjectState(created)
			if err != nil {
				return err
			}
			return world_types.SetObjectType(ctx, ws, termKey, s4wave_terminal.TerminalTypeID)
		}
		_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(termObj, true)
			return nil
		})
		return err
	})
}

// runInteractiveTerminal attaches local stdio and window resize signals to ConnectTerminal.
func runInteractiveTerminal(ctx context.Context, mount *objectMount) error {
	// Open the bidirectional ConnectTerminal stream on the mounted Terminal resource.
	client := s4wave_terminal.NewSRPCTerminalResourceServiceClient(mount.TypedClient)
	strm, err := client.ConnectTerminal(ctx)
	if err != nil {
		return errors.Wrap(err, "connect terminal")
	}
	defer strm.CloseSend() //nolint:errcheck

	// Put local stdin into raw mode when attached to a TTY and restore on exit.
	stdinFD := int(os.Stdin.Fd()) //nolint:gosec // standard file descriptor
	if term.IsTerminal(stdinFD) {
		oldState, err := term.MakeRaw(stdinFD)
		if err == nil {
			defer func() { _ = term.Restore(stdinFD, oldState) }()
		}
	}

	// Forward local window resize events to the remote PTY.
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case <-done:
				return
			case <-winch:
				cols, rows := terminalDimensions()
				_ = strm.Send(&s4wave_terminal.TerminalFrame{
					Kind: s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_RESIZE,
					Cols: cols,
					Rows: rows,
				})
			}
		}
	}()

	// Pump stdin bytes to the remote shell until EOF or stream close.
	go func() {
		buf := make([]byte, 4096)
		for {
			n, rerr := os.Stdin.Read(buf)
			if n > 0 {
				if serr := strm.Send(&s4wave_terminal.TerminalFrame{
					Kind: s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_INPUT,
					Data: append([]byte(nil), buf[:n]...),
				}); serr != nil {
					return
				}
			}
			if rerr != nil {
				_ = strm.Send(&s4wave_terminal.TerminalFrame{
					Kind: s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_CLOSE,
				})
				return
			}
		}
	}()

	// Stream remote PTY output to stdout until EXIT, ERROR, or EOF.
	for {
		frame, err := strm.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch frame.GetKind() {
		case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_OUTPUT:
			_, _ = os.Stdout.Write(frame.GetData())
		case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR:
			return errors.New(frame.GetError())
		case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_EXIT:
			if code := frame.GetExitCode(); code != 0 {
				return cli.Exit("", int(code))
			}
			return nil
		}
	}
}

// terminalDimensions returns the current TTY size or a 80x24 fallback.
func terminalDimensions() (uint32, uint32) {
	// Query stdout's TTY dimensions when interactive.
	fd := int(os.Stdout.Fd()) //nolint:gosec // standard file descriptor
	if term.IsTerminal(fd) {
		if w, h, err := term.GetSize(fd); err == nil && w > 0 && h > 0 {
			return uint32(w), uint32(h) //nolint:gosec // positive terminal dimensions
		}
	}
	return 80, 24
}
