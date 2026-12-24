package packcopy_world

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/byteslice"
	world_block "github.com/s4wave/spacewave/db/world/block"
)

// TestSavedTypesOfWrappedConstructors saves and loads root types whose
// constructors one wrapper built, as a caller that adapts a schema builds
// them. Such constructors share their code, so only the block each builds
// tells them apart.
func TestSavedTypesOfWrappedConstructors(t *testing.T) {
	// Wrap each constructor in the same closure.
	roots := make(RootTypes)
	for id, ctor := range map[string]block.Ctor{
		"blob":   blob.NewBlobBlock,
		"bytes":  byteslice.NewByteSliceBlock,
		"object": world_block.NewObjectBlock,
	} {
		roots[id] = func() block.Block { return ctor() }
	}

	// Find each by the type it builds, without the walk's own constructors.
	names := make(map[string]string)
	for id, ctor := range roots {
		name := ctorName(ctor)
		if other, ok := names[name]; ok {
			t.Fatalf("root types %s and %s are both named %s", other, id, name)
		}
		names[name] = id
	}
	reg := walkRegistry(roots)
	for id, ctor := range roots {
		name := ctorName(ctor)
		if got := ctorName(reg[name]); got != name {
			t.Fatalf("root type %s, a %s, loads as a %s", id, name, got)
		}
	}
}
