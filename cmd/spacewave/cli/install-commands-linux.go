//go:build linux

package spacewave_cli

import (
	"os"
	"path/filepath"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/bldr/entrypoint/storagepath"
	launcher_install "github.com/s4wave/spacewave/core/launcher/install"
)

// appendInstallCommands adds the commands the installed Linux app runs on
// itself: uninstalling its XDG registration and applying a staged update.
func appendInstallCommands(commands []*cli.Command) []*cli.Command {
	var pid int
	var deleteData bool
	return append(
		commands,
		&cli.Command{
			Name:   "uninstall",
			Usage:  "remove the installed Spacewave app",
			Hidden: true,
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:        "delete-data",
					Usage:       "also delete local Spaces and state directory",
					Destination: &deleteData,
				},
			},
			Action: func(c *cli.Context) error {
				return runLinuxUninstall(c, deleteData)
			},
		},
		&cli.Command{
			Name:   "apply-update",
			Usage:  "replace the installed Spacewave app with this executable",
			Hidden: true,
			Flags: []cli.Flag{
				&cli.IntFlag{
					Name:        "pid",
					Usage:       "process ID of the desktop to wait for",
					Destination: &pid,
				},
			},
			Action: func(*cli.Context) error {
				return runLinuxApplyUpdate(pid)
			},
		},
	)
}

// runLinuxUninstall stops the desktop daemon and removes the installed Linux
// launcher, desktop entry, icon, and optionally the local state root.
func runLinuxUninstall(c *cli.Context, deleteData bool) error {
	// Stop the daemon serving the desktop's state root.
	stateRoot, err := storagepath.DetermineStorageRoot("spacewave")
	if err != nil {
		return err
	}
	if err := runStop(c.Context, filepath.Join(stateRoot, socketName)); err != nil {
		return err
	}

	// Remove the install, and the state root when asked.
	installer, err := launcher_install.NewInstaller()
	if err != nil {
		return err
	}
	return installer.Uninstall(stateRoot, deleteData)
}

// runLinuxApplyUpdate replaces the installed Linux app with this executable
// and its embedded helper once the desktop process pid has exited.
func runLinuxApplyUpdate(pid int) error {
	// Read this executable and the helper it carries.
	helper := launcher_install.EmbeddedHelper()
	if helper == nil {
		return errors.New("this Spacewave build carries no helper")
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}

	// Replace the install and start it.
	installer, err := launcher_install.NewInstaller()
	if err != nil {
		return err
	}
	return installer.Update(executable, launcher_install.EmbeddedVersion(), helper, pid)
}
