package s4wave_scene

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// Validate requires the object key, the name and the timestamp.
func (o *CreateSceneOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if len(o.GetName()) == 0 {
		return errors.New("scene name is empty")
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp creates the empty Scene object and its root frame, and sets
// their types.
func (o *CreateSceneOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// Validate the request before changing World state.
	if err := o.Validate(); err != nil {
		return false, err
	}

	// Create the root frame, then the Scene that names it.
	rootKey := RootFrameKey(o.GetObjectKey())
	root := &SpatialFrame{Transform: IdentityTransform(), CreatedAt: o.GetTimestamp()}
	if err := createTypedObject(ctx, ws, rootKey, root, SpatialFrameTypeID); err != nil {
		return false, err
	}
	scene := &Scene{Name: o.GetName(), CreatedAt: o.GetTimestamp(), RootFrame: rootKey}
	return false, createTypedObject(ctx, ws, o.GetObjectKey(), scene, SceneTypeID)
}

// createTypedObject creates the object at key holding blk and sets its type.
func createTypedObject(ctx context.Context, ws world.WorldState, key string, blk block.Block, typeID string) error {
	createdObject, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
		bcs.SetBlock(blk, true)
		return nil
	})
	world.ReleaseObjectState(createdObject)
	if err != nil {
		return err
	}
	return world_types.SetObjectType(ctx, ws, key, typeID)
}

// Validate requires the Scene key and a valid layer.
func (o *PutSceneLayerOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if o.GetLayer().SizeVT() == 0 {
		return errors.New("scene layer is empty")
	}
	return o.GetLayer().Validate()
}

// ApplyWorldOp puts the layer into the Scene's block. Another writer's
// concurrent change to the Scene reruns the put against the new block, so
// neither writer's layer is lost.
func (o *PutSceneLayerOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// Validate the layer and require the target to be a Scene.
	if err := o.Validate(); err != nil {
		return false, err
	}
	if err := world_types.CheckObjectType(ctx, ws, o.GetObjectKey(), SceneTypeID); err != nil {
		return !world.IsOpRefusedError(err), err
	}
	objState, found, err := ws.GetObject(ctx, o.GetObjectKey())
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return true, err
	}
	if !found {
		return false, world.NewOpRefusedError(errors.Errorf("scene %q not found", o.GetObjectKey()))
	}

	// Put the layer into the block the object holds when the write lands.
	_, _, err = world.AccessObjectState(ctx, objState, true, func(bcs *block.Cursor) error {
		// Decode the Scene block and require it on the object.
		scene, unmarshalErr := UnmarshalScene(ctx, bcs)
		if unmarshalErr != nil {
			return world.RefuseDecodeError(unmarshalErr)
		}
		if scene == nil {
			return world.NewOpRefusedError(errors.New("scene block missing on object"))
		}

		// Put the layer and store the block.
		scene.PutLayer(o.GetLayer().CloneVT())
		bcs.SetBlock(scene, true)
		return nil
	})
	if err != nil {
		return !world.IsOpRefusedError(err), err
	}
	return false, nil
}

// Validate requires the frame and parent keys, a valid transform and the
// timestamp.
func (o *PlaceSpatialFrameOp) Validate() error {
	// Require the keys, none linking the frame to itself.
	if len(o.GetFrameKey()) == 0 {
		return errors.Wrap(world.ErrEmptyObjectKey, "spatial frame")
	}
	if len(o.GetParentKey()) == 0 {
		return errors.Wrap(world.ErrEmptyObjectKey, "spatial frame parent")
	}
	if o.GetParentKey() == o.GetFrameKey() || o.GetObjectKey() == o.GetFrameKey() {
		return errors.New("spatial frame cannot link to itself")
	}

	// Require a valid transform, live pose and timestamp.
	if err := o.GetTransform().Validate(); err != nil {
		return err
	}
	if live := o.GetLivePose(); live.SizeVT() != 0 {
		if err := live.Validate(); err != nil {
			return err
		}
	}
	for _, live := range o.GetLivePoses() {
		if err := live.Validate(); err != nil {
			return err
		}
	}
	return o.GetTimestamp().Validate(false)
}

