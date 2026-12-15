package s4wave_sandbox

import (
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// TestSandboxRecordEdges checks that a Sandbox root lists its crash log and
// display thumbnail blocks as graph edges and maps them back by field id.
func TestSandboxRecordEdges(t *testing.T) {
	// Build refs for the crash log and thumbnail blocks.
	logRef, err := block.BuildBlockRef([]byte("crash log"), nil)
	if err != nil {
		t.Fatal(err)
	}
	thumbRef, err := block.BuildBlockRef([]byte("thumbnail"), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Extract the edges a put of each Sandbox record would record.
	for _, c := range []struct {
		name string
		sb   *Sandbox
		want []*block.BlockRef
	}{
		{"both", &Sandbox{LastCrashLogRef: logRef, LastDisplayThumbnailRef: thumbRef}, []*block.BlockRef{logRef, thumbRef}},
		{"thumbnail only", &Sandbox{LastDisplayThumbnailRef: thumbRef}, []*block.BlockRef{thumbRef}},
		{"empty", &Sandbox{}, nil},
	} {
		refs, err := block.ExtractBlockRefs(c.sb)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.EqualFunc(refs, c.want, (*block.BlockRef).EqualsRef) {
			t.Fatalf("%s edges = %v, want %v", c.name, refs, c.want)
		}
	}

	// Apply each listed edge to an empty Sandbox and expect the same fields.
	src := &Sandbox{LastCrashLogRef: logRef, LastDisplayThumbnailRef: thumbRef}
	edges, err := src.GetBlockRefs()
	if err != nil {
		t.Fatal(err)
	}
	dst := &Sandbox{}
	for id, ref := range edges {
		if err := dst.ApplyBlockRef(id, ref); err != nil {
			t.Fatal(err)
		}
	}
	if !dst.GetLastCrashLogRef().EqualsRef(logRef) || !dst.GetLastDisplayThumbnailRef().EqualsRef(thumbRef) {
		t.Fatalf("applied sandbox = %v", dst)
	}
}
