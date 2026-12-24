//go:build !js

package spacewave_cli

import (
	"context"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_sandbox_devcache "github.com/s4wave/spacewave/sdk/sandbox/devcache"
)

// sandboxDevArgs selects the signed image and the repository of a development
// sandbox.
type sandboxDevArgs struct {
	// release is the os/release object to use as the root.
	release string
	// repo is the repository whose tool caches the sandbox shares.
	repo string
	// workdir is the UnixFS object to work in.
	workdir string
	// target is where the sandbox mounts the Workdir.
	target string
}

// BuildFlags returns the flags that sandbox create takes for development.
func (a *sandboxDevArgs) BuildFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "release", Usage: "os/release object key to use as the root; its signer needs approval in the Device policy (s4fs-ns)", Destination: &a.release},
		&cli.StringFlag{Name: "repo", Usage: "repository object key whose tool caches the sandbox shares; needs --workdir", Destination: &a.repo},
		&cli.StringFlag{Name: "workdir", Usage: "UnixFS object key to work in; needs --repo", Destination: &a.workdir},
		&cli.StringFlag{Name: "workdir-target", Usage: "path to mount the Workdir at", Value: "/work", Destination: &a.target},
		&cli.StringSliceFlag{Name: "ignore", Usage: "directory in the Workdir to keep on the Worker, such as node_modules; repeatable"},
	}
}

// apply sets the root, Workdir and caches in spec.
func (a *sandboxDevArgs) apply(spec *forge_sandbox.SandboxSpec, ignored []string) error {
	// Use the signed image as the root.
	if release := strings.TrimSpace(a.release); release != "" {
		if spec.GetRoot().GetSource() != nil {
			return errors.New("--root and --release both name the root filesystem")
		}
		spec.Root = &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_OsRelease{
			OsRelease: &forge_sandbox.OsReleaseRoot{ReleaseObjectKey: release},
		}}
	}

	// Mount the Workdir with the repository's caches.
	if a.repo == "" && a.workdir == "" && len(ignored) == 0 {
		return nil
	}
	return s4wave_sandbox_devcache.AddMounts(spec, a.repo, a.workdir, a.target, ignored)
}

// newSandboxFillCacheCommand builds the command that fills a sandbox's caches.
func newSandboxFillCacheCommand(statePath *string, sessionIdx *uint, spaceID *string) *cli.Command {
	var cluster, worker, workerPeer string
	return &cli.Command{
		Name:      "fill-cache",
		Usage:     "download the dependencies of a sandbox's Workdir into its caches, so that it can build offline; prints the Flowgraph run to watch",
		ArgsUsage: "<sandbox-key>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "cluster", Usage: "Cluster object key that runs the fill", Required: true, Destination: &cluster},
			&cli.StringFlag{Name: "worker", Usage: "Worker object key that will run the sandbox; needed when the Cluster has several", Destination: &worker},
			&cli.StringFlag{Name: "peer-id", Usage: "peer of --worker (default: this session)", Destination: &workerPeer},
		},
		Action: func(c *cli.Context) error {
			// Require the sandbox whose caches to fill.
			if c.NArg() != 1 {
				return errors.New("one sandbox object key is required")
			}
			sandboxKey := c.Args().First()
			runKey := "flowgraph-run/cache-fill-" + strings.ToLower(ulid.NewULID())

			// Store and start the run in one transaction as the session's peer.
			args := &flowgraphArgs{statePath: *statePath, spaceID: *spaceID, sessionIdx: int(*sessionIdx)} //nolint:gosec // a small index
			return args.commit(c, runKey, func(ctx context.Context, tx world.WorldState, sender peer.ID) error {
				var placement *forge_worker.Placement
				if worker != "" {
					pid := workerPeer
					if pid == "" {
						pid = sender.String()
					}
					placement = &forge_worker.Placement{WorkerObjectKey: worker, PeerId: pid}
				}
				return s4wave_sandbox_devcache.StartFill(ctx, tx, sender, runKey, sandboxKey, args.spaceID, cluster, placement)
			})
		},
	}
}
