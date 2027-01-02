package os_sources_buildroot

import (
	"fmt"
	"testing"
)

// BenchmarkTopoSortShowInfo orders n packages that all become ready at once.
func BenchmarkTopoSortShowInfo(b *testing.B) {
	for _, n := range []int{500, 5000} {
		byName := map[string]ShowInfoPackage{"base": {Name: "base"}}
		for i := range n {
			name := fmt.Sprintf("pkg-%05d", i)
			byName[name] = ShowInfoPackage{Name: name, Dependencies: []string{"base"}}
		}
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			for b.Loop() {
				if _, err := topoSortShowInfo(byName); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
