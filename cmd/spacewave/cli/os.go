//go:build !js

package spacewave_cli

import (
	"slices"

	"github.com/aperturerobotics/cli"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
)

// osCommonArgs holds flags shared across spacewave os subcommands.
type osCommonArgs struct {
	// statePath is the daemon state directory.
	statePath string
	// sessionIdx is the daemon session index.
	sessionIdx uint
	// spaceID is the Space ID or name (auto-detected if only one Space).
	spaceID string
	// deviceQuery is the explicit remote OS Host Device key, label, or prefix.
	deviceQuery string
	// workspaceKey is the optional os/workspace World object key.
	workspaceKey string
	// output selects text, json, or yaml output formatting.
	output string
}

// buildOSCommonFlags builds the shared flags for spacewave os subcommands.
func buildOSCommonFlags(args *osCommonArgs, includeDevice, includeWorkspace bool) []cli.Flag {
	// Start with standard daemon client flags and Space selection.
	flags := append(
		clientFlags(&args.statePath, &args.sessionIdx),
		&cli.StringFlag{
			Name:        "space",
			Aliases:     []string{"space-id"},
			Usage:       "Space ID or name (default: the only Space)",
			EnvVars:     []string{"SPACEWAVE_SPACE"},
			Destination: &args.spaceID,
		},
	)

	// Add explicit remote OS Host Device selection when the subcommand talks to OS services.
	if includeDevice {
		flags = append(flags, &cli.StringFlag{
			Name:        "device",
			Aliases:     []string{"host"},
			Usage:       "remote OS Host Device key, label, or prefix (required; no local fallback)",
			EnvVars:     []string{"SPACEWAVE_OS_DEVICE"},
			Destination: &args.deviceQuery,
		})
	}

	// Add optional workspace selection and output format flags.
	if includeWorkspace {
		flags = append(flags, &cli.StringFlag{
			Name:        "workspace",
			Aliases:     []string{"w"},
			Usage:       "OS workspace World object key (default: the only os/workspace in the Space)",
			EnvVars:     []string{"SPACEWAVE_OS_WORKSPACE"},
			Destination: &args.workspaceKey,
		})
	}
	return append(flags, &cli.StringFlag{
		Name:        "output",
		Aliases:     []string{"o"},
		Usage:       "output format (text/json/yaml)",
		Value:       "text",
		Destination: &args.output,
	})
}

// newOSCommand builds the spacewave os command group.
func newOSCommand(_ func() cli_entrypoint.CliBus) *cli.Command {
	// Assemble the OS persistent run subcommands.
	var common osCommonArgs
	runFlags := buildOSCommonFlags(&common, true, true)
	return &cli.Command{
		Name:  "os",
		Usage: "plan, build and inspect OS images on a Linux Device",
		Subcommands: []*cli.Command{
			newOSConfigCommand(&common, slices.Clone(runFlags)),
			newOSBuildCommand(false),
			newOSBuildCommand(true),
			newOSRunsCommand(&common, slices.Clone(runFlags)),
			newOSInspectCommand(&common, slices.Clone(runFlags)),
			newOSWatchCommand(&common, slices.Clone(runFlags)),
			newOSLogsCommand(&common, slices.Clone(runFlags)),
			newOSBrowseCommand(&common, slices.Clone(runFlags)),
			newOSCatCommand(&common, slices.Clone(runFlags)),
			newOSFlashCommand(&common, slices.Clone(runFlags)),
			newOSQemuCommand(&common, slices.Clone(runFlags)),
			newOSCancelCommand(&common, slices.Clone(runFlags)),
		},
	}
}
