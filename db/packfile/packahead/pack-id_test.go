package packahead

import (
	"bytes"
	"crypto/sha256"
	"os"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/packfile/writer"
)

// TestPackIDResult finalizes a pack with a custom PackID, which sees the
// digests of the finished file. The default PackID has no use for them.
func TestPackIDResult(t *testing.T) {
	// Capture the result a custom PackID gets.
	var got *writer.PackResult
	id := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	l, err := Open(t.Context(), t.TempDir(), Options{PackID: func(r *writer.PackResult) (string, error) {
		got = r
		return id, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	blocks := []Block{testBlock(t, 1, 3000), testBlock(t, 2, 3000)}
	if err := l.Append(t.Context(), blocks); err != nil {
		t.Fatal(err)
	}
	finalizeOpen(t, l)

	// Compare it with the finished pack.
	infos, _ := l.GetPacks()
	data, err := os.ReadFile(infos[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	keys := [][]byte{blocks[0].Key, blocks[1].Key}
	slices.SortFunc(keys, bytes.Compare)
	policy := writer.DefaultPolicy()
	switch {
	case infos[0].ID != id:
		t.Fatalf("pack id %q, want %q", infos[0].ID, id)
	case !bytes.Equal(got.PackBytesDigest, sum[:]):
		t.Fatal("PackBytesDigest is not the digest of the file")
	case !bytes.Equal(got.SortedKeyDigest, writer.DigestSortedKeys(keys)):
		t.Fatal("SortedKeyDigest is not the digest of the keys")
	case !bytes.Equal(got.BloomFilter, infos[0].BloomFilter):
		t.Fatal("BloomFilter is not the pack's")
	case got.BlockCount != 2 || got.BytesWritten != uint64(len(data)):
		t.Fatalf("%d blocks in %d bytes", got.BlockCount, got.BytesWritten)
	case got.PolicyTag != writer.PolicyTag(policy) || got.ValueOrderPolicy != writer.ValueOrderIterator:
		t.Fatalf("policy %q, order %v", got.PolicyTag, got.ValueOrderPolicy)
	}
}
