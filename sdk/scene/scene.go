package s4wave_scene

import (
	"context"
	"math"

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

// Validate requires the name, the root frame and a valid layer under each
// unique id.
func (s *Scene) Validate() error {
	// Require the name and the root frame.
	if len(s.GetName()) == 0 {
		return errors.New("scene name is empty")
	}
	if len(s.GetRootFrame()) == 0 {
		return errors.Wrap(world.ErrEmptyObjectKey, "scene root frame")
	}

	// Require each layer valid under a unique id.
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

// NewSpatialFrameBlock constructs a new SpatialFrame block.
func NewSpatialFrameBlock() block.Block {
	return &SpatialFrame{}
}

// Validate requires a valid transform.
func (f *SpatialFrame) Validate() error {
	return f.GetTransform().Validate()
}

// unitTolerance is how far a quaternion's squared length may be from one:
// a quaternion a float32 renderer wrote back, normalized there.
const unitTolerance = 1e-6

// Validate requires finite numbers, a scale above zero and, when set, a
// unit orientation.
func (t *Transform) Validate() error {
	// Require a transform of finite numbers.
	if t == nil {
		return errors.New("transform is empty")
	}
	p, q := t.GetPosition(), t.GetOrientation()
	for _, v := range []float64{
		p.GetX(), p.GetY(), p.GetZ(),
		q.GetX(), q.GetY(), q.GetZ(), q.GetW(),
		t.GetScale(),
	} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return errors.New("transform has a number that is not finite")
		}
	}

	// Require a positive scale and a unit orientation.
	if t.GetScale() <= 0 {
		return errors.Errorf("transform scale %v is not above zero", t.GetScale())
	}
	if q != nil {
		n := q.GetX()*q.GetX() + q.GetY()*q.GetY() + q.GetZ()*q.GetZ() + q.GetW()*q.GetW()
		if math.Abs(n-1) > unitTolerance {
			return errors.Errorf("transform orientation has squared length %v, not 1", n)
		}
	}
	return nil
}

// IdentityTransform returns the transform that places a frame on its
// parent's origin, unrotated and unscaled.
func IdentityTransform() *Transform {
	return &Transform{Scale: 1}
}

// _ is a type assertion
var (
	_ block.Block = (*Scene)(nil)
	_ block.Block = (*SpatialFrame)(nil)
)

// _ is a type assertion
var _ world.TitledBlock = (*Scene)(nil)
