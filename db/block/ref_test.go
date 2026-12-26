package block

import (
	"strconv"
	"testing"

	b58 "github.com/mr-tron/base58/base58"
	"github.com/s4wave/spacewave/net/hash"
)

// TestBlockRef ensures the marshaling is consistent.
func TestBlockRef(t *testing.T) {
	// Build and marshal a block reference for encoding checks.
	h, err := hash.Sum(DefaultHashType, []byte("test"))
	if err != nil {
		t.Fatal(err.Error())
	}
	c := NewBlockRef(h)
	mk, err := c.MarshalKey()
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify the reference has the expected base58 encoding.
	expected := "2W1M3RQW66FbepAmaPcufU8oiKnPhwL6AxpDdk6nqcKSAAitdX8B"
	if v := b58.Encode(mk); v != expected {
		t.Fatalf("unexpected value: %s", v)
	}

	// Decode the JSON reference and marshal its round-trip representation.
	br, err := UnmarshalBlockRefJSON([]byte(strconv.Quote(expected)))
	if err != nil {
		t.Fatal(err.Error())
	}
	jdata, err := br.MarshalJSON()
	if err != nil {
		t.Fatal(err.Error())
	}

	// t.Log(string(jdata))
	// Verify the JSON round trip preserves the block reference.
	outRef, err := UnmarshalBlockRefJSON(jdata)
	if err != nil {
		t.Fatal(err.Error())
	}
	if !outRef.EqualVT(br) {
		t.Fail()
	}
}

func TestBuildBlockRefDefaultsToSHA256(t *testing.T) {
	ref, err := BuildBlockRef([]byte("test"), nil)
	if err != nil {
		t.Fatal(err.Error())
	}
	if got := ref.GetHash().GetHashType(); got != hash.HashType_HashType_SHA256 {
		t.Fatalf("expected SHA256, got %s", got)
	}
}

func TestPutOptsSelectHashType(t *testing.T) {
	// Verify default hash selection before testing explicit overrides.
	if got := (*PutOpts)(nil).SelectHashType(0); got != hash.HashType_HashType_SHA256 {
		t.Fatalf("expected nil opts to select SHA256, got %s", got)
	}
	if got := (&PutOpts{}).SelectHashType(hash.HashType_HashType_SHA256); got != hash.HashType_HashType_SHA256 {
		t.Fatalf("expected store default SHA256 to win, got %s", got)
	}

	// Verify explicit options override the store hash default.
	opts := &PutOpts{HashType: hash.HashType_HashType_SHA1}
	if got := opts.SelectHashType(hash.HashType_HashType_SHA256); got != hash.HashType_HashType_SHA1 {
		t.Fatalf("expected explicit opts SHA1 to win, got %s", got)
	}

	// Verify a forced reference overrides the configured hash type.
	opts = &PutOpts{
		HashType: hash.HashType_HashType_SHA1,
		ForceBlockRef: &BlockRef{
			Hash: hash.NewHash(hash.HashType_HashType_BLAKE3, nil),
		},
	}
	if got := opts.SelectHashType(hash.HashType_HashType_SHA256); got != hash.HashType_HashType_BLAKE3 {
		t.Fatalf("expected force ref BLAKE3 to win, got %s", got)
	}
}

func TestBlockRefKey(t *testing.T) {
	// Nil and empty refs share the zero key and differ from a zero 32-byte digest.
	var nilRef *BlockRef
	emptyRef := &BlockRef{}
	if nilRef.Key() != emptyRef.Key() {
		t.Fatalf("nil and empty keys differ")
	}
	zero32 := &BlockRef{Hash: hash.NewHash(hash.HashType_HashType_SHA256, make([]byte, 32))}
	if zero32.Key() == nilRef.Key() {
		t.Fatalf("zero 32-byte digest collided with nil ref")
	}

	// Standard 32-byte hashes ignore transform IDs and distinguish hash types.
	digest := make([]byte, 32)
	digest[0] = 7
	sha := &BlockRef{Hash: hash.NewHash(hash.HashType_HashType_SHA256, digest)}
	shaTx := &BlockRef{Hash: hash.NewHash(hash.HashType_HashType_SHA256, digest), TransformId: 9}
	blake := &BlockRef{Hash: hash.NewHash(hash.HashType_HashType_BLAKE3, digest)}
	if sha.Key() != shaTx.Key() {
		t.Fatalf("transform ID changed RefKey")
	}
	if sha.Key() == blake.Key() {
		t.Fatalf("distinct hash types produced equal RefKey")
	}

	// Non-32-byte hashes fall back cleanly without colliding with 32-byte hashes.
	shortA := &BlockRef{Hash: hash.NewHash(hash.HashType_HashType_SHA1, []byte{1, 2, 3, 4})}
	shortB := &BlockRef{Hash: hash.NewHash(hash.HashType_HashType_SHA1, []byte{1, 2, 3, 5})}
	if shortA.Key() == shortB.Key() || shortA.Key() == sha.Key() {
		t.Fatalf("short hash RefKey collided")
	}
}
