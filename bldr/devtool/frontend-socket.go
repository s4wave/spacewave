//go:build !js

package devtool

import (
	"context"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	"github.com/s4wave/spacewave/bldr/util/pipesock"
	"github.com/sirupsen/logrus"
)

// FrontendSocketOptions configures a sandboxed `bldr frontend-socket` session
// serving SRPCFrontend and SandboxFrontendSync over one Unix domain socket
// without external Space World or host network access.
type FrontendSocketOptions struct {
	// WorkspaceDir is the absolute path of the CoW workspace tree.
	WorkspaceDir string
	// SDKDir is the optional absolute path of a prepared read-only SDK tree.
	SDKDir string
	// SocketPath is the Unix domain socket path served inside the sandbox.
	SocketPath string
	// ConfigPath is the project config path relative to WorkspaceDir.
	ConfigPath string
	// RoutePrefix is the browser route prefix served by Vite.
	RoutePrefix string
}

// FrontendSocketCommand constructs the `bldr frontend-socket` CLI subcommand.
func FrontendSocketCommand() *cli.Command {
	// Bind CLI flags to FrontendSocketOptions with canonical sandbox defaults.
	opts := FrontendSocketOptions{
		WorkspaceDir: bldr_sandbox.DefaultWorkspaceDir,
		SDKDir:       bldr_sandbox.DefaultSDKDir,
		SocketPath:   bldr_sandbox.DefaultFrontendSocketPath,
		ConfigPath:   "bldr.yaml",
	}
	return &cli.Command{
		Name:  "frontend-socket",
		Usage: "serve SRPCFrontend for a sandboxed Vite authoring session over one Unix socket",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "workspace",
				Usage:       "workspace directory holding the plugin source",
				Value:       opts.WorkspaceDir,
				Destination: &opts.WorkspaceDir,
			},
			&cli.StringFlag{
				Name:        "sdk",
				Usage:       "optional read-only SDK directory",
				Value:       opts.SDKDir,
				Destination: &opts.SDKDir,
			},
			&cli.StringFlag{
				Name:        "socket",
				Usage:       "Unix domain socket path to bind inside the sandbox",
				Value:       opts.SocketPath,
				Destination: &opts.SocketPath,
			},
			&cli.StringFlag{
				Name:        "config",
				Usage:       "project configuration path relative to --workspace",
				Value:       opts.ConfigPath,
				Destination: &opts.ConfigPath,
			},
			&cli.StringFlag{
				Name:        "route-prefix",
				Usage:       "same-origin route prefix for served frontend modules",
				Value:       opts.RoutePrefix,
				Destination: &opts.RoutePrefix,
			},
		},
		Action: func(c *cli.Context) error {
			// Run until SIGINT or SIGTERM so stopping the sandbox tears down Vite cleanly.
			log := logrus.New()
			log.SetOutput(os.Stderr)
			log.SetLevel(logrus.InfoLevel)
			runCtx, stop := signal.NotifyContext(c.Context, os.Interrupt, syscall.SIGTERM)
			defer stop()
			return RunFrontendSocket(runCtx, logrus.NewEntry(log), opts)
		},
	}
}

