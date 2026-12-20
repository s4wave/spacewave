package block_store_writeback

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/packfile/packahead"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
)

// TestPackedStoreListlessPin checks that on a Volume that dropped its child
// lists a reader pin through a diverting PackedStore holds a block only the Log
// holds, in a call after the one that wrote it, as a World replay pins its
// base: the external stage records nothing on such a Volume, so the pin stores
// the block's bytes and holds them. A root moves onto such a block in a later
// call too, landing it external in the move's own batch.
func TestPackedStoreListlessPin(t *testing.T) {
	// Open a listless Volume and a diverting PackedStore over it.
	ctx := t.Context()
	vol, err := volume_kvtx.NewVolume(ctx, "test/listless-packed", store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(),
		&store_kvtx.Config{SkipChildLists: true}, false, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vol.Close() })
	log, err := packahead.Open(ctx, t.TempDir(), packahead.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	local := leasedOwnedStore{ownedStore: ownedStore{vol}}
	packed := NewPackedStore(log, local, true)

	// A block in the Log alone, as one diverted before external child lists
	// existed, and one written through the store after the drop.
	data := []byte("log-only replay base")
	logOnly, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	value, err := block.EncodeBlockObject(data, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append(ctx, []packahead.Block{{Key: packfile.BlockKey(logOnly.GetHash()), Value: value}}); err != nil {
		t.Fatal(err)
	}
	written, _, err := packed.PutBlock(ctx, []byte("diverted after the drop"), nil)
	if err != nil {
		t.Fatal(err)
	}
	rooted, _, err := packed.PutBlock(ctx, []byte("rooted after the drop"), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Each pin holds its block, which the Volume now stores.
	for _, ref := range []*block.BlockRef{logOnly, written} {
		release, err := packed.PinRoot(ctx, ref)
		if err != nil {
			t.Fatalf("pin of %s on a listless Volume: %v", ref.MarshalString(), err)
		}
		release()
		if found, err := vol.GetBlockExists(ctx, ref); err != nil || !found {
			t.Fatalf("pinned block found=%v err=%v, want stored", found, err)
		}
	}

	// A root moves onto a block diverted in an earlier call, leaving its
	// bytes in the Log alone.
	if err := packed.SetRoots(ctx, nil, []block.NamedRoot{{Name: "head", Ref: rooted}}); err != nil {
		t.Fatalf("root onto a diverted block on a listless Volume: %v", err)
	}
	if got, err := packed.GetRoot(ctx, "head"); err != nil || !got.EqualsRef(rooted) {
		t.Fatalf("head = %v, %v; want the diverted block", got, err)
	}
	if found, err := vol.GetBlockExists(ctx, rooted); err != nil || found {
		t.Fatalf("rooted block in the Volume found=%v err=%v, want the bytes in the Log alone", found, err)
	}
}
