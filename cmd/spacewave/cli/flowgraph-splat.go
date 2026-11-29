//go:build !js

package spacewave_cli

import (
	"context"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_scene_capture "github.com/s4wave/spacewave/sdk/scene/capture"
)

// flowgraphSplatArgs makes a splat of a Drive video or splat file through
// a capture Flowgraph run.
type flowgraphSplatArgs struct {
	flowgraphArgs
	// op is the Make a splat action the flags describe.
	op s4wave_scene_capture.MakeSplatOp
	// fps is how many frames to take from each second of video.
	fps uint
	// steps is the number of training steps.
	steps uint
}

// BuildFlags returns the splat command's flags.
func (a *flowgraphSplatArgs) BuildFlags() []cli.Flag {
	return append(a.flowgraphArgs.BuildFlags(),
		&cli.StringFlag{Name: "drive", Usage: "UnixFS object key holding the file", Required: true, Destination: &a.op.DriveKey},
		&cli.StringFlag{Name: "path", Usage: "video or splat file (.ply, .spz, .splat, .ksplat, .sog) in the Drive", Required: true, Destination: &a.op.Path},
		&cli.StringFlag{Name: "device", Usage: "Device object key whose Worker runs every Step", Required: true, Destination: &a.op.DeviceKey},
		&cli.StringFlag{Name: "cluster", Usage: "Cluster object key for the run (default: the Device Worker's one Cluster)", Destination: &a.op.ClusterKey},
		&cli.UintFlag{Name: "fps", Usage: "frames taken from each second of video", Value: s4wave_scene_capture.DefaultFramesPerSecond, Destination: &a.fps},
		&cli.UintFlag{Name: "steps", Usage: "training steps", Value: s4wave_scene_capture.DefaultTrainSteps, Destination: &a.steps},
	)
}

// Run applies the Make a splat action under the name argument, which names
// the source object scene/<name>/source, the Flowgraph flowgraph/<name>, its
// run flowgraph-run/<name>, and the splat object the run stores,
// scene/<name>/splat.
func (a *flowgraphSplatArgs) Run(c *cli.Context) error {
	// Describe the action from the name and flags.
	if c.NArg() != 1 {
		return errors.New("one splat name is required")
	}
	a.op.Name = c.Args().First()
	a.op.FramesPerSecond = uint32(min(a.fps, 1<<16)) //nolint:gosec
	a.op.TrainSteps = uint32(min(a.steps, 1<<30))    //nolint:gosec

	// Store and start it in one transaction as the session's peer.
	runKey := a.op.Splat(s4wave_scene_capture.DefaultImages).RunKey
	return a.commit(c, runKey, func(ctx context.Context, tx world.WorldState, sender peer.ID) error {
		_, err := a.op.ApplyWorldOp(ctx, nil, tx, sender)
		return err
	})
}

// buildFlowgraphSplatCommand builds the Make a splat command.
func buildFlowgraphSplatCommand() *cli.Command {
	args := &flowgraphSplatArgs{}
	return &cli.Command{
		Name:      "splat",
		Usage:     "make a splat of a Drive video or splat file: store it, create its capture Flowgraph and start the run",
		ArgsUsage: "<name>",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
	}
}
