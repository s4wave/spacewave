//go:build !js

package spacewave_cli

import (
	"context"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_scene_capture "github.com/s4wave/spacewave/sdk/scene/capture"
)

// flowgraphSplatArgs makes a splat of a Drive video through a capture
// Flowgraph run.
type flowgraphSplatArgs struct {
	flowgraphArgs
	// drive is the UnixFS object holding the video.
	drive string
	// path is the video's path in drive.
	path string
	// device places every Step; its Worker must offer a graphics card.
	device string
	// cluster receives the run's Jobs.
	cluster string
	// worker optionally restricts the Jobs to one Worker.
	worker string
	// workerPeer selects a Device peer linked to the placed Worker.
	workerPeer string
	// fps is how many frames to take from each second of video.
	fps uint
	// steps is the number of training steps.
	steps uint
}

// BuildFlags returns the splat command's flags.
func (a *flowgraphSplatArgs) BuildFlags() []cli.Flag {
	return append(a.flowgraphArgs.BuildFlags(),
		&cli.StringFlag{Name: "drive", Usage: "UnixFS object key holding the video", Required: true, Destination: &a.drive},
		&cli.StringFlag{Name: "path", Usage: "video file path in the Drive", Required: true, Destination: &a.path},
		&cli.StringFlag{Name: "device", Usage: "Device object key whose Worker runs every Step", Required: true, Destination: &a.device},
		&cli.StringFlag{Name: "cluster", Usage: "Cluster object key for the run", Required: true, Destination: &a.cluster},
		&cli.StringFlag{Name: "worker", Usage: "place the run on this Worker object key", Destination: &a.worker},
		&cli.StringFlag{Name: "peer-id", Usage: "placed Worker peer (default: this session)", Destination: &a.workerPeer},
		&cli.UintFlag{Name: "fps", Usage: "frames taken from each second of video", Value: 4, Destination: &a.fps},
		&cli.UintFlag{Name: "steps", Usage: "training steps", Value: 30000, Destination: &a.steps},
	)
}

// Run stores the video object, the capture Flowgraph and its run under the
// name argument: scene/<name>/video, flowgraph/<name>, flowgraph-run/<name>,
// and the splat object the run stores, scene/<name>/splat.
func (a *flowgraphSplatArgs) Run(c *cli.Context) error {
	// Derive every key from the one name.
	if c.NArg() != 1 {
		return errors.New("one splat name is required")
	}
	name := c.Args().First()
	if a.key == "" {
		a.key = "flowgraph/" + name
	}

	// Describe the capture with this package's images.
	splat := &s4wave_scene_capture.Splat{
		Capture: s4wave_scene_capture.Capture{
			Images:          s4wave_scene_capture.DefaultImages,
			VideoKey:        "scene/" + name + "/video",
			SplatKey:        "scene/" + name + "/splat",
			DeviceKey:       a.device,
			FramesPerSecond: uint32(min(a.fps, 1<<16)),   //nolint:gosec
			TrainSteps:      uint32(min(a.steps, 1<<30)), //nolint:gosec
		},
		DriveKey:     a.drive,
		Path:         a.path,
		FlowgraphKey: a.key,
		RunKey:       "flowgraph-run/" + name,
		ClusterKey:   a.cluster,
	}

	// Store and start it in one transaction as the session's peer.
	return a.commit(c, splat.RunKey, func(ctx context.Context, tx world.WorldState, sender peer.ID) error {
		if a.worker != "" {
			pid := a.workerPeer
			if pid == "" {
				pid = sender.String()
			}
			splat.Placement = &forge_worker.Placement{WorkerObjectKey: a.worker, PeerId: pid}
		}
		return splat.Start(ctx, tx, sender)
	})
}

// buildFlowgraphSplatCommand builds the Make a splat command.
func buildFlowgraphSplatCommand() *cli.Command {
	args := &flowgraphSplatArgs{}
	return &cli.Command{
		Name:      "splat",
		Usage:     "make a splat of a Drive video: store it, create its capture Flowgraph and start the run",
		ArgsUsage: "<name>",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
	}
}
