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

// ApplyWorldOp creates the empty Scene object and sets its type.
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

	// Create the Scene object with its block.
	scene := &Scene{Name: o.GetName(), CreatedAt: o.GetTimestamp()}
	createdObject, _, err := world.CreateWorldObject(ctx, ws, o.GetObjectKey(), func(bcs *block.Cursor) error {
		bcs.SetBlock(scene, true)
		return nil
	})
	world.ReleaseObjectState(createdObject)
	if err != nil {
		return false, err
	}

	// Assign the Scene object type to the new object.
	return false, world_types.SetObjectType(ctx, ws, o.GetObjectKey(), SceneTypeID)
}

// Validate requires the Scene key and a valid layer.
func (o *PutSceneLayerOp) Validate() error {
	if len(o.GetObjectKey()) == 0 {
		return world.ErrEmptyObjectKey
	}
	if o.GetLayer() == nil {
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

// _ is a type assertion
var (
	_ world.Operation = (*CreateSceneOp)(nil)
	_ world.Operation = (*PutSceneLayerOp)(nil)
)
