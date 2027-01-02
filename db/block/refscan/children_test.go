package refscan

import (
	"bytes"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

// TestReadChildren checks which listed refs a block's bytes show to be children,
// plain digests or neither.
func TestReadChildren(t *testing.T) {
	// Make hashes of each kind and the fields that hold them.
	ref := func(typ hash.HashType, size int, fill byte) *block.BlockRef {
		return block.NewBlockRef(hash.NewHash(typ, bytes.Repeat([]byte{fill}, size)))
	}
	field := func(num byte, msg interface{ MarshalVT() ([]byte, error) }) []byte {
		data, err := msg.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		return append([]byte{num<<3 | 2, byte(len(data))}, data...)
	}
	wrap := func(num byte, body []byte) []byte {
		return append([]byte{num<<3 | 2, byte(len(body))}, body...)
	}
	sha, blake := hash.HashType_HashType_SHA256, hash.HashType_HashType_BLAKE3
	child, digest, git := ref(sha, 32, 1), ref(blake, 32, 2), ref(hash.HashType_HashType_SHA1, 20, 3)
	other := ref(sha, 32, 4)

	for _, tc := range []struct {
		name   string
		data   []byte
		listed []*block.BlockRef
		want   []*block.BlockRef
		opaque bool
	}{
		{name: "adds a child the list lacks", data: field(3, child), want: []*block.BlockRef{child}},
		{name: "adds a nested child", data: wrap(5, append([]byte{0x08, 1}, field(3, child)...)), want: []*block.BlockRef{child}},
		{name: "drops a content hash", data: append(field(3, child), field(4, digest.GetHash())...), listed: []*block.BlockRef{digest, child}, want: []*block.BlockRef{child}},
		{name: "drops a nested git id", data: wrap(5, append([]byte{0x08, 1}, field(4, git.GetHash())...)), listed: []*block.BlockRef{git}},
		{name: "keeps a git id the bytes hold as a ref", data: field(4, git), listed: []*block.BlockRef{git}, want: []*block.BlockRef{git}},
		{name: "keeps a hash that is both", data: append(field(3, child), field(4, child.GetHash())...), listed: []*block.BlockRef{child}, want: []*block.BlockRef{child}},
		{name: "keeps a ref the bytes do not show", data: []byte{0x08, 1}, listed: []*block.BlockRef{other}, want: []*block.BlockRef{other}},
		{name: "says nothing of raw bytes", data: []byte("raw bytes"), opaque: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Read the bytes, which must stay as they were.
			before := bytes.Clone(tc.data)
			kids, ok := ReadChildren(nil, tc.data)
			if ok == tc.opaque || !bytes.Equal(before, tc.data) {
				t.Fatalf("read = %v, opaque %v", ok, tc.opaque)
			}
			if !ok {
				return
			}

			// Correct the list without changing the caller's.
			listed := append([]*block.BlockRef(nil), tc.listed...)
			got := kids.Correct(tc.listed)
			if len(got) != len(tc.want) {
				t.Fatalf("children = %v, want %v", got, tc.want)
			}
			for i := range got {
				if !got[i].EqualsRef(tc.want[i]) {
					t.Fatalf("children = %v, want %v", got, tc.want)
				}
			}
			for i := range listed {
				if tc.listed[i] != listed[i] {
					t.Fatal("the recorded list changed")
				}
			}
		})
	}
}
