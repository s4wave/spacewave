package s4wave_scene

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
)

// maxFrameDepth bounds a walk up the frame tree. PlaceSpatialFrameOp only
// creates new frames, so the tree has no cycle; the bound keeps a damaged
// World from looping a reader.
const maxFrameDepth = 256

// Validate requires the Flowgraph, the node and the port.
func (l *LivePose) Validate() error {
	if len(l.GetFlowgraphKey()) == 0 {
		return errors.Wrap(world.ErrEmptyObjectKey, "live pose flowgraph")
	}
	if len(l.GetNodeId()) == 0 {
		return errors.New("live pose node id is empty")
	}
	if len(l.GetPort()) == 0 {
		return errors.New("live pose port is empty")
	}
	return nil
}

// ReadSpatialFrame reads the SpatialFrame at key, refusing a missing object.
func ReadSpatialFrame(ctx context.Context, ws world.WorldState, key string) (*SpatialFrame, error) {
	frame, err := readObjectBlock[SpatialFrame](ctx, ws, key)
	return frame, errors.Wrapf(err, "spatial frame %q", key)
}

// ReadSpatialTag reads the SpatialTag at key, refusing a missing object.
func ReadSpatialTag(ctx context.Context, ws world.WorldState, key string) (*SpatialTag, error) {
	tag, err := readObjectBlock[SpatialTag](ctx, ws, key)
	return tag, errors.Wrapf(err, "spatial tag %q", key)
}

// readObjectBlock reads the root block of the object at key as a T.
func readObjectBlock[T any, PT block.Ptr[T]](ctx context.Context, ws world.WorldState, key string) (PT, error) {
	// Hold the object while its root block is read.
	obj, err := world.MustGetObject(ctx, ws, key)
	if err != nil {
		return nil, err
	}
	defer world.ReleaseObjectState(obj)
	var out PT
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var uerr error
		out, uerr = block.UnmarshalBlock[T, PT](ctx, bcs)
		return uerr
	})
	if err == nil && out == nil {
		err = errors.New("block missing on object")
	}
	return out, err
}

// ResolvedFrame is where a SpatialFrame sits in its tree.
type ResolvedFrame struct {
	// Root is the key of the frame at the top of the tree.
	Root string
	// ToRoot maps the frame into the root through each stored Transform.
	ToRoot *Transform
	// Live is set when the frame or a frame above it names a LivePose, so
	// ToRoot holds a stored placement that a pose track overrides.
	Live bool
}

// ResolveFrame walks from the frame at key up its <spatial/parent> quads to
// the root of its tree. Each frame contributes its stored Transform, not a
// live pose.
func ResolveFrame(ctx context.Context, ws world.WorldState, key string) (*ResolvedFrame, error) {
	out := &ResolvedFrame{ToRoot: IdentityTransform()}
	for range maxFrameDepth {
		// Prepend this frame's placement in its parent.
		frame, err := ReadSpatialFrame(ctx, ws, key)
		if err != nil {
			return nil, err
		}
		out.ToRoot = frame.GetTransform().Compose(out.ToRoot)
		out.Live = out.Live || frame.GetLivePose().SizeVT() != 0

		// Stop at the frame with no parent.
		parent, found, err := world.LookupGraphObjectKey(ctx, ws, key, PredSpatialParent.String())
		if err != nil {
			return nil, err
		}
		if !found {
			out.Root = key
			return out, nil
		}
		key = parent
	}
	return nil, errors.Errorf("spatial frame %q is more than %d frames below its root", key, maxFrameDepth)
}

// PlacedFrame returns the SpatialFrame the object at key is placed in.
func PlacedFrame(ctx context.Context, ws world.WorldState, key string) (string, bool, error) {
	return world.LookupGraphObjectKey(ctx, ws, key, PredSpatialFrame.String())
}

// FrameObject returns the object placed in the SpatialFrame at key. A frame
// holds at most one object, since each placement creates its own frame.
func FrameObject(ctx context.Context, ws world.WorldState, key string) (string, bool, error) {
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("", PredSpatialFrame.String(), key, ""), 1)
	if err != nil || len(quads) == 0 {
		return "", false, err
	}
	obj, err := world.GraphValueToKey(quads[0].GetSubject())
	return obj, err == nil, err
}

// LiveFrames returns the frames whose LivePose names a node of the Flowgraph
// at flowgraphKey, through their <spatial/live> quads.
func LiveFrames(ctx context.Context, ws world.WorldState, flowgraphKey string) ([]string, error) {
	// Read the frames from the index on the Flowgraph, then decode each key.
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("", PredSpatialLive.String(), flowgraphKey, ""), 0)
	if err != nil {
		return nil, err
	}
	frames := make([]string, 0, len(quads))
	for _, q := range quads {
		key, err := world.GraphValueToKey(q.GetSubject())
		if err != nil {
			return nil, err
		}
		frames = append(frames, key)
	}
	return frames, nil
}
