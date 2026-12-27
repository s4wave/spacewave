//go:build !js

package spacewave_cli

import (
	"context"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	os_devimage "github.com/s4wave/spacewave/os/devimage"
	os_devimage_publish "github.com/s4wave/spacewave/os/devimage/publish"
)

// flowgraphDevImageArgs publishes the development image as a signed release.
type flowgraphDevImageArgs struct {
	flowgraphArgs
	// tools is the UnixFS object holding the programs built from our sources.
	tools string
	// cluster is the Cluster that runs the build.
	cluster string
	// worker optionally restricts the run to one Worker.
	worker string
	// workerPeer selects a Device peer linked to the placed Worker.
	workerPeer string
}

// BuildFlags returns the dev-image command's flags.
func (a *flowgraphDevImageArgs) BuildFlags() []cli.Flag {
	return append(a.flowgraphArgs.BuildFlags(),
		&cli.StringFlag{
			Name:        "tools",
			Usage:       "UnixFS object key holding blood/, spacewave-git and spacewave-guestbridge, built for linux/amd64",
			Required:    true,
			Destination: &a.tools,
		},
		&cli.StringFlag{Name: "cluster", Usage: "Cluster object key that runs the build", Required: true, Destination: &a.cluster},
		&cli.StringFlag{Name: "worker", Usage: "place the run on this Worker object key; its peer signs the release", Destination: &a.worker},
		&cli.StringFlag{Name: "peer-id", Usage: "peer of --worker (default: this session)", Destination: &a.workerPeer},
	)
}

// publication returns the image that the release argument and the flags describe.
func (a *flowgraphDevImageArgs) publication(releaseKey string) (*os_devimage_publish.Publication, error) {
	// Pin the downloads to the lock this binary carries.
	lock, err := os_devimage.DefaultLock()
	if err != nil {
		return nil, err
	}
	pub := &os_devimage_publish.Publication{ReleaseKey: releaseKey, ToolsKey: a.tools, Lock: lock}
	return pub, pub.Validate()
}

// Run starts a run that builds, signs and publishes the image, and prints its key.
func (a *flowgraphDevImageArgs) Run(c *cli.Context) error {
	// Describe the image before connecting to the daemon.
	if c.NArg() != 1 {
		return errors.New("one os/release object key is required")
	}
	pub, err := a.publication(c.Args().First())
	if err != nil {
		return err
	}

	// Store and start the run in one transaction as the session's peer.
	runKey := "flowgraph-run/dev-image-" + strings.ToLower(ulid.NewULID())
	return a.commit(c, runKey, func(ctx context.Context, tx world.WorldState, sender peer.ID) error {
		return pub.StartRun(ctx, tx, sender, runKey, a.cluster, runPlacement(a.worker, a.workerPeer, sender))
	})
}

// buildFlowgraphDevImageCommand builds the command that publishes the image.
func buildFlowgraphDevImageCommand() *cli.Command {
	args := &flowgraphDevImageArgs{}
	return &cli.Command{
		Name:      "dev-image",
		Usage:     "build the development image for sandboxes, sign it and move the release to it; new sandboxes then start from it",
		ArgsUsage: "<os-release-key>",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
	}
}
