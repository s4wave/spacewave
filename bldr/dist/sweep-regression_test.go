package bldr_dist

import (
	"strings"
	"testing"
)

func TestUnmarshalDistMetaB58RejectsOversizedAndDecompressionBomb(t *testing.T) {
	t.Parallel()

	// A valid S2-compressed DistMeta whose uncompressed payload exceeds 1 MiB
	// compresses to a few hundred bytes; UnmarshalDistMetaB58 must reject it.
	const maxDecoded = 1 << 20
	bomb := &DistMeta{
		ProjectId: strings.Repeat("a", maxDecoded+4096),
	}
	encoded := bomb.MarshalB58()
	if _, err := UnmarshalDistMetaB58(encoded); err == nil {
		t.Fatal("expected error for S2 decompression bomb dist meta (>1 MiB decoded)")
	}
}
