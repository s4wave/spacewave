package git_block

import (
	"bytes"
	"context"
	"strconv"
	"testing"

	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/format/packfile"
	"github.com/go-git/go-git/v6/storage/memory"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/sirupsen/logrus"
)

// errPutLost is the storage failure onePutLost injects.
var errPutLost = errors.New("injected put failure")

// onePutLost is a block store that refuses one put.
type onePutLost struct {
	block.StoreOps
	// left counts down to the put to refuse, which it reaches at zero.
	left int
}

// PutBlock stores a block unless its put is refused.
func (s *onePutLost) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	if s.left--; s.left == 0 {
		return nil, false, errPutLost
	}
	return s.StoreOps.PutBlock(ctx, data, opts)
}

// PutBlockBatch stores a batch unless its put is refused.
func (s *onePutLost) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	if s.left--; s.left == 0 {
		return nil, errPutLost
	}
	return s.StoreOps.PutBlockBatch(ctx, entries)
}

// TestInterruptedPackIsNotAttached refuses each block put of a pack write in
// turn. A pack whose Close failed must stay out of the Store, so that a caller
// that commits its other changes keeps a readable repository.
func TestInterruptedPackIsNotAttached(t *testing.T) {
	// Encode a pack whose index takes blocks of its own.
	mem := memory.NewStorage()
	hashes := make([]plumbing.Hash, 30_000)
	for i := range hashes {
		obj := plumbing.NewMemoryObject(nil)
		obj.SetType(plumbing.BlobObject)
		if _, err := obj.Write([]byte(strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
		hash, err := mem.SetEncodedObject(obj)
		if err != nil {
			t.Fatal(err)
		}
		hashes[i] = hash
	}
	var pack bytes.Buffer
	if _, err := packfile.NewEncoder(&pack, mem, false).Encode(hashes, 0); err != nil {
		t.Fatal(err)
	}
	small, smallHash := buildTestPackfile(t, []byte("intact"))

	// Refuse one put later in each new Store, until the pack needs no more.
	for refuse, failed := 1, true; failed; refuse++ {
		// Store an intact pack.
		log := logrus.New()
		log.SetLevel(logrus.WarnLevel)
		blocks := &onePutLost{StoreOps: block_mock.NewMockStore(0)}
		cursor := bucket_lookup.NewCursor(t.Context(), nil, logrus.NewEntry(log), nil, blocks, nil, nil, nil, nil)
		btx, bcs := cursor.BuildTransaction(nil)
		btx.SetBufferedStoreSettings(&block.BufferedStoreSettings{MaxPendingEntries: 1})
		bcs.SetBlock(NewRepo(), true)
		store, err := NewStore(t.Context(), btx, bcs, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		write := func(data []byte) error {
			wr, err := store.PackfileWriter()
			if err != nil {
				return err
			}
			if _, err := wr.Write(data); err != nil {
				_ = wr.Close()
				return err
			}
			return wr.Close()
		}
		if err := write(small); err != nil {
			t.Fatal(err)
		}

		// Write the large pack over the failing put, then commit.
		blocks.left = refuse
		err = write(pack.Bytes())
		failed = blocks.left <= 0
		if (err != nil) != failed || failed && !errors.Is(err, errPutLost) {
			t.Fatalf("put %d refused %v: write = %v", refuse, failed, err)
		}
		blocks.left = 0
		if err := store.Commit(); err != nil {
			t.Fatalf("put %d refused: commit = %v", refuse, err)
		}

		// The committed repository reads the intact pack, and the large one
		// only when its write succeeded.
		cursor.SetRootRef(store.GetRef())
		_ = store.Close()
		btx, bcs = cursor.BuildTransaction(nil)
		store, err = NewStore(t.Context(), btx, bcs, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.HasEncodedObject(smallHash); err != nil {
			t.Errorf("put %d refused: intact pack: %v", refuse, err)
		}
		if err := store.HasEncodedObject(hashes[0]); failed != errors.Is(err, plumbing.ErrObjectNotFound) {
			t.Errorf("put %d refused %v: large pack: %v", refuse, failed, err)
		}
		_ = store.Close()
	}
}
