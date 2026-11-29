package s4wave_scene

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
)

// NewSceneBlock constructs a new Scene block.
func NewSceneBlock() block.Block {
	return &Scene{}
}

// UnmarshalScene unmarshals a Scene from a cursor.
func UnmarshalScene(ctx context.Context, bcs *block.Cursor) (*Scene, error) {
	return block.UnmarshalBlock[Scene](ctx, bcs)
}

// Validate requires the name and a valid layer under each unique id.
func (s *Scene) Validate() error {
	if len(s.GetName()) == 0 {
		return errors.New("scene name is empty")
	}
	ids := make(map[string]struct{}, len(s.GetLayers()))
	for _, layer := range s.GetLayers() {
		if err := layer.Validate(); err != nil {
			return err
		}
		if _, dup := ids[layer.GetId()]; dup {
			return errors.Errorf("scene layer %q: duplicate id", layer.GetId())
		}
		ids[layer.GetId()] = struct{}{}
	}
	return nil
}

// PutLayer adds layer, or replaces the layer with the same id in place, so
// the order of the other layers is kept.
func (s *Scene) PutLayer(layer *SceneLayer) {
	for i, existing := range s.GetLayers() {
		if existing.GetId() == layer.GetId() {
			s.Layers[i] = layer
			return
		}
	}
	s.Layers = append(s.Layers, layer)
}

// WorldTitle returns the name, which object browsers show for the object.
func (s *Scene) WorldTitle() string {
	return s.GetName()
}

// Validate requires the id and a body.
func (l *SceneLayer) Validate() error {
	if len(l.GetId()) == 0 {
		return errors.New("scene layer id is empty")
	}
	switch body := l.GetBody().(type) {
	case *SceneLayer_Splat:
		return body.Splat.Validate()
	default:
		return errors.Errorf("scene layer %q: no body", l.GetId())
	}
}

// Validate requires the UnixFS object key and the file path.
func (l *SplatLayer) Validate() error {
	if len(l.GetObjectKey()) == 0 {
		return errors.Wrap(world.ErrEmptyObjectKey, "splat layer")
	}
	if len(l.GetPath()) == 0 {
		return errors.New("splat layer path is empty")
	}
	return nil
}

// _ is a type assertion
var _ block.Block = (*Scene)(nil)

// _ is a type assertion
var _ world.TitledBlock = (*Scene)(nil)
