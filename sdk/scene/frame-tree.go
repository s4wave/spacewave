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

// validateRawIdentifier rejects empty strings and raw ASCII control bytes
// before any trimming so delimiters such as newlines cannot corrupt keys.
func validateRawIdentifier(field, raw string) error {
	if len(raw) == 0 {
		return errors.Errorf("%s is empty", field)
	}
	for i := range len(raw) {
		b := raw[i]
		if b < 0x20 || b == 0x7f {
			return errors.Errorf("%s contains control byte 0x%02x", field, b)
		}
	}
	return nil
}

// Validate requires the Flowgraph, the node and the port with no control bytes.
func (l *LivePose) Validate() error {
	if len(l.GetFlowgraphKey()) == 0 {
		return errors.Wrap(world.ErrEmptyObjectKey, "live pose flowgraph")
	}
	if err := validateRawIdentifier("live pose flowgraph", l.GetFlowgraphKey()); err != nil {
		return err
	}
	if err := validateRawIdentifier("live pose node id", l.GetNodeId()); err != nil {
		return err
	}
	return validateRawIdentifier("live pose port", l.GetPort())
}

// AllLivePoses returns the deduplicated live pose feeds attached to f,
// starting with the primary LivePose followed by LivePoses.
func (f *SpatialFrame) AllLivePoses() []*LivePose {
	return collectLivePoses(f.GetLivePose(), f.GetLivePoses())
}

// collectLivePoses combines a primary LivePose with additional LivePoses,
// omitting empty entries and duplicate (flowgraph, node, port) feeds.
func collectLivePoses(primary *LivePose, extra []*LivePose) []*LivePose {
	// Track seen feed identities so duplicates are omitted in stable order.
	type feedKey struct {
		flowgraph string
		node      string
		port      string
	}
	seen := make(map[feedKey]struct{}, 1+len(extra))
	out := make([]*LivePose, 0, 1+len(extra))

	// Append the primary feed first, followed by each distinct additional feed.
	add := func(live *LivePose) {
		// Skip unset feeds and feeds already recorded.
		if live.SizeVT() == 0 {
			return
		}
		k := feedKey{flowgraph: live.GetFlowgraphKey(), node: live.GetNodeId(), port: live.GetPort()}
		if _, dup := seen[k]; dup {
			return
		}

		// Record the distinct feed in order.
		seen[k] = struct{}{}
		out = append(out, live)
	}
	add(primary)
	for _, live := range extra {
		add(live)
	}
	return out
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
		out.Live = out.Live || len(frame.AllLivePoses()) != 0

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

// ResolveFrameInReference resolves frameKey into referenceFrameKey using only
// read-only World lookups. Both frames must belong to the same SpatialFrame
// tree; ToRoot maps frameKey directly into referenceFrameKey's coordinates.
func ResolveFrameInReference(
	ctx context.Context,
	ws world.WorldState,
	frameKey string,
	referenceFrameKey string,
) (*ResolvedFrame, error) {
	// Reject empty or control-byte frame keys before reading World state.
	if err := validateRawIdentifier("spatial frame key", frameKey); err != nil {
		return nil, err
	}
	if err := validateRawIdentifier("reference frame key", referenceFrameKey); err != nil {
		return nil, err
	}

	// Resolve both frames up to their common tree root without mutating World.
	frameRes, err := ResolveFrame(ctx, ws, frameKey)
	if err != nil {
		return nil, err
	}
	refRes, err := ResolveFrame(ctx, ws, referenceFrameKey)
	if err != nil {
		return nil, err
	}
	if frameRes.Root != refRes.Root {
		return nil, errors.Errorf("spatial frames %q and %q do not share a root frame", frameKey, referenceFrameKey)
	}

	// Compose inverse(ref->root) * (frame->root) to express frame in ref coordinates.
	return &ResolvedFrame{
		Root:   referenceFrameKey,
		ToRoot: refRes.ToRoot.Inverse().Compose(frameRes.ToRoot),
		Live:   frameRes.Live || refRes.Live,
	}, nil
}

// ResolveParentInReference resolves the parent frame of frameKey into
// referenceFrameKey using only read-only World lookups. Composing the returned
// transform with a live Pose of frameKey expresses that observation in
// referenceFrameKey's coordinates.
func ResolveParentInReference(
	ctx context.Context,
	ws world.WorldState,
	frameKey string,
	referenceFrameKey string,
) (*Transform, error) {
	// Validate both keys before querying the frame tree.
	if err := validateRawIdentifier("spatial frame key", frameKey); err != nil {
		return nil, err
	}
	if err := validateRawIdentifier("reference frame key", referenceFrameKey); err != nil {
		return nil, err
	}

	// Look up frameKey's parent frame; a root frame maps through itself.
	parent, found, err := world.LookupGraphObjectKey(ctx, ws, frameKey, PredSpatialParent.String())
	if err != nil {
		return nil, err
	}
	if !found {
		if frameKey == referenceFrameKey {
			if _, err := ReadSpatialFrame(ctx, ws, frameKey); err != nil {
				return nil, err
			}
			return IdentityTransform(), nil
		}
		res, err := ResolveFrameInReference(ctx, ws, frameKey, referenceFrameKey)
		if err != nil {
			return nil, err
		}
		return res.ToRoot, nil
	}
	if parent == referenceFrameKey {
		if _, err := ReadSpatialFrame(ctx, ws, frameKey); err != nil {
			return nil, err
		}
		if _, err := ReadSpatialFrame(ctx, ws, referenceFrameKey); err != nil {
			return nil, err
		}
		return IdentityTransform(), nil
	}
	res, err := ResolveFrameInReference(ctx, ws, parent, referenceFrameKey)
	if err != nil {
		return nil, err
	}
	return res.ToRoot, nil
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
