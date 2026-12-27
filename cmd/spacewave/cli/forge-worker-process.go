//go:build !js

package spacewave_cli

import (
	"fmt"
	"os"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// buildForgeWorkerProcessCommand controls the existing Space process binding.
// The Space runtime owns execution after this command releases its connection.
func buildForgeWorkerProcessCommand(statePath *string, sessionIdx *uint, spaceID *string, flags []cli.Flag, approved bool) *cli.Command {
	name, usage, result := "stop-worker", "disable a Forge Worker's local process binding", "Disabled"
	if approved {
		name, usage, result = "start-worker", "enable a Forge Worker's local process binding", "Enabled"
	}
	return &cli.Command{
		Name: name, Usage: usage, ArgsUsage: "<worker-key>", Flags: flags,
		Description: "The Worker must already exist and belong to this session peer. The Space runtime starts or " +
			"stops execution and retains the binding across CLI invocations.",
		Action: func(c *cli.Context) error {
			// Reject invocations without exactly one Worker key.
			if c.Args().Len() != 1 {
				return errors.New("one Worker key is required")
			}

			// Connect to the daemon and mount the target session.
			ctx := c.Context
			return withDaemonSession(ctx, c, *statePath, *sessionIdx, func(client *sdkClient, session *s4wave_session.Session) error {
				// Resolve the Space and mount its contents resource.
				sid, err := client.resolveSpaceID(ctx, session, *spaceID)
				if err != nil {
					return err
				}
				space, releaseSpace, err := client.mountSpace(ctx, session, sid)
				if err != nil {
					return err
				}
				defer releaseSpace()
				contents, releaseContents, err := client.mountSpaceContents(ctx, space)
				if err != nil {
					return err
				}
				defer releaseContents()

				// Apply the process binding and report the result.
				_, err = contents.SetProcessBinding(ctx, &s4wave_space.SetProcessBindingRequest{
					ObjectKey: c.Args().First(), TypeId: forge_worker.WorkerTypeID, Approved: approved,
				})
				if err != nil {
					return err
				}
				_, err = fmt.Fprintf(os.Stdout, "%s worker %q on this device.\n", result, c.Args().First())
				return err
			})
		},
	}
}
