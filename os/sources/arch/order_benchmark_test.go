package os_sources_arch

import (
	"fmt"
	"testing"
)

// BenchmarkTopoSortArch orders n packages that all become ready at once.
func BenchmarkTopoSortArch(b *testing.B) {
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
				topoSortArch(selected, edges)
			}
		})
	}
}
