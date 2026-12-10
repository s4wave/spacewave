//go:build !js

package spacewave_cli

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	daemon_service "github.com/s4wave/spacewave/core/daemon/service"
)

// newServiceCommand builds the `spacewave service` command tree for managing
// user-level OS standing daemons (launchd on macOS, systemd --user on Linux).
func newServiceCommand() *cli.Command {
	// Configure shared flags for state-path, socket-path, and platform override.
	var statePath string
	var socketPath string
	var platformFlag string
	var noLoad bool
	var dryRun bool
	var idleTimeout time.Duration

	// Register install, status, and uninstall subcommands.
	return &cli.Command{
		Name:  "service",
		Usage: "manage the user-level standing Spacewave daemon service",
		Subcommands: []*cli.Command{
			{
				Name:  "install",
				Usage: "install the user-level launchd or systemd --user service for spacewave serve",
				Flags: []cli.Flag{
					statePathFlag(&statePath),
					&cli.StringFlag{
						Name:        "socket-path",
						Usage:       "optional Unix socket path override",
						Destination: &socketPath,
					},
					&cli.StringFlag{
						Name:        "platform",
						Usage:       "service format override (darwin or linux)",
						Destination: &platformFlag,
					},
					&cli.DurationFlag{
						Name:        "idle-timeout",
						Usage:       "standing daemon idle timeout (0 disables idle exit)",
						Value:       0,
						Destination: &idleTimeout,
					},
					&cli.BoolFlag{
						Name:        "no-load",
						Usage:       "write and validate the manifest without loading it into launchctl/systemctl",
						Destination: &noLoad,
					},
					&cli.BoolFlag{
						Name:        "dry-run",
						Usage:       "print the validated service manifest to stdout without writing files",
						Destination: &dryRun,
					},
				},
				Action: func(c *cli.Context) error {
					return runServiceInstall(c, statePath, socketPath, platformFlag, idleTimeout, !noLoad, dryRun)
				},
			},
			{
				Name:  "status",
				Usage: "inspect whether the user-level standing daemon service is installed and active",
				Flags: []cli.Flag{
					statePathFlag(&statePath),
					&cli.StringFlag{
						Name:        "platform",
						Usage:       "service format override (darwin or linux)",
						Destination: &platformFlag,
					},
				},
				Action: func(c *cli.Context) error {
					return runServiceStatus(c, statePath, platformFlag)
				},
			},
			{
				Name:  "uninstall",
				Usage: "unload and remove the user-level standing daemon service manifest",
				Flags: []cli.Flag{
					statePathFlag(&statePath),
					&cli.StringFlag{
						Name:        "platform",
						Usage:       "service format override (darwin or linux)",
						Destination: &platformFlag,
					},
					&cli.BoolFlag{
						Name:        "no-unload",
						Usage:       "remove the manifest file without invoking launchctl/systemctl",
						Destination: &noLoad,
					},
				},
				Action: func(c *cli.Context) error {
					return runServiceUninstall(c, statePath, platformFlag, !noLoad)
				},
			},
		},
	}
}

// buildServiceConfig resolves absolute executable and state paths for service operations.
func buildServiceConfig(
	c *cli.Context,
	statePath string,
	socketPath string,
	platformFlag string,
	idleTimeout time.Duration,
) (daemon_service.Config, error) {
	// Resolve the current spacewave executable and canonical state root.
	exe, err := os.Executable()
	if err != nil {
		return daemon_service.Config{}, errors.Wrap(err, "resolve spacewave executable")
	}
	if resolvedExe, evalErr := filepath.EvalSymlinks(exe); evalErr == nil {
		exe = resolvedExe
	}
	resolvedState, err := resolveStatePathFromContext(c, statePath)
	if err != nil {
		return daemon_service.Config{}, err
	}
	absState, err := filepath.Abs(resolvedState)
	if err != nil {
		return daemon_service.Config{}, errors.Wrap(err, "resolve absolute state path")
	}

	// Build the typed Config struct with optional platform override.
	return daemon_service.Config{
		Executable:  exe,
		StatePath:   absState,
		SocketPath:  socketPath,
		IdleTimeout: idleTimeout,
		Platform:    daemon_service.Platform(platformFlag),
	}, nil
}

// runServiceInstall renders, validates, and installs the standing user service.
func runServiceInstall(
	c *cli.Context,
	statePath string,
	socketPath string,
	platformFlag string,
	idleTimeout time.Duration,
	load bool,
	dryRun bool,
) error {
	// Build config and handle dry-run rendering without touching disk.
	cfg, err := buildServiceConfig(c, statePath, socketPath, platformFlag, idleTimeout)
	if err != nil {
		return err
	}
	if dryRun {
		rendered, renderErr := daemon_service.Render(cfg)
		if renderErr != nil {
			return renderErr
		}
		_, err = fmt.Fprint(c.App.Writer, rendered)
		return err
	}

	// Write the manifest idempotently and optionally load it into launchd/systemd.
	mgr, err := daemon_service.NewManager()
	if err != nil {
		return err
	}
	unitPath, err := mgr.Install(c.Context, cfg, load)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.App.Writer, "installed standing Spacewave service: %s\n", unitPath)
	return err
}

// runServiceStatus prints the installed and active state of the standing user service.
func runServiceStatus(c *cli.Context, statePath, platformFlag string) error {
	// Resolve config and query the platform service manager.
	cfg, err := buildServiceConfig(c, statePath, "", platformFlag, 0)
	if err != nil {
		return err
	}
	mgr, err := daemon_service.NewManager()
	if err != nil {
		return err
	}
	st, err := mgr.QueryStatus(c.Context, cfg)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(
		c.App.Writer,
		"platform=%s installed=%t active=%t unit=%s state=%s\n",
		st.Platform, st.Installed, st.Active, st.UnitPath, st.StatePath,
	)
	return err
}

// runServiceUninstall unloads and removes the standing user service manifest.
func runServiceUninstall(c *cli.Context, statePath, platformFlag string, unload bool) error {
	// Resolve config and remove the installed manifest.
	cfg, err := buildServiceConfig(c, statePath, "", platformFlag, 0)
	if err != nil {
		return err
	}
	mgr, err := daemon_service.NewManager()
	if err != nil {
		return err
	}
	if err := mgr.Uninstall(c.Context, cfg, unload); err != nil {
		return err
	}
	_, err = fmt.Fprintln(c.App.Writer, "uninstalled standing Spacewave service")
	return err
}
