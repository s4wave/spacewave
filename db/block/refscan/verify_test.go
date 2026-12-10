package refscan

import (
	"bytes"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	transform_snappy "github.com/s4wave/spacewave/db/block/transform/snappy"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/net/hash"
)

// TestVerify proves a block's list from its bytes only under an
// authenticating transform, adding a hash outside the list only when its block
// is present, and keeping every listed ref.
func TestVerify(t *testing.T) {
	// Store three blocks: a listed child, a child cut from the list, and one
	// a block names that the store lacks.
	ctx := t.Context()
	store := block_mock.NewMockStore(hash.HashType_HashType_SHA256)
	put := func(data string) *block.BlockRef {
		ref, _, err := store.PutBlock(ctx, []byte(data), nil)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	listed, cut, lacking := put("listed"), put("cut"), put("lacking")
	if err := store.RmBlock(ctx, lacking); err != nil {
		t.Fatal(err)
	}

	// Encode messages naming the children, each in its own field.
	field := func(refs ...*block.BlockRef) []byte {
		var out []byte
		for i, ref := range refs {
			data, err := ref.MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			out = append(append(out, byte(i+1)<<3|2, byte(len(data))), data...)
		}
		return out
	}
	enc := func(key byte) *block_transform.Transformer {
		step, err := transform_blockenc.NewBlockEnc(&transform_blockenc.Config{BlockEnc: blockenc.DefaultBlockEnc, Key: bytes.Repeat([]byte{key}, 32)})
		if err != nil {
			t.Fatal(err)
		}
		return block_transform.NewTransformerWithSteps([]block_transform.Step{step})
	}
	sealed, snappy := enc(1), block_transform.NewTransformerWithSteps([]block_transform.Step{&transform_snappy.Snappy{}})
	for _, tc := range []struct {
		name   string
		write  block.Transformer
		read   block.Transformer
		data   []byte
		listed []*block.BlockRef
		want   []*block.BlockRef
	}{
		{"complete list", sealed, sealed, field(listed), []*block.BlockRef{listed}, []*block.BlockRef{listed}},
		{"cut child present", sealed, sealed, field(listed, cut), []*block.BlockRef{listed}, []*block.BlockRef{listed, cut}},
		{"listed child the bytes lack", sealed, sealed, field(cut), []*block.BlockRef{listed}, []*block.BlockRef{listed, cut}},
		{"cut child absent", sealed, sealed, field(listed, lacking), []*block.BlockRef{listed}, nil},
		{"wrong key", sealed, enc(2), field(listed, cut), []*block.BlockRef{listed}, nil},
		{"unauthenticated", snappy, snappy, field(listed), []*block.BlockRef{listed}, nil},
		{"opaque leaf", sealed, sealed, []byte{0xff, 0xff}, []*block.BlockRef{}, []*block.BlockRef{}},
		{"opaque with a list", sealed, sealed, []byte{0xff, 0xff}, []*block.BlockRef{listed}, nil},
		{"opaque without a list", sealed, sealed, []byte{0xff, 0xff}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Encode the block and keep a copy to check it is not decoded in
			// place.
			data, err := tc.write.EncodeBlock(slices.Clone(tc.data))
			if err != nil {
				t.Fatal(err)
			}
			kept := slices.Clone(data)

			// Verify it.
			refs, ok, err := Verify(ctx, tc.read, data, tc.listed, tc.listed != nil, store.GetBlockExistsBatch)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(data, kept) {
				t.Fatal("VerifyRefs changed the stored bytes")
			}
			if ok != (tc.want != nil) {
				t.Fatalf("proved = %v, want %v", ok, tc.want != nil)
			}
			if ok && !slices.EqualFunc(refs, tc.want, (*block.BlockRef).EqualsRef) {
				t.Fatalf("refs = %v, want %v", refs, tc.want)
			}
		})
	}
}

