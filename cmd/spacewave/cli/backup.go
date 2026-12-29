//go:build !js

package spacewave_cli

import (
	"github.com/aperturerobotics/cli"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
)

// newBackupCommand builds the top-level backup command tree for Mac restore
// and backup operations.
func newBackupCommand(_ func() cli_entrypoint.CliBus) *cli.Command {
	return &cli.Command{
		Name:  "backup",
		Usage: "back up and restore a Mac across Spaces",
		Subcommands: []*cli.Command{
			newBackupRestoreCommand(),
		},
	}
}