// RunFrontendSocket starts a local ephemeral devtool bus and Vite frontend
// compiler inside opts.WorkspaceDir and serves SRPCFrontend and
// SandboxFrontendSync over opts.SocketPath (mode 0600 inside a 0700 directory)
// until ctx is canceled.
func RunFrontendSocket(
	ctx context.Context,
	le *logrus.Entry,
	opts FrontendSocketOptions,
) error {
	// Normalize and validate options before opening local state or binding the socket.
	opts, err := validateFrontendSocketOptions(opts)
	if err != nil {
		return err
	}
	if le == nil {
		log := logrus.New()
		log.SetOutput(os.Stderr)
		le = logrus.NewEntry(log)
	}

	// Start a purely local ephemeral devtool bus in CoW /workspace with watch enabled.
	stateRoot := filepath.Join(opts.WorkspaceDir, ".bldr")
	if err := os.MkdirAll(stateRoot, 0o755); err != nil {
		return errors.Wrap(err, "create sandbox frontend state dir")
	}
	buildBus, err := BuildDevtoolBus(ctx, le, opts.WorkspaceDir, stateRoot, true, nil)
	if err != nil {
		return errors.Wrap(err, "start ephemeral frontend devtool bus")
	}
	defer buildBus.Release()

	// Wire the optional read-only /sdk mount and offline devcache node_modules.
	if err := attachSandboxSDK(ctx, le, opts.WorkspaceDir, stateRoot, opts.SDKDir, bldr_platform.PlatformID_JS); err != nil {
		return errors.Wrap(err, "attach sandbox sdk")
	}

	// Start the project controller against the local ephemeral World with external
	// source change notifications enabled so Vite never relies on host fsnotify.
	localRemote := &bldr_project.RemoteConfig{
		EngineId:       buildBus.worldEngineID,
		PeerId:         buildBus.peerID.String(),
		ObjectKey:      buildBus.pluginHostObjectKey,
		LinkObjectKeys: []string{buildBus.pluginHostObjectKey},
	}
	watcher, projectRef, err := buildBus.StartProjectControllerWithRemote(
		ctx,
		opts.WorkspaceDir,
		opts.ConfigPath,
		"space",
		localRemote,
		opts.RoutePrefix,
	)
	if err != nil {
		return errors.Wrap(err, "start sandbox frontend project controller")
	}
	defer projectRef.Release()
	compiler, err := watcher.WaitProjectController(ctx)
	if err != nil {
		return errors.Wrap(err, "wait sandbox frontend project controller")
	}
	service := compiler.GetFrontendService()
	if service == nil {
		return errors.New("project has no live frontend compiler")
	}

	// Register SRPCFrontend and SandboxFrontendSync on one muxed SRPC server.
	mux := srpc.NewMux()
	if err := frontend.SRPCRegisterFrontend(mux, service); err != nil {
		return errors.Wrap(err, "register SRPCFrontend server")
	}
	syncServer := newFrontendWorkspaceSync(opts.WorkspaceDir, service)
	if err := bldr_sandbox.SRPCRegisterSandboxFrontendSync(mux, syncServer); err != nil {
		return errors.Wrap(err, "register SandboxFrontendSync server")
	}
	rpcServer := srpc.NewServer(mux)

	// Bind the private per-build Unix socket with 0600 permissions inside a 0700 parent.
	if err := removeStaleUnixSocket(opts.SocketPath); err != nil {
		return err
	}
	ln, err := pipesock.ListenProtectedUnix(opts.SocketPath)
	if err != nil {
		return errors.Wrap(err, "listen frontend unix socket")
	}
	defer func() {
		_ = ln.Close()
		_ = removeStaleUnixSocket(opts.SocketPath)
	}()
	stopClose := context.AfterFunc(ctx, func() {
		_ = ln.Close()
	})
	defer stopClose()

	// Accept persistent muxed SRPC connections until ctx cancels, then join them.
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			if ctx.Err() != nil || errors.Is(acceptErr, net.ErrClosed) {
				return nil
			}
			return errors.Wrap(acceptErr, "accept frontend unix socket connection")
		}
		wg.Add(1)
		go func() {
			// Serve persistent muxed SRPC calls on this socket connection.
			defer wg.Done()
			defer func() { _ = conn.Close() }()
			mc, mcErr := srpc.NewMuxedConnWithRwc(ctx, conn, false, nil)
			if mcErr != nil {
				return
			}
			defer mc.Close()
			_ = rpcServer.AcceptMuxedConn(ctx, mc)
		}()
	}
}

// validateFrontendSocketOptions normalizes and checks FrontendSocketOptions.
func validateFrontendSocketOptions(opts FrontendSocketOptions) (FrontendSocketOptions, error) {
	// Default empty paths and validate required directory and socket paths.
	if strings.TrimSpace(opts.WorkspaceDir) == "" {
		opts.WorkspaceDir = bldr_sandbox.DefaultWorkspaceDir
	}
	if strings.TrimSpace(opts.SocketPath) == "" {
		opts.SocketPath = bldr_sandbox.DefaultFrontendSocketPath
	}
	if strings.TrimSpace(opts.ConfigPath) == "" {
		opts.ConfigPath = "bldr.yaml"
	}
	if strings.TrimSpace(opts.RoutePrefix) == "" {
		opts.RoutePrefix = "/b/fe/"
	}

	// Resolve workspace, socket, and optional SDK paths to absolute paths.
	absWS, err := filepath.Abs(opts.WorkspaceDir)
	if err != nil {
		return opts, errors.Wrap(err, "resolve workspace path")
	}
	opts.WorkspaceDir = absWS
	absSock, err := filepath.Abs(opts.SocketPath)
	if err != nil {
		return opts, errors.Wrap(err, "resolve socket path")
	}
	opts.SocketPath = absSock
	if strings.TrimSpace(opts.SDKDir) != "" {
		absSDK, err := filepath.Abs(opts.SDKDir)
		if err != nil {
			return opts, errors.Wrap(err, "resolve sdk path")
		}
		opts.SDKDir = absSDK
	}

	// Ensure config path stays inside WorkspaceDir without traversal.
	normConfig, err := bldr_sandbox.NormalizeRelativePath(filepath.ToSlash(opts.ConfigPath))
	if err != nil {
		return opts, errors.Wrap(err, "invalid config path")
	}
	opts.ConfigPath = normConfig
	return opts, nil
}

// removeStaleUnixSocket removes path only when Lstat confirms it is a Unix
// domain socket, refusing symlinks and regular files.
func removeStaleUnixSocket(socketPath string) error {
	// Inspect socketPath without following symlinks and remove only a stale socket.
	info, err := os.Lstat(socketPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return errors.Wrap(err, "inspect frontend socket path")
	}
	if info.Mode()&os.ModeSocket == 0 {
		return errors.Errorf("frontend socket path %q exists and is not a socket", socketPath)
	}
	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return errors.Wrap(err, "remove stale frontend socket")
	}
	return nil
}