// ApplyWorldOp creates the frame under its parent and places the object in
// it, refusing an object already placed in a frame. The frame is new, so it cannot be an ancestor of its parent and the
// tree gains no cycle. Each placement writes only its own object and quads,
// so concurrent placements never conflict.
func (o *PlaceSpatialFrameOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// Validate the request and require the parent frame and the object.
	if err := o.Validate(); err != nil {
		return false, err
	}
	if err := world_types.CheckObjectType(ctx, ws, o.GetParentKey(), SpatialFrameTypeID); err != nil {
		return !world.IsOpRefusedError(err), err
	}
	if key := o.GetObjectKey(); key != "" {
		objState, found, err := ws.GetObject(ctx, key)
		world.ReleaseObjectState(objState)
		if err != nil {
			return true, err
		}
		if !found {
			return false, world.NewOpRefusedError(errors.Errorf("object %q not found", key))
		}

		// An object sits in one frame, so a detector reads one pose for it.
		frames, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys(key, PredSpatialFrame.String(), "", ""), 1)
		if err != nil {
			return true, err
		}
		if len(frames) != 0 {
			return false, world.NewOpRefusedError(errors.Errorf("object %q is already placed", key))
		}
	}

	// Create the frame and link it to its parent and its object.
	extraLive := make([]*LivePose, 0, len(o.GetLivePoses()))
	for _, live := range o.GetLivePoses() {
		extraLive = append(extraLive, live.CloneVT())
	}
	frame := &SpatialFrame{
		Transform: o.GetTransform().CloneVT(),
		CreatedAt: o.GetTimestamp(),
		LivePose:  o.GetLivePose().CloneVT(),
		LivePoses: extraLive,
	}
	if err := createTypedObject(ctx, ws, o.GetFrameKey(), frame, SpatialFrameTypeID); err != nil {
		return false, err
	}
	if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(
		o.GetFrameKey(), PredSpatialParent.String(), o.GetParentKey(), "",
	)); err != nil {
		return true, err
	}
	if key := o.GetObjectKey(); key != "" {
		if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(
			key, PredSpatialFrame.String(), o.GetFrameKey(), "",
		)); err != nil {
			return true, err
		}
	}

	// Index a live frame under each Flowgraph whose nodes observe it.
	indexedFlowgraphs := make(map[string]struct{}, 1+len(extraLive))
	for _, live := range frame.AllLivePoses() {
		fg := live.GetFlowgraphKey()
		if _, seen := indexedFlowgraphs[fg]; seen {
			continue
		}
		indexedFlowgraphs[fg] = struct{}{}
		if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(
			o.GetFrameKey(), PredSpatialLive.String(), fg, "",
		)); err != nil {
			return true, err
		}
	}
	return false, nil
}

// Validate requires the object key, a valid tag and the timestamp.
func (o *CreateSpatialTagOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if err := o.tag().Validate(); err != nil {
		return err
	}
	return o.GetTimestamp().Validate(false)
}

// tag is the SpatialTag the operation creates.
func (o *CreateSpatialTagOp) tag() *SpatialTag {
	return &SpatialTag{
		Family:    o.GetFamily(),
		TagId:     o.GetTagId(),
		Size:      o.GetSize(),
		CreatedAt: o.GetTimestamp(),
	}
}

// ApplyWorldOp creates the SpatialTag object and sets its type.
func (o *CreateSpatialTagOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	if err := o.Validate(); err != nil {
		return false, err
	}
	return false, createTypedObject(ctx, ws, o.GetObjectKey(), o.tag(), SpatialTagTypeID)
}

// Validate requires the frame key and, when set, a valid anchor.
func (o *AnchorSpatialFrameOp) Validate() error {
	if len(o.GetFrameKey()) == 0 {
		return errors.Wrap(world.ErrEmptyObjectKey, "spatial frame")
	}
	if o.GetAnchor().SizeVT() == 0 {
		return nil
	}
	return o.GetAnchor().Validate()
}

