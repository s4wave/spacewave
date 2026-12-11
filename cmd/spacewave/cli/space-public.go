//go:build !js

package spacewave_cli

import (
	"os"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// newSpacePublicCommand builds the hidden space public subcommand. Most
// accounts cannot make a Space publicly readable, so the command stays out of
// the help output.
func newSpacePublicCommand(statePath *string, sessionIdx *uint) *cli.Command {
	return &cli.Command{
		Name:      "public",
		Usage:     "make a space publicly readable",
		ArgsUsage: "[space-id]",
		Hidden:    true,
		Action: func(c *cli.Context) error {
			// Connect to the daemon and resolve the Space and cloud session service.
			ctx := c.Context
			return withDaemonSession(ctx, c, *statePath, *sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
				// Resolve the Space and the session's cloud service.
				spaceID, err := client.resolveSpaceID(ctx, sess, c.Args().First())
				if err != nil {
					return err
				}
				service, err := sess.AccessSpacewaveService()
				if err != nil {
					return errors.Wrap(err, "session client")
				}

				// Mark the Space publicly readable on Spacewave Cloud.
				if _, err := service.SetSpacePublicRead(ctx, &s4wave_provider_spacewave.SetSpacePublicReadRequest{
					SpaceId: spaceID,
				}); err != nil {
					return errors.Wrap(err, "make space public")
				}
				os.Stdout.WriteString("space " + spaceID + " is publicly readable\n")
				return nil
			})
		},
	}
}
