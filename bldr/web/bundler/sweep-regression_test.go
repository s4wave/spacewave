package bldr_web_bundler

import (
	"slices"
	"strconv"
	"testing"

	web_pkg "github.com/s4wave/spacewave/bldr/web/pkg"
)

func TestMergeWebPkgRefConfigImportsDoesNotMutateInputConfigs(t *testing.T) {
	t.Parallel()

	// Duplicate config entries for the same ID must not mutate the caller's slice elements.
	first := &WebPkgRefConfig{Id: "react", Imports: []string{"a.js"}}
	second := &WebPkgRefConfig{Id: "react", Imports: []string{"b.js"}}
	refs := web_pkg.WebPkgRefSlice{{WebPkgId: "react", WebPkgRoot: "/r", Imports: []string{"a.js"}}}

	_ = MergeWebPkgRefConfigImports(refs, []*WebPkgRefConfig{first, second})
	if !slices.Equal(first.Imports, []string{"a.js"}) {
		t.Fatalf("MergeWebPkgRefConfigImports mutated caller's config: got %v, want [a.js]", first.Imports)
	}
}

func BenchmarkMergeWebPkgRefConfigImportsScale(b *testing.B) {
	for _, n := range []int{100, 1000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			baseRefs := make(web_pkg.WebPkgRefSlice, n)
			configs := make([]*WebPkgRefConfig, n)
			for i := range n {
				id := "pkg-" + strconv.Itoa(i)
				baseRefs[i] = &web_pkg.WebPkgRef{WebPkgId: id, WebPkgRoot: "/root/" + id, Imports: []string{"index.js"}}
				configs[i] = &WebPkgRefConfig{Id: id, Imports: []string{"extra.js"}}
			}
			b.ReportAllocs()
			for b.Loop() {
				refs := make(web_pkg.WebPkgRefSlice, n)
				for i, r := range baseRefs {
					refs[i] = r.CloneVT()
				}
				_ = MergeWebPkgRefConfigImports(refs, configs)
			}
		})
	}
}
