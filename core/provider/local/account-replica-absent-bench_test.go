package provider_local

import (
	"encoding/binary"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// BenchmarkKnownAbsentHas asks whether a block is known absent, as each read
// of a replica copy does before it asks a source.
func BenchmarkKnownAbsentHas(b *testing.B) {
	// Hold a set of absent blocks.
	refs := make([]*block.BlockRef, 1024)
	for i := range refs {
		ref, err := block.BuildBlockRef(binary.BigEndian.AppendUint64(nil, uint64(i)), nil)
		if err != nil {
			b.Fatal(err)
		}
		refs[i] = ref
	}
	absent := &knownAbsent{}
	absent.replace(absent.generation(), refs[:512])

	// Alternate between absent and unknown blocks.
	b.ReportAllocs()
	var i int
	for b.Loop() {
		if absent.has(refs[i%1024]) != (i%1024 < 512) {
			b.Fatal("wrong answer")
		}
		i++
	}
}
