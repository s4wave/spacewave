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
	// Hold the object while its root block is read.
	obj, err := world.MustGetObject(ctx, ws, key)
	if err != nil {
		return nil, errors.Wrapf(err, "spatial frame %q", key)
	}
	defer world.ReleaseObjectState(obj)
	var frame *SpatialFrame
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var uerr error
		frame, uerr = block.UnmarshalBlock[SpatialFrame](ctx, bcs)
		return uerr
	})
	if err == nil && frame == nil {
		err = errors.New("block missing on object")
	}
	return frame, errors.Wrapf(err, "spatial frame %q", key)
}

// ResolveFrame walks from the frame at key up its <spatial/parent> quads and
// returns the root frame's key and the transform from key's frame into the
// root. Each frame contributes its stored Transform, not a live pose.
func ResolveFrame(ctx context.Context, ws world.WorldState, key string) (string, *Transform, error) {
	toRoot := IdentityTransform()
	for range maxFrameDepth {
		// Prepend this frame's placement in its parent.
		frame, err := ReadSpatialFrame(ctx, ws, key)
		if err != nil {
			return "", nil, err
		}
		toRoot = frame.GetTransform().Compose(toRoot)

		// Stop at the frame with no parent.
		parent, found, err := world.LookupGraphObjectKey(ctx, ws, key, PredSpatialParent.String())
		if err != nil {
			return "", nil, err
		}
		if !found {
			return key, toRoot, nil
		}
		key = parent
	}
	return "", nil, errors.Errorf("spatial frame %q is more than %d frames below its root", key, maxFrameDepth)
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
