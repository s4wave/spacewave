package volume

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

func TestResolveHashType(t *testing.T) {
	if got := ResolveHashType(0); got != block.DefaultHashType {
		t.Fatalf("expected zero hash type to resolve default %s, got %s", block.DefaultHashType, got)
	}
	info := &VolumeInfo{HashType: hash.HashType_HashType_BLAKE3}
	if got := info.ResolveHashType(); got != hash.HashType_HashType_BLAKE3 {
		t.Fatalf("expected explicit BLAKE3 volume info to win, got %s", got)
	}
}
