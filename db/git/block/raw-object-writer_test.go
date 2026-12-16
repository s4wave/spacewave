package git_block

import (
	"bytes"
	"io"
	"testing"

	"github.com/go-git/go-git/v6/plumbing"
)

// TestRawObjectWriterRoundTrip writes a raw object, closes it and reads it back.
func TestRawObjectWriterRoundTrip(t *testing.T) {
	// Open a block-backed Store for the raw object.
	_, _, store := newPackfileTestStore(t)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})

	// Write the raw blob in two parts through the returned writer.
	data := []byte("raw object writer data")
	w, err := store.RawObjectWriter(plumbing.BlobObject, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data[:8]); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data[8:]); err != nil {
		t.Fatal(err)
	}

	// The object must not exist before Close stores it.
	h, err := gitObjectHasher.Compute(plumbing.BlobObject, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.HasEncodedObject(h); err != plumbing.ErrObjectNotFound {
		t.Fatalf("object present before close: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	// Read the stored object back by its Git hash and compare its bytes.
	obj, err := store.EncodedObject(plumbing.BlobObject, h)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := obj.Reader()
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("data mismatch: got %q, want %q", got, data)
	}

	// The stored object must report the same Git hash.
	if obj.Hash() != h {
		t.Fatalf("hash mismatch: got %s, want %s", obj.Hash(), h)
	}
}
