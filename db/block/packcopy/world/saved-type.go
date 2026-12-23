package packcopy_world

import (
	"reflect"

	block_transform "github.com/s4wave/spacewave/db/block/transform"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
)

// SaveType returns typ, a type the Typer gave, in a form that stands alone.
func (t *Typer) SaveType(typ any) ([]byte, error) {
	// Name the constructors by the types they build.
	nt, ok := typ.(*nodeType)
	if !ok || nt == nil {
		return nil, errors.Errorf("type %T is not a World typer's", typ)
	}
	saved := &SavedType{Ctor: reflect.TypeOf(nt.ctor()).String(), ObjectRoot: nt.objectRoot}
	if nt.values != nil {
		saved.Values = reflect.TypeOf(nt.values()).String()
	}

	// Save the head's transform confs, which of them decodes the block, and
	// the World root whose graph types the Objects below it.
	saved.Transforms = nt.xfrmTable
	if nt.xfrmTable == nil && nt.xfrmConf != nil {
		saved.Transforms = &bucket.ObjectRef{TransformConf: nt.xfrmConf}
	}
	if nt.world != nil {
		saved.Transforms = saved.Transforms.Clone()
		if saved.Transforms == nil {
			saved.Transforms = &bucket.ObjectRef{}
		}
		saved.Transforms.RootRef = nt.world.head.GetRootRef()
	}
	if xfrm, ok := nt.xfrm.(*block_transform.Transformer); ok {
		saved.TransformId = xfrm.GetTransformID()
	}
	return saved.MarshalVT()
}

// LoadType rebuilds a type SaveType saved, or returns false when this build
// does not know its constructors.
func (t *Typer) LoadType(data []byte) (any, bool, error) {
	// Look up the constructors by name.
	saved := &SavedType{}
	if err := saved.UnmarshalVT(data); err != nil {
		return nil, false, err
	}
	reg := walkRegistry(t.roots)
	nt := &nodeType{ctor: reg[saved.GetCtor()], objectRoot: saved.GetObjectRoot(), xfrmConf: saved.GetTransforms().GetTransformConf()}
	if nt.ctor == nil {
		return nil, false, nil
	}
	if saved.GetValues() != "" {
		if nt.values = reg[saved.GetValues()]; nt.values == nil {
			return nil, false, nil
		}
	}

	// Rebuild the transform the block decodes with.
	var err error
	nt.xfrm, nt.xfrmTable, err = t.headTransformer(saved.GetTransforms(), &block.BlockRef{TransformId: saved.GetTransformId()})
	if err != nil {
		return nil, false, err
	}

	// Find the World root it came from.
	if !saved.GetTransforms().GetRootRef().GetEmpty() {
		nt.world = t.worldRoot(saved.GetTransforms())
	}
	return nt, true, nil
}
