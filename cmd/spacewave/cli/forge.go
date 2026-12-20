//go:build !js

package spacewave_cli

import (
	"os"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/identity"
	identity_world "github.com/s4wave/spacewave/identity/world"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// newForgeCommand builds the forge command group.
func newForgeCommand(getBus func() cli_entrypoint.CliBus) *cli.Command {
	// Declare the shared forge flags and return the command group.
	var statePath string
	var sessionIdx uint
	var spaceID string
	commonFlags := append(
		clientFlags(&statePath, &sessionIdx),
		&cli.StringFlag{
			Name:        "space",
			Aliases:     []string{"space-id"},
			Usage:       "space ID (auto-detected if only one space)",
			EnvVars:     []string{"SPACEWAVE_SPACE"},
			Destination: &spaceID,
		},
	)
	return &cli.Command{
		Name:  "forge",
		Usage: "manage forge entities (clusters, jobs, workers)",
		Subcommands: []*cli.Command{
			buildForgeCreateClusterCommand(&statePath, &sessionIdx, &spaceID, slices.Clone(commonFlags)),
			buildForgeCreateJobCommand(&statePath, &sessionIdx, &spaceID, slices.Clone(commonFlags)),
			buildForgeCreateWorkerCommand(&statePath, &sessionIdx, &spaceID, slices.Clone(commonFlags)),
			buildForgeShowExecutionCommand(&statePath, &sessionIdx, &spaceID, slices.Clone(commonFlags)),
			buildForgeWorkerProcessCommand(&statePath, &sessionIdx, &spaceID, slices.Clone(commonFlags), true),
			buildForgeWorkerProcessCommand(&statePath, &sessionIdx, &spaceID, slices.Clone(commonFlags), false),
		},
	}
}

// buildForgeCreateClusterCommand builds the forge create-cluster subcommand.
func buildForgeCreateClusterCommand(statePath *string, sessionIdx *uint, spaceID *string, commonFlags []cli.Flag) *cli.Command {
	var name string
	return &cli.Command{
		Name:      "create-cluster",
		Usage:     "create a forge cluster in a space",
		ArgsUsage: "<key>",
		Flags: append(commonFlags, &cli.StringFlag{
			Name:        "name",
			Usage:       "cluster name",
			Destination: &name,
		}),
		Action: func(c *cli.Context) error {
			// Require a cluster key and connect to the daemon.
			key := c.Args().First()
			if key == "" {
				return errors.New("cluster key required")
			}
			ctx := c.Context
			return withDaemonSession(ctx, c, *statePath, *sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
				// Build the session keypair the Cluster links to.
				info, err := sess.GetSessionInfo(ctx)
				if err != nil {
					return errors.Wrap(err, "get Cluster session info")
				}
				keypair, entityPeerID, err := sessionKeypair(info, "Cluster")
				if err != nil {
					return err
				}

				// Resolve the Space ID.
				sid, err := client.resolveSpaceID(ctx, sess, *spaceID)
				if err != nil {
					return err
				}

				// Mount the Space service.
				spaceSvc, spaceCleanup, err := client.mountSpace(ctx, sess, sid)
				if err != nil {
					return err
				}
				defer spaceCleanup()

				// Open the World engine.
				engine, engineCleanup, err := client.accessWorldEngine(ctx, spaceSvc)
				if err != nil {
					return err
				}
				defer engineCleanup()

				// Open a write transaction.
				tx, err := engine.NewTransaction(ctx, true)
				if err != nil {
					return errors.Wrap(err, "new transaction")
				}
				defer tx.Discard()

				// Store the session keypair before the Cluster links its peer by
				// ID: a hash-based peer ID cannot be turned back into a keypair.
				// An existing keypair is kept.
				if _, err := identity_world.EnsureKeypairsExist(ctx, tx, entityPeerID, []*identity.Keypair{keypair}, false); err != nil {
					return errors.Wrap(err, "store Cluster session keypair")
				}

				// Apply the cluster create operation.
				op := forge_cluster.NewClusterCreateOp(key, name, entityPeerID)
				_, _, err = tx.ApplyWorldOp(ctx, op, entityPeerID)
				if err != nil {
					return errors.Wrap(err, "create cluster")
				}

				// Commit the cluster create.
				if err := tx.Commit(ctx); err != nil {
					return errors.Wrap(err, "commit transaction")
				}

				// Report that the cluster was created.
				os.Stdout.WriteString("Created cluster \"" + key + "\".\n")
				return nil
			})
		},
	}
}

