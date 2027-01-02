package store

import (
	"bytes"
	"context"
	"io"
	"sync/atomic"
	"testing"

	timestamppb "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/packfile"
)

// TestReadPastShortResponse checks that a read whose transport response was cut
// before its offset fetches the rest, rather than reading the cut as the end
// of the pack, and that a transport with no more bytes ends the read.
func TestReadPastShortResponse(t *testing.T) {
	// Cut the first response after 100 bytes, as a dropped connection does.
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<12)
	var calls atomic.Int64
	reader := NewPackReader("short", int64(len(data)), TransportFunc(func(_ context.Context, off int64, length int) ([]byte, error) {
		out := bytes.Clone(data[off:min(off+int64(length), int64(len(data)))])
		if calls.Add(1) == 1 {
			out = out[:100]
		}
		return out, nil
	}))
	t.Cleanup(reader.Close)

	// Read past the cut.
	const past = 1000
	got := make([]byte, 8)
	if _, err := reader.ReaderAt(t.Context()).ReadAt(got, past); err != nil || !bytes.Equal(got, data[past:past+8]) {
		t.Fatalf("read past the cut = %q, %v after %d fetches", got, err, calls.Load())
	}

	// A pack shorter than its size ends the read instead of fetching forever.
	empty := NewPackReader("empty", 1<<20, TransportFunc(func(_ context.Context, off int64, _ int) ([]byte, error) {
		return data[min(off, 100):100], nil
	}))
	t.Cleanup(empty.Close)
	if _, err := empty.ReaderAt(t.Context()).ReadAt(got, past); err != io.EOF {
		t.Fatalf("read past the end of a short pack = %v, want EOF", err)
	}
}

// TestWithoutTrashKeepsLocator checks that a snapshot without its trash packs
// still looks a block up through the locator, and does not find a trash pack
// by its id.
func TestWithoutTrashKeepsLocator(t *testing.T) {
	// Publish one live pack and one trash pack, both indexed.
	loc := &foundLocator{testLocator: testLocator{indexed: map[string]bool{"live": true, "trash": true}}}
	store := NewPackfileStore(nil, nil, &Config{Locator: loc})
	t.Cleanup(store.Close)
	store.ApplyManifestDelta([]*packfile.PackfileEntry{
		{Id: "live", Sequence: 1, SizeBytes: 10, BlockCount: 1},
		{Id: "trash", Sequence: 2, SizeBytes: 10, BlockCount: 1, TrashedAt: timestamppb.Now()},
	}, nil)
	view := store.SnapshotManifest().WithoutTrash()

	// The located live pack is the one candidate.
	loc.id = "live"
	packs, located, err := store.candidates(t.Context(), view, []byte("key"))
	if err != nil || !located || len(packs) != 1 || packs[0].entry.GetId() != "live" {
		t.Fatalf("candidates = %v, %v, %v; want the live pack", packs, located, err)
	}

	// The trash pack has left the snapshot, so the locator cannot name it.
	loc.id = "trash"
	if _, located, err = store.candidates(t.Context(), view, []byte("key")); err != nil || located {
		t.Fatalf("located = %v, %v; want the trash pack gone", located, err)
	}
}

// foundLocator is a testLocator that places every key in pack id.
type foundLocator struct {
	testLocator
	// id is the pack every key is in.
	id string
}

// Locate returns the configured pack.
func (l *foundLocator) Locate(context.Context, []byte) (string, bool, error) {
	return l.id, true, nil
}
