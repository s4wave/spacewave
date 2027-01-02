package os_sources_gentoo

import (
	"fmt"
	"testing"
)

// BenchmarkTopoSortGentoo orders n packages that all become ready at once.
func BenchmarkTopoSortGentoo(b *testing.B) {
	for _, n := range []int{500, 5000} {
		selected := map[string]PackageEntry{"base": {}}
		edges := make(map[string][]string, n)
		for i := range n {
			name := fmt.Sprintf("pkg-%05d", i)
			selected[name] = PackageEntry{}
			edges[name] = []string{"base"}
		}
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			for b.Loop() {
				topoSortGentoo(selected, edges)
			}
		})
	}
}
