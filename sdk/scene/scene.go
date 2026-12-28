package s4wave_scene

import (
	"context"
	"math"
	"strconv"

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
// A graph layer put over a graph layer keeps the stored pins, since only
// PinGraphNodeOp writes them.
func (s *Scene) PutLayer(layer *SceneLayer) {
	for i, existing := range s.GetLayers() {
		if existing.GetId() == layer.GetId() {
			if graph := layer.GetGraph(); graph != nil && existing.GetGraph() != nil {
				graph.Pins = existing.GetGraph().GetPins()
			}
			s.Layers[i] = layer
			return
		}
	}
	s.Layers = append(s.Layers, layer)
}

// PinGraphNode pins node in the graph layer with id at position, or unpins
// it when position is nil.
func (s *Scene) PinGraphNode(layerID, node string, position *Vec3) error {
	for _, layer := range s.GetLayers() {
		if layer.GetId() != layerID {
			continue
		}
		graph := layer.GetGraph()
		if graph == nil {
			return errors.Errorf("scene layer %q is not a graph", layerID)
		}
		if position == nil {
			delete(graph.Pins, node)
			return nil
		}
		if graph.Pins == nil {
			graph.Pins = make(map[string]*Vec3)
		}
		graph.Pins[node] = position
		return nil
	}
	return errors.Errorf("scene layer %q not found", layerID)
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
	case *SceneLayer_Graph:
		return body.Graph.Validate()
	case *SceneLayer_Flowgraph:
		return body.Flowgraph.Validate()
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

// Validate requires the Flowgraph object key.
func (l *FlowgraphLayer) Validate() error {
	if len(l.GetFlowgraphKey()) == 0 {
		return errors.Wrap(world.ErrEmptyObjectKey, "flowgraph layer")
	}
	return nil
}

// Validate requires at least one source, each naming a type, and a finite
// position for each pin.
func (l *GraphLayer) Validate() error {
	if len(l.GetSources()) == 0 {
		return errors.New("graph layer has no sources")
	}
	for _, src := range l.GetSources() {
		if len(src.GetTypeId()) == 0 {
			return errors.New("graph source names no type")
		}
	}
	for key, pos := range l.GetPins() {
		if len(key) == 0 {
			return errors.Wrap(world.ErrEmptyObjectKey, "graph pin")
		}
		if err := pos.Validate(); err != nil {
			return errors.Wrapf(err, "graph pin %q", key)
		}
	}
	return nil
}

// Validate requires a vector of finite numbers.
func (v *Vec3) Validate() error {
	if v == nil {
		return errors.New("vector is empty")
	}
	for _, c := range []float64{v.GetX(), v.GetY(), v.GetZ()} {
		if math.IsNaN(c) || math.IsInf(c, 0) {
			return errors.New("vector has a number that is not finite")
		}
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

// Validate requires a point on the Earth: a latitude and longitude in range,
// a finite height, a heading from 0 up to 360 degrees, a finite accuracy
// above zero when set, and a known anchor source.
func (a *GeodeticAnchor) Validate() error {
	// Require finite coordinates and valid geographic bounds.
	if a == nil {
		return errors.New("geodetic anchor is empty")
	}
	if math.IsInf(a.GetHeight(), 0) || math.IsNaN(a.GetHeight()) {
		return errors.New("geodetic anchor height is not finite")
	}
	switch {
	case !(a.GetLatitude() >= -90 && a.GetLatitude() <= 90):
		return errors.Errorf("latitude %v is outside -90 to 90", a.GetLatitude())
	case !(a.GetLongitude() >= -180 && a.GetLongitude() <= 180):
		return errors.Errorf("longitude %v is outside -180 to 180", a.GetLongitude())
	case !(a.GetHeading() >= 0 && a.GetHeading() < 360):
		return errors.Errorf("heading %v is outside 0 up to 360", a.GetHeading())
	}

	// Validate optional accuracy and source provenance when set.
	if a.AccuracyMeters != nil {
		acc := *a.AccuracyMeters
		if !(acc > 0) || math.IsInf(acc, 0) {
			return errors.Errorf("geodetic anchor accuracy %v is not a finite distance above zero", acc)
		}
	}
	if _, ok := GeodeticAnchorSource_name[int32(a.GetSource())]; !ok {
		return errors.Errorf("geodetic anchor source %v is not known", a.GetSource())
	}
	return nil
}

// AccuracyKnown reports whether the anchor records a finite accuracy above
// zero. An older anchor with no accuracy field returns false.
func (a *GeodeticAnchor) AccuracyKnown() bool {
	if a == nil || a.AccuracyMeters == nil {
		return false
	}
	acc := *a.AccuracyMeters
	return acc > 0 && !math.IsInf(acc, 0)
}

// Label returns the anchor source as a concise name, reading unset or older
// anchors as unknown.
func (s GeodeticAnchorSource) Label() string {
	switch s {
	case GeodeticAnchorSource_GEODETIC_ANCHOR_SOURCE_MEASURED:
		return "measured"
	case GeodeticAnchorSource_GEODETIC_ANCHOR_SOURCE_TYPED:
		return "typed"
	default:
		return "unknown"
	}
}

// IdentityTransform returns the transform that places a frame on its
// parent's origin, unrotated and unscaled.
func IdentityTransform() *Transform {
	return &Transform{Scale: 1}
}

// NewSpatialTagBlock constructs a new SpatialTag block.
func NewSpatialTagBlock() block.Block {
	return &SpatialTag{}
}

// Validate requires a known family and a finite size above zero.
func (t *SpatialTag) Validate() error {
	if _, ok := SpatialTagFamily_name[int32(t.GetFamily())]; !ok || t.GetFamily() == SpatialTagFamily_SPATIAL_TAG_FAMILY_UNKNOWN {
		return errors.Errorf("spatial tag family %v is not known", t.GetFamily())
	}
	if size := t.GetSize(); !(size > 0) || math.IsInf(size, 0) {
		return errors.Errorf("spatial tag size %v is not a finite length above zero", size)
	}
	return nil
}

// WorldTitle returns the tag's family and number, as printed under it.
func (t *SpatialTag) WorldTitle() string {
	return t.GetFamily().Label() + " #" + strconv.FormatUint(uint64(t.GetTagId()), 10)
}

// Label returns the family's name as the AprilTag library spells it.
func (f SpatialTagFamily) Label() string {
	switch f {
	case SpatialTagFamily_SPATIAL_TAG_FAMILY_TAG36H11:
		return "tag36h11"
	case SpatialTagFamily_SPATIAL_TAG_FAMILY_TAG25H9:
		return "tag25h9"
	case SpatialTagFamily_SPATIAL_TAG_FAMILY_TAG16H5:
		return "tag16h5"
	case SpatialTagFamily_SPATIAL_TAG_FAMILY_TAG_STANDARD41H12:
		return "tagStandard41h12"
	default:
		return "tag"
	}
}

// _ is a type assertion
var (
	_ block.Block = (*Scene)(nil)
	_ block.Block = (*SpatialFrame)(nil)
	_ block.Block = (*SpatialTag)(nil)
)

// _ is a type assertion
var (
	_ world.TitledBlock = (*Scene)(nil)
	_ world.TitledBlock = (*SpatialTag)(nil)
)
