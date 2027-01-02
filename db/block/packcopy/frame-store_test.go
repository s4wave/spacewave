package packcopy

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// appendFrame appends the frame of b to buf, as an export writes it.
func appendFrame(t *testing.T, buf []byte, b *testBlock) []byte {
	// Marshal the hash and the object.
	t.Helper()
	key, err := b.ref.GetHash().MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	obj, err := block.EncodeBlockObject(b.data, b.refs, true)
	if err != nil {
		t.Fatal(err)
	}

	// Write the hash, the known flag and the object.
	buf = append(binary.AppendUvarint(buf, uint64(len(key))), key...)
	buf = binary.AppendUvarint(buf, 1)
	return append(binary.AppendUvarint(buf, uint64(len(obj))), obj...)
}

// TestFrameStoreRefusesGarbageLengths checks that a cut file yields the frames
// before the cut, and that a file with a length no export writes fails to open
// rather than allocating that length or skipping backwards.
func TestFrameStoreRefusesGarbageLengths(t *testing.T) {
	// Encode one whole frame and the start of another.
	leaf := newTestBlock(t, "leaf")
	whole := appendFrame(t, nil, leaf)
	open := func(data []byte) (*FrameStore, error) {
		path := filepath.Join(t.TempDir(), "frames")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return OpenFrameStore([]string{path})
	}

	// A cut file serves the frames before the cut.
	for cut := range len(whole) {
		store, err := open(append(whole[:len(whole):len(whole)], whole[:cut]...))
		if err != nil {
			t.Fatalf("cut at %d: %v", cut, err)
		}
		stored, err := store.GetStoredBlock(t.Context(), leaf.ref)
		store.Close()
		if err != nil || string(stored.GetData()) != string(leaf.data) {
			t.Fatalf("cut at %d: block = %q, %v", cut, stored.GetData(), err)
		}
	}

	// A garbage hash length or object length is refused.
	garbage := binary.AppendUvarint(nil, 1<<63)
	hashLen := append(whole[:len(whole):len(whole)], garbage...)
	objLen := append(binary.AppendUvarint(nil, 1), 'k', 1)
	for name, data := range map[string][]byte{"hash": hashLen, "object": append(objLen, garbage...)} {
		if store, err := open(data); err == nil {
			store.Close()
			t.Fatalf("%s length of 2^63 opened", name)
		}
	}
}
