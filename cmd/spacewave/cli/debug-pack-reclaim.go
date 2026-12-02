//go:build !js

package spacewave_cli

import (
	"errors"
	"fmt"

	"github.com/aperturerobotics/cli"
)

// debugPackReclaimArgs locates the running daemon for pack reclaim administration.
type debugPackReclaimArgs struct {
	// statePath locates the daemon's default socket unless --socket-path is set.
	statePath string
}

// newDebugPackReclaimCommand builds the pack reclaim mode command.
func newDebugPackReclaimCommand() *cli.Command {
	args := &debugPackReclaimArgs{}
	return &cli.Command{
		Name:      "pack-reclaim",
		Usage:     "print or set the running daemon's pack reclaim mode until it restarts",
		ArgsUsage: "[off|fenced|dry-run]",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
	}
}

// BuildFlags selects the target Unix socket without autostart or remote relay.
func (a *debugPackReclaimArgs) BuildFlags() []cli.Flag {
	return []cli.Flag{statePathFlag(&a.statePath), socketPathFlag()}
}

// Run sets the mode when one is named, and prints the mode it replaced or
// the current one.
func (a *debugPackReclaimArgs) Run(c *cli.Context) error {
	// Accept at most one mode; the daemon checks its name.
	if c.NArg() > 1 {
		return errors.New("expected at most one of: off, fenced, dry-run")
	}

	// Connect to the same protected socket used by the other debug commands.
	client, err := connectDebugTraceDaemon(c.Context, c, a.statePath, effectiveSocketPath(c, ""))
	if err != nil {
		return err
	}
	defer client.close()

	// Set or read the mode.
	prev, err := client.setPackReclaimMode(c.Context, c.Args().First())
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(c.App.Writer, prev)
	return err
}