// buildForgeCreateJobCommand builds the forge create-job subcommand.
func buildForgeCreateJobCommand(statePath *string, sessionIdx *uint, spaceID *string, commonFlags []cli.Flag) *cli.Command {
	var name string
	return &cli.Command{
		Name:      "create-job",
		Usage:     "create a forge job in a space",
		ArgsUsage: "<key>",
		Flags: append(commonFlags, &cli.StringFlag{
			Name:        "name",
			Usage:       "job name",
			Destination: &name,
		}),
		Action: func(c *cli.Context) error {
			// Require a job key and connect to the daemon.
			key := c.Args().First()
			if key == "" {
				return errors.New("job key required")
			}
			ctx := c.Context
			return withDaemonSession(ctx, c, *statePath, *sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
				// Resolve the Space ID.
				sid, err := client.resolveSpaceID(ctx, sess, *spaceID)
				if err != nil {
					return err
				}

				// Mount the Space service.
				spaceSvc, spaceCleanup, err := client.mountSpace(ctx, sess, sid)
				if err != nil {
					return err
				}
				defer spaceCleanup()

				// Open the World engine.
				engine, engineCleanup, err := client.accessWorldEngine(ctx, spaceSvc)
				if err != nil {
					return err
				}
				defer engineCleanup()

				// Open a write transaction.
				tx, err := engine.NewTransaction(ctx, true)
				if err != nil {
					return errors.Wrap(err, "new transaction")
				}
				defer tx.Discard()

				// Create a job with no tasks.
				// Tasks can be added later.
				njob := &forge_job.Job{
					JobState:  forge_job.State_JobState_PENDING,
					Timestamp: timestamppb.New(time.Now()),
				}
				var createdObject world.ObjectState
				createdObject, _, err = world.CreateWorldObject(ctx, tx, key, func(bcs *block.Cursor) error {
					bcs.ClearAllRefs()
					bcs.SetBlock(njob, true)
					return nil
				})
				world.ReleaseObjectState(createdObject)
				if err != nil {
					return errors.Wrap(err, "create job object")
				}
				err = world_types.SetObjectType(ctx, tx, key, forge_job.JobTypeID)
				if err != nil {
					return errors.Wrap(err, "set job type")
				}

				// Commit the job create.
				if err := tx.Commit(ctx); err != nil {
					return errors.Wrap(err, "commit transaction")
				}

				// Report that the job was created.
				os.Stdout.WriteString("Created job \"" + key + "\".\n")
				return nil
			})
		},
	}
}

// buildForgeShowExecutionCommand builds the forge show-execution subcommand.
func buildForgeShowExecutionCommand(statePath *string, sessionIdx *uint, spaceID *string, commonFlags []cli.Flag) *cli.Command {
	return &cli.Command{
		Name:      "show-execution",
		Usage:     "show a forge execution's state and the plugin it waits for",
		ArgsUsage: "<key>",
		Flags:     commonFlags,
		Action: func(c *cli.Context) error {
			// Require an execution key and connect to the daemon.
			key := c.Args().First()
			if key == "" {
				return errors.New("execution key required")
			}
			ctx := c.Context
			return withDaemonSession(ctx, c, *statePath, *sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
				// Resolve the execution Space and retain its mounted service.
				sid, err := client.resolveSpaceID(ctx, sess, *spaceID)
				if err != nil {
					return err
				}
				spaceSvc, spaceCleanup, err := client.mountSpace(ctx, sess, sid)
				if err != nil {
					return err
				}
				defer spaceCleanup()

				// Open the World engine that holds the execution record.
				engine, engineCleanup, err := client.accessWorldEngine(ctx, spaceSvc)
				if err != nil {
					return err
				}
				defer engineCleanup()

				// Read the execution in a read transaction.
				tx, err := engine.NewTransaction(ctx, false)
				if err != nil {
					return errors.Wrap(err, "new transaction")
				}
				defer tx.Discard()
				exec, objState, err := forge_execution.LookupExecution(ctx, tx, key)
				world.ReleaseObjectState(objState)
				if err != nil {
					return errors.Wrapf(err, "lookup execution %q", key)
				}

				// Report the state, what the execution waits for, and any failure.
				fields := [][2]string{
					{"Key", key},
					{"State", strings.TrimPrefix(exec.GetExecutionState().String(), "ExecutionState_")},
				}
				switch reason := exec.GetWaiting().GetReason().(type) {
				case *forge_target.Waiting_PluginId:
					fields = append(fields, [2]string{"Waiting for plugin", reason.PluginId + " (not loaded; see spacewave plugin list)"})
				case *forge_target.Waiting_Capacity:
					fields = append(fields, [2]string{"Waiting for", reason.Capacity.Describe()})
				}
				if failErr := exec.GetResult().GetFailError(); failErr != "" {
					fields = append(fields, [2]string{"Error", failErr})
				}
				writeFields(os.Stdout, fields)
				return nil
			})
		},
	}
}

