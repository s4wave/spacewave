package packahead

import (
	"bytes"
	"testing"
)

// TestGrowBufMovesKeys grows the open pack's buffer between two appends. The
// keys of the first point into the new buffer, so nothing keeps the old one.
func TestGrowBufMovesKeys(t *testing.T) {
	// Fill most of the first buffer, then outgrow it.
	l, err := Open(t.Context(), t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	blocks := []Block{testBlock(t, 1, 1000), testBlock(t, 2, minBufBytes/2), testBlock(t, 3, minBufBytes)}
	if err := l.Append(t.Context(), blocks[:2]); err != nil {
		t.Fatal(err)
	}
	first := &l.open.buf[0]
	if err := l.Append(t.Context(), blocks[2:]); err != nil {
		t.Fatal(err)
	}
	if first == &l.open.buf[0] {
		t.Fatal("the buffer did not grow")
	}

	// Every key keeps its bytes and lies in the current buffer.
	for i, e := range l.open.entries {
		if !bytes.Equal(e.key, blocks[i].Key) {
			t.Fatalf("entry %d has key %x, want %x", i, e.key, blocks[i].Key)
		}
		if &e.key[0] != &l.open.buf[e.keyAt] {
			t.Fatalf("entry %d keeps an outgrown buffer", i)
		}
	}
}
