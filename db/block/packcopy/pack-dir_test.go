package packcopy

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/sirupsen/logrus"
)

// TestPackDirFallsThrough copies a bucket's packs into a pack log directory
// and reads them through a PackStore over a PackDir and the bucket's index,
// opened read-only. Every block reads
// locally. Once the pack's file is truncated, and then removed, after the
// store listed it, the local store answers no block and no error, and a
// SourceStore reads each block from the bucket instead.
func TestPackDirFallsThrough(t *testing.T) {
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
		b := newTestBlock(t, fmt.Sprintf("block %d", i))
		refs = append(refs, b.ref)
		batch = append(batch, &block.PutBatchEntry{Ref: b.ref, Data: b.data, RefsKnown: true})
	}
	if _, err := bucket.PutBlockBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}

	// Copy each pack to the directory as a pack log names it.
	dir := t.TempDir()
	var files []string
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
		name := fmt.Sprintf("%016x-%s.pack", len(files)+1, strings.TrimPrefix(key, "src/packs/"))
		files = append(files, filepath.Join(dir, name))
		return os.WriteFile(files[len(files)-1], data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("bucket holds %d packs, want 1", len(files))
	}

	// Every block reads from the directory, which refuses writes.
	open := func() (*PackDir, *block_store_s3.PackStore) {
		t.Helper()
		packs, err := OpenPackDir(dir, "src/")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = packs.Close() })
		local := block_store_s3.NewPackStore(le, packs, "", "src/", &block_store_s3.PackStoreOptions{
			KeepPacks:     true,
			Index:         index,
			ReadOnlyIndex: true,
			SoleWriter:    true,
			ExactReads:    true,
		})
		t.Cleanup(local.Close)
		if err := local.Preload(ctx); err != nil {
			t.Fatal(err)
		}
		return packs, local
	}
	packs, local := open()
	for i, ref := range refs {
		stored, err := local.GetStoredBlock(ctx, ref)
		if err != nil || stored == nil {
			t.Fatalf("local block %d = %v, %v", i, stored, err)
		}
	}
	if packs.Reads() == 0 {
		t.Fatal("the local store read nothing from the directory")
	}
	if err := packs.PutObject(ctx, "", "src/packs/x", nil, ""); err == nil {
		t.Fatal("the directory accepted a write")
	}
	if err := packs.DeleteObject(ctx, "", "src/packs/x"); err == nil {
		t.Fatal("the directory accepted a delete")
	}

	// A truncated file, and then a removed one, answer no local block and
	// leave each read to the bucket.
	for _, damage := range []string{"truncated", "removed"} {
		packs, local := open()
		var err error
		if damage == "truncated" {
			err = os.Truncate(files[0], 8)
		} else {
			err = os.Remove(files[0])
		}
		if err != nil {
			t.Fatal(err)
		}
		for i, ref := range refs {
			stored, err := local.GetStoredBlock(ctx, ref)
			if err != nil && !errors.Is(err, block_store_s3.ErrNotFound) {
				t.Logf("%s: local block %d failed: %v", damage, i, err)
			}
			if stored != nil {
				t.Fatalf("%s: local store answered block %d", damage, i)
			}
		}
		chain := NewSourceStore([]Source{local, bucket})
		err = chain.GetStoredBlockBatch(ctx, refs, func(i int, stored *block.StoredBlock, err error) error {
			if err != nil || stored == nil {
				return fmt.Errorf("%s: block %d = %v, %v", damage, i, stored, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if damage == "removed" && packs.Missing() == 0 {
			t.Fatal("removed: no read found the pack missing")
		}
	}
}
