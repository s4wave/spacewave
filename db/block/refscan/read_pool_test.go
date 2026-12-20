package refscan_test

import (
	"bytes"
	"crypto/sha256"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/refscan"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/net/hash"
)

func TestReadPooledScratchDoesNotAliasAcrossCalls(t *testing.T) {
	// Build an authenticated AES-GCM block transformer.
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	step, err := transform_blockenc.NewBlockEnc(&transform_blockenc.Config{
		BlockEnc: blockenc.BlockEnc_BlockEnc_AES_256_GCM,
		Key:      key,
	})
	if err != nil {
		t.Fatalf("NewBlockEnc: %v", err)
	}
	xfrm := block_transform.NewTransformerWithSteps([]block_transform.Step{step})

	// Encode two distinct BlockRef payloads.
	sumA := sha256.Sum256([]byte("payload-A"))
	sumB := sha256.Sum256([]byte("payload-B"))
	rawA, err := (&block.BlockRef{Hash: hash.NewHash(hash.HashType_HashType_SHA256, sumA[:])}).MarshalVT()
	if err != nil {
		t.Fatalf("MarshalVT A: %v", err)
	}
	rawB, err := (&block.BlockRef{Hash: hash.NewHash(hash.HashType_HashType_SHA256, sumB[:])}).MarshalVT()
	if err != nil {
		t.Fatalf("MarshalVT B: %v", err)
	}
	encA, err := xfrm.EncodeBlock(rawA)
	if err != nil {
		t.Fatalf("EncodeBlock A: %v", err)
	}
	encB, err := xfrm.EncodeBlock(rawB)
	if err != nil {
		t.Fatalf("EncodeBlock B: %v", err)
	}

	// Read A then B through the pooled scratch path and verify A's returned digest was not clobbered.
	hitsA, opaqueA, err := refscan.Read(xfrm, encA)
	if err != nil || opaqueA || len(hitsA) != 1 {
		t.Fatalf("Read A = (hits=%d, opaque=%v, err=%v), want 1 hit", len(hitsA), opaqueA, err)
	}
	hitsB, opaqueB, err := refscan.Read(xfrm, encB)
	if err != nil || opaqueB || len(hitsB) != 1 {
		t.Fatalf("Read B = (hits=%d, opaque=%v, err=%v), want 1 hit", len(hitsB), opaqueB, err)
	}
	if !bytes.Equal(hitsA[0].Ref.GetHash().GetHash(), sumA[:]) {
		t.Fatalf("hitsA digest mutated after second Read")
	}
	if !bytes.Equal(hitsB[0].Ref.GetHash().GetHash(), sumB[:]) {
		t.Fatalf("hitsB digest mismatch")
	}
}
