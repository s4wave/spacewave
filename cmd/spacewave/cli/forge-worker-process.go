//go:build !js

package spacewave_cli

import (
	"context"
	"fmt"
	"os"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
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
			workerKey := c.Args().First()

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

				// Open a read transaction to verify the Worker before enabling it.
				var ws world.WorldState
				var sessionPeerID string
				if approved {
					info, err := session.GetSessionInfo(ctx)
					if err != nil {
						return errors.Wrap(err, "get Worker session info")
					}
					sessionPeerID = info.GetPeerId()
					engine, releaseEngine, err := client.accessWorldEngine(ctx, space)
					if err != nil {
						return err
					}
					defer releaseEngine()
					tx, err := engine.NewTransaction(ctx, false)
					if err != nil {
						return errors.Wrap(err, "new transaction")
					}
					defer tx.Discard()
					ws = tx
				}

				// Apply the process binding and report the result.
				if err := setForgeWorkerProcessBinding(ctx, ws, contents, workerKey, sessionPeerID, approved); err != nil {
					return err
				}
				_, err = fmt.Fprintf(os.Stdout, "%s worker %q on this device.\n", result, workerKey)
				return err
			})
		},
	}
}

// setForgeWorkerProcessBinding verifies that workerKey names a Worker in ws
// linked to sessionPeerID before enabling its local process binding.
func setForgeWorkerProcessBinding(
	ctx context.Context,
	ws world.WorldState,
	contents s4wave_space.SRPCSpaceContentsResourceServiceClient,
	workerKey string,
	sessionPeerID string,
	approved bool,
) error {
	// Refuse a missing object, non-Worker, or Worker linked to another peer.
	if approved {
		worker, objState, err := forge_worker.LookupWorker(ctx, ws, workerKey)
		world.ReleaseObjectState(objState)
		if err != nil {
			return errors.Wrapf(err, "lookup worker %q", workerKey)
		}
		if worker == nil {
			return errors.Errorf("worker %q not found", workerKey)
		}
		placement := &forge_worker.Placement{
			WorkerObjectKey: workerKey,
			PeerId:          sessionPeerID,
		}
		if err := placement.ValidateLinked(ctx, ws); err != nil {
			return err
		}
	}

	// Persist the requested process binding state.
	_, err := contents.SetProcessBinding(ctx, &s4wave_space.SetProcessBindingRequest{
		ObjectKey: workerKey, TypeId: forge_worker.WorkerTypeID, Approved: approved,
	})
	return err
}