// TestHitsIgnoresSHA1 verifies that Hits ignores Git-only HashType_SHA1 hashes
// while still reporting SHA-256 and BLAKE3 block refs.
func TestHitsIgnoresSHA1(t *testing.T) {
	// Build a protobuf message holding one SHA-1 hash and one SHA-256 BlockRef.
	sha1Ref := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA1, bytes.Repeat([]byte{0x11}, 20)))
	sha256Ref := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, bytes.Repeat([]byte{0x22}, 32)))
	b1, err := sha1Ref.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	b2, err := sha256Ref.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	var msg []byte
	msg = append(append(msg, 1<<3|2, byte(len(b1))), b1...)
	msg = append(append(msg, 2<<3|2, byte(len(b2))), b2...)

	// Hits must report only the SHA-256 ref.
	hits, ok := Hits(msg)
	if !ok || len(hits) != 1 || !hits[0].Ref.EqualsRef(sha256Ref) {
		t.Fatalf("Hits = (%v, %v), want only SHA-256 ref", hits, ok)
	}
}

// TestHitsRequiresBlockRefAndNonEmpty verifies that Hits ignores bare
// hash.Hash fields and empty-payload digests (SHA-256("") and BLAKE3("")),
// while still reporting valid nested and top-level BlockRefs.
func TestHitsRequiresBlockRefAndNonEmpty(t *testing.T) {
	// Build a message with a bare SHA-256 hash.Hash, empty-payload BlockRefs,
	// valid SHA-256 and BLAKE3 BlockRefs, a repeated BlockRef, and a map-entry
	// submessage holding a BlockRef.
	bareHash := hash.NewHash(hash.HashType_HashType_SHA256, bytes.Repeat([]byte{0x33}, 32))
	emptySHA := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, emptySHA256[:]))
	emptyB3 := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_BLAKE3, emptyBLAKE3[:]))
	validSHA := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, bytes.Repeat([]byte{0x44}, 32)))
	validB3 := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_BLAKE3, bytes.Repeat([]byte{0x55}, 32)))
	validMap := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, bytes.Repeat([]byte{0x66}, 32)))
	marshal := func(m interface{ MarshalVT() ([]byte, error) }) []byte {
		b, err := m.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	bBare := marshal(bareHash)
	bEmptySHA := marshal(emptySHA)
	bEmptyB3 := marshal(emptyB3)
	bValidSHA := marshal(validSHA)
	bValidB3 := marshal(validB3)
	bValidMap := marshal(validMap)
	var mapEntry []byte
	mapEntry = append(append(mapEntry, 1<<3|2, 1), 'k')
	mapEntry = append(append(mapEntry, 2<<3|2, byte(len(bValidMap))), bValidMap...)

	var msg []byte
	msg = append(append(msg, 1<<3|2, byte(len(bBare))), bBare...)
	msg = append(append(msg, 2<<3|2, byte(len(bEmptySHA))), bEmptySHA...)
	msg = append(append(msg, 3<<3|2, byte(len(bEmptyB3))), bEmptyB3...)
	msg = append(append(msg, 4<<3|2, byte(len(bValidSHA))), bValidSHA...)
	msg = append(append(msg, 4<<3|2, byte(len(bValidB3))), bValidB3...)
	msg = append(append(msg, 5<<3|2, byte(len(mapEntry))), mapEntry...)

	// Hits must report only the three valid BlockRefs in order.
	hits, ok := Hits(msg)
	if !ok || len(hits) != 3 ||
		!hits[0].Ref.EqualsRef(validSHA) || hits[0].Path != "4.1" ||
		!hits[1].Ref.EqualsRef(validB3) || hits[1].Path != "4.1" ||
		!hits[2].Ref.EqualsRef(validMap) || hits[2].Path != "5.2.1" {
		t.Fatalf("Hits(msg) = (%v, %v), want [validSHA@4.1, validB3@4.1, validMap@5.2.1]", hits, ok)
	}

	// A top-level BlockRef must also match, while a bare top-level hash must not.
	topHits, ok := Hits(bValidSHA)
	if !ok || len(topHits) != 1 || !topHits[0].Ref.EqualsRef(validSHA) {
		t.Fatalf("Hits(top-level BlockRef) = (%v, %v), want validSHA", topHits, ok)
	}
	bareHits, ok := Hits(bBare)
	if !ok || len(bareHits) != 0 {
		t.Fatalf("Hits(top-level bare Hash) = (%v, %v), want 0 hits", bareHits, ok)
	}
}
