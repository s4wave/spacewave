package packcopy

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_store_fillcache "github.com/s4wave/spacewave/db/block/store/fillcache"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/packfile/packahead"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/sirupsen/logrus"
)

// TestHashPacksReadsFillCache fills a block fill cache, whose packs carry ids
// no pack index names, finalizes its tail as a restart does, and reads every
// block back by hash through HashPacks. A block the packs do not hold and an .open tail answer nothing.
func TestHashPacksReadsFillCache(t *testing.T) {
	// Fill the cache and close it, finalizing its packs.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	dir := t.TempDir()
	cache, err := block_store_fillcache.Open(ctx, le, dir, block_store_fillcache.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var blocks []*testBlock
	for i := range 20 {
		b := newTestBlock(t, fmt.Sprintf("fill block %d", i))
		blocks = append(blocks, b)
		cache.Fill(ctx, b.ref, &block.StoredBlock{Data: b.data, RefsSource: block.RefsListed})
	}
	if err := cache.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	cache.Close()

	// Reopen the packs, which finalizes the tail a host's restart would.
	packsDir := filepath.Join(dir, "packs")
	log, err := packahead.Open(ctx, packsDir, packahead.Options{})
	if err != nil {
		t.Fatal(err)
	}
	log.Close()

	// A partial tail beside the packs is never read.
	if err := os.WriteFile(filepath.Join(packsDir, "ffffffffffffffff.open"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Every block reads by hash and verifies.
	packs, err := OpenHashPacks(ctx, packsDir, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = packs.Close() })
	if packs.Packs() == 0 || packs.Blocks() != len(blocks) || packs.Unreadable() != 0 {
		t.Fatalf("placed %d blocks in %d packs, %d unreadable, want %d blocks", packs.Blocks(), packs.Packs(), packs.Unreadable(), len(blocks))
	}
	refs := make([]*block.BlockRef, len(blocks))
	for i, b := range blocks {
		refs[i] = b.ref
	}
	refs = append(refs, newTestBlock(t, "never filled").ref)
	var got int
	err = packs.GetStoredBlockBatch(ctx, refs, func(i int, stored *block.StoredBlock, err error) error {
		switch {
		case err != nil:
			t.Fatalf("ref %d: %v", i, err)
		case i == len(blocks) && stored != nil:
			t.Fatal("a block never filled read from the packs")
		case i < len(blocks) && (stored == nil || string(stored.Data) != string(blocks[i].data)):
			t.Fatalf("ref %d read %v, want %q", i, stored, blocks[i].data)
		case stored != nil:
			got++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != len(blocks) || packs.Hits() != uint64(len(blocks)) || packs.Errors() != 0 {
		t.Fatalf("read %d blocks, %d hits, %d errors, want %d and none", got, packs.Hits(), packs.Errors(), len(blocks))
	}

	// A sample reads the blocks' full refs back from the indexes.
	sample, err := packs.SampleRefs(ctx, 5)
	if err != nil || len(sample) == 0 {
		t.Fatalf("sampled %d refs, %v", len(sample), err)
	}
	for _, ref := range sample {
		if stored, err := packs.GetStoredBlock(ctx, ref); err != nil || stored == nil {
			t.Fatalf("sampled ref %s read %v, %v", ref.MarshalString(), stored, err)
		}
	}
}

// TestHashPacksFallsThrough copies a bucket's pack under an id its index does
// not name and checks that the index's h rows, as ScanIndexedBlocks reads
// them, are held by HashPacks. Once a value is damaged and then the file is
// shortened, the affected blocks answer no block and no error, so a
// SourceStore reads them from the bucket.
func TestHashPacksFallsThrough(t *testing.T) {
	// Write three blocks to the bucket.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	_, client := s3test.New(t)
	index := store_kvtx_inmem.NewStore()
	bucket := block_store_s3.NewPackStore(le, client, s3test.BucketName, "src/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: index, SoleWriter: true})
	t.Cleanup(bucket.Close)
	var refs []*block.BlockRef
	var batch []*block.PutBatchEntry
	for i := range 3 {
		b := newTestBlock(t, fmt.Sprintf("bucket block %d", i))
		refs = append(refs, b.ref)
		batch = append(batch, &block.PutBatchEntry{Ref: b.ref, Data: b.data, RefsKnown: true})
	}
	if _, err := bucket.PutBlockBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}

	// Copy the pack under a minted id, as a fill cache names its packs.
	dir := t.TempDir()
	path := filepath.Join(dir, "0000000000000001-minted.pack")
	err := client.ListObjects(ctx, s3test.BucketName, "src/packs/", func(key string, _ int64) error {
		body, err := client.GetObject(ctx, s3test.BucketName, key)
		if err != nil {
			return err
		}
		defer body.Close()
		data, err := io.ReadAll(body)
		if err != nil {
			return err
		}
		return os.WriteFile(path, data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	packs, err := OpenHashPacks(ctx, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = packs.Close() })

	// The index places each block, and the packs hold each one.
	var rows int
	err = block_store_s3.ScanIndexedBlocks(ctx, index, func(key []byte, size uint32) error {
		rows++
		tail, ok := KeyTailOf(key)
		if held, found := packs.Holds(tail); !ok || !found || (size != 0 && held != size) {
			t.Fatalf("index row %x of %d bytes held as %d, %v", key, size, held, found)
		}
		return nil
	})
	if err != nil || rows != len(refs) {
		t.Fatalf("scanned %d index rows, want %d: %v", rows, len(refs), err)
	}

	// The bucket serves what the damaged packs no longer do.
	src := NewSourceStore([]Source{packs, bucket})
	read := func(want int) {
		t.Helper()
		var local int
		for _, ref := range refs {
			stored, err := packs.GetStoredBlock(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			if stored != nil {
				local++
			}
			if data, found, err := src.GetBlock(ctx, ref); err != nil || !found || len(data) == 0 {
				t.Fatalf("source store read %s: found %v, %v", ref.MarshalString(), found, err)
			}
		}
		if local != want {
			t.Fatalf("packs served %d blocks, want %d", local, want)
		}
	}
	read(len(refs))

	// Flip the last byte of the first block's data.
	tail, _ := KeyTailOf(packfile.BlockKey(refs[0].GetHash()))
	loc := packs.locs[tail]
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[loc.off+uint64(loc.size)-1] ^= 0xff
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	read(len(refs) - 1)
	if packs.Errors() == 0 {
		t.Fatal("a damaged block counted no error")
	}

	// Cut the file before the last-placed block's value.
	cut := ^uint64(0)
	for _, ref := range refs {
		tail, _ := KeyTailOf(packfile.BlockKey(ref.GetHash()))
		cut = min(cut, packs.locs[tail].off)
	}
	if err := os.Truncate(path, int64(cut)); err != nil { //nolint:gosec // a test file's offset.
		t.Fatal(err)
	}
	read(0)
	if packs.Dir().Short() == 0 {
		t.Fatal("a shortened pack counted no short read")
	}
}