// buildForgeCreateWorkerCommand builds the forge create-worker subcommand.
func buildForgeCreateWorkerCommand(statePath *string, sessionIdx *uint, spaceID *string, commonFlags []cli.Flag) *cli.Command {
	var name, peerID, clusterKey string
	return &cli.Command{
		Name:      "create-worker",
		Usage:     "create and cluster-assign a Forge Worker for one session peer",
		ArgsUsage: "<key>",
		Flags: append(commonFlags,
			&cli.StringFlag{
				Name:        "name",
				Usage:       "worker name",
				Required:    true,
				Destination: &name,
			},
			&cli.StringFlag{
				Name:        "peer-id",
				Usage:       "exact session peer that will run the Worker",
				Required:    true,
				Destination: &peerID,
			},
			&cli.StringFlag{
				Name:        "cluster",
				Usage:       "existing Cluster object key",
				Required:    true,
				Destination: &clusterKey,
			},
		),
		Action: func(c *cli.Context) error {
			// Require a worker key, peer ID, and Cluster key.
			key := strings.TrimSpace(c.Args().First())
			if key == "" {
				return errors.New("worker key required")
			}
			peerID = strings.TrimSpace(peerID)
			if peerID == "" {
				return errors.New("worker peer ID required")
			}
			clusterKey = strings.TrimSpace(clusterKey)
			if clusterKey == "" {
				return errors.New("worker Cluster required")
			}

			// Connect to the daemon.
			ctx := c.Context
			return withDaemonSession(ctx, c, *statePath, *sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
				// Verify the mounted Session matches the requested Worker peer ID.
				info, err := sess.GetSessionInfo(ctx)
				if err != nil {
					return errors.Wrap(err, "get Worker session info")
				}
				if info.GetPeerId() != peerID {
					return errors.Errorf(
						"worker peer %q does not match mounted session peer %q",
						peerID,
						info.GetPeerId(),
					)
				}

				// Build the session keypair and parse the worker peer.
				keypair, workerPeerID, err := sessionKeypair(info, "Worker")
				if err != nil {
					return err
				}

				// Resolve the Space and open the World engine.
				sid, err := client.resolveSpaceID(ctx, sess, *spaceID)
				if err != nil {
					return err
				}
				spaceSvc, spaceCleanup, err := client.mountSpace(ctx, sess, sid)
				if err != nil {
					return err
				}
				defer spaceCleanup()
				engine, engineCleanup, err := client.accessWorldEngine(ctx, spaceSvc)
				if err != nil {
					return err
				}
				defer engineCleanup()

				// Open a write transaction.
				tx, err := engine.NewTransaction(ctx, true)
				if err != nil {
					return errors.Wrap(err, "new transaction")
				}
				defer tx.Discard()

				// Create the worker, assign it to the Cluster, and commit.
				if _, _, err = tx.ApplyWorldOp(
					ctx,
					forge_worker.NewWorkerCreateOp(key, name, []*identity.Keypair{keypair}),
					workerPeerID,
				); err != nil {
					return errors.Wrap(err, "create worker")
				}
				if _, _, err = tx.ApplyWorldOp(
					ctx,
					forge_cluster.NewClusterAssignWorkerOp(clusterKey, key),
					workerPeerID,
				); err != nil {
					return errors.Wrap(err, "assign worker to Cluster")
				}
				if err := tx.Commit(ctx); err != nil {
					return errors.Wrap(err, "commit transaction")
				}

				// Report that the worker was created.
				os.Stdout.WriteString("Created worker \"" + key + "\" in Cluster \"" + clusterKey + "\".\n")
				return nil
			})
		},
	}
}

// sessionKeypair builds the identity Keypair of the mounted session peer. A
// hash-based peer ID matches its public key only through the session's key
// bundle, so the bundle is carried when present. role names the object the
// keypair is linked to in errors.
func sessionKeypair(info *s4wave_session.GetSessionInfoResponse, role string) (*identity.Keypair, peer.ID, error) {
	// Require the session public key the keypair records.
	publicKeyPEM := strings.TrimSpace(info.GetCryptoInfo().GetPublicKeyPem())
	if publicKeyPEM == "" {
		return nil, "", errors.Errorf("mounted %s session has no public key", role)
	}

	// Validate the keypair, which checks a bundle against the peer ID.
	keypair := &identity.Keypair{
		PeerId:    info.GetPeerId(),
		PubKey:    publicKeyPEM,
		KeyBundle: info.GetCryptoInfo().GetKeyBundle(),
	}
	if err := keypair.Validate(); err != nil {
		return nil, "", errors.Wrapf(err, "validate %s session keypair", role)
	}
	peerID, err := keypair.ParsePeerID()
	if err != nil {
		return nil, "", errors.Wrapf(err, "parse %s session peer", role)
	}
	return keypair, peerID, nil
}