// ApplyWorldOp sets or clears the anchor of a root SpatialFrame, refusing a
// frame with a parent, whose place comes from its parent instead.
func (o *AnchorSpatialFrameOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// Validate the anchor and require a SpatialFrame.
	if err := o.Validate(); err != nil {
		return false, err
	}
	key := o.GetFrameKey()
	if err := world_types.CheckObjectType(ctx, ws, key, SpatialFrameTypeID); err != nil {
		return !world.IsOpRefusedError(err), err
	}

	// Refuse a frame with a parent and hold the frame's object.
	_, hasParent, err := world.LookupGraphObjectKey(ctx, ws, key, PredSpatialParent.String())
	if err != nil {
		return true, err
	}
	if hasParent {
		return false, world.NewOpRefusedError(errors.Errorf("spatial frame %q has a parent", key))
	}
	objState, found, err := ws.GetObject(ctx, key)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return true, err
	}
	if !found {
		return false, world.NewOpRefusedError(errors.Errorf("spatial frame %q not found", key))
	}

	// Set the anchor in the block the object holds when the write lands.
	_, _, err = world.AccessObjectState(ctx, objState, true, func(bcs *block.Cursor) error {
		// Read the frame block, refusing a missing or unreadable one.
		frame, uerr := block.UnmarshalBlock[SpatialFrame](ctx, bcs)
		if uerr != nil {
			return world.RefuseDecodeError(uerr)
		}
		if frame == nil {
			return world.NewOpRefusedError(errors.New("spatial frame block missing on object"))
		}

		// Set or clear the anchor and write the block back.
		frame.Anchor = o.GetAnchor().CloneVT()
		bcs.SetBlock(frame, true)
		return nil
	})
	if err != nil {
		return !world.IsOpRefusedError(err), err
	}
	return false, nil
}

// Validate requires the Scene, the layer, the node and, when pinning, a
// finite position.
func (o *PinGraphNodeOp) Validate() error {
	// Require the Scene, layer and node keys; an unset position unpins.
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if len(o.GetLayerId()) == 0 {
		return errors.New("graph layer id is empty")
	}
	if len(o.GetNodeKey()) == 0 {
		return errors.Wrap(world.ErrEmptyObjectKey, "graph node")
	}
	if o.GetPosition().SizeVT() == 0 {
		return nil
	}
	return o.GetPosition().Validate()
}

// ApplyWorldOp sets or clears the one pin in the Scene's block. Another
// writer's concurrent change to the Scene reruns the pin against the new
// block, so a concurrent pin of another node is kept.
func (o *PinGraphNodeOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// Validate the pin and require the target to be a Scene.
	if err := o.Validate(); err != nil {
		return false, err
	}
	if err := world_types.CheckObjectType(ctx, ws, o.GetObjectKey(), SceneTypeID); err != nil {
		return !world.IsOpRefusedError(err), err
	}
	objState, found, err := ws.GetObject(ctx, o.GetObjectKey())
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return true, err
	}
	if !found {
		return false, world.NewOpRefusedError(errors.Errorf("scene %q not found", o.GetObjectKey()))
	}

	// Pin the node in the block the object holds when the write lands.
	_, _, err = world.AccessObjectState(ctx, objState, true, func(bcs *block.Cursor) error {
		// Read the Scene block, refusing a missing or unreadable one.
		scene, unmarshalErr := UnmarshalScene(ctx, bcs)
		if unmarshalErr != nil {
			return world.RefuseDecodeError(unmarshalErr)
		}
		if scene == nil {
			return world.NewOpRefusedError(errors.New("scene block missing on object"))
		}

		// Set or clear the pin and write the block back.
		if pinErr := scene.PinGraphNode(o.GetLayerId(), o.GetNodeKey(), o.GetPosition().CloneVT()); pinErr != nil {
			return world.NewOpRefusedError(pinErr)
		}
		bcs.SetBlock(scene, true)
		return nil
	})
	if err != nil {
		return !world.IsOpRefusedError(err), err
	}
	return false, nil
}

// _ is a type assertion
var (
	_ world.Operation = (*CreateSceneOp)(nil)
	_ world.Operation = (*PutSceneLayerOp)(nil)
	_ world.Operation = (*PlaceSpatialFrameOp)(nil)
	_ world.Operation = (*CreateSpatialTagOp)(nil)
	_ world.Operation = (*PinGraphNodeOp)(nil)
	_ world.Operation = (*AnchorSpatialFrameOp)(nil)
)
