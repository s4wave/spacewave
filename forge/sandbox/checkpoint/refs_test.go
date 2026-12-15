package forge_sandbox_checkpoint

import (
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// buildTestRefs returns one distinct block ref per name.
func buildTestRefs(t *testing.T, names ...string) []*block.BlockRef {
	// Hash each name into its own block ref.
	t.Helper()
	refs := make([]*block.BlockRef, len(names))
	for i, name := range names {
		ref, err := block.BuildBlockRef([]byte(name), nil)
		if err != nil {
			t.Fatal(err)
		}
		refs[i] = ref
	}
	return refs
}

// TestCheckpointRecordEdges checks that a SandboxCheckpoint lists its overlay
// root, manifest block, thumbnail and inline manifest chunks as graph edges,
// that a VmStateManifest lists its chunks, and that each id maps back.
func TestCheckpointRecordEdges(t *testing.T) {
	// Build refs for every block a checkpoint can name.
	refs := buildTestRefs(t, "overlay", "manifest", "thumbnail", "chunk0", "chunk1")
	overlay, manifest, thumb, chunk0, chunk1 := refs[0], refs[1], refs[2], refs[3], refs[4]
	chunks := func() []*VmStateChunk {
		return []*VmStateChunk{{BlockRef: chunk0}, {BlockRef: chunk1}}
	}

	// Extract the edges a put of each record would record.
	for _, c := range []struct {
		name string
		blk  any
		want []*block.BlockRef
	}{
		{"manifest", &VmStateManifest{Chunks: chunks()}, []*block.BlockRef{chunk0, chunk1}},
		{"empty manifest", &VmStateManifest{}, nil},
		{"checkpoint", &SandboxCheckpoint{
			OverlayRootRef:     overlay,
			VmStateManifestRef: manifest,
			VmStateManifest:    &VmStateManifest{Chunks: chunks()},
			ThumbnailRef:       thumb,
		}, []*block.BlockRef{overlay, manifest, thumb, chunk0, chunk1}},
		{"overlay only", &SandboxCheckpoint{OverlayRootRef: overlay}, []*block.BlockRef{overlay}},
		{"empty checkpoint", &SandboxCheckpoint{}, nil},
	} {
		got, err := block.ExtractBlockRefs(c.blk)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.EqualFunc(got, c.want, (*block.BlockRef).EqualsRef) {
			t.Fatalf("%s edges = %v, want %v", c.name, got, c.want)
		}
	}

	// Apply every checkpoint edge to a record with empty chunk slots.
	src := &SandboxCheckpoint{
		OverlayRootRef:     overlay,
		VmStateManifestRef: manifest,
		VmStateManifest:    &VmStateManifest{Chunks: chunks()},
		ThumbnailRef:       thumb,
	}
	edges, err := src.GetBlockRefs()
	if err != nil {
		t.Fatal(err)
	}
	dst := &SandboxCheckpoint{VmStateManifest: &VmStateManifest{Chunks: []*VmStateChunk{{}, {}}}}
	for id, ref := range edges {
		if err := dst.ApplyBlockRef(id, ref); err != nil {
			t.Fatal(err)
		}
	}

	// Expect the applied record to list the same edges in the same order.
	got, err := block.ExtractBlockRefs(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(got, []*block.BlockRef{overlay, manifest, thumb, chunk0, chunk1}, (*block.BlockRef).EqualsRef) {
		t.Fatalf("applied checkpoint edges = %v", got)
	}

	// Expect the manifest constructor at field 5 and the overlay FSNode at 4.
	if _, ok := dst.GetBlockRefCtor(5)().(*VmStateManifest); !ok {
		t.Fatal("manifest ref ctor does not build a VmStateManifest")
	}
	if dst.GetBlockRefCtor(4) == nil || dst.GetBlockRefCtor(9) != nil {
		t.Fatal("unexpected overlay or thumbnail ref ctor")
	}
}
