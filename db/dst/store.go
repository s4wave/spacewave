package dst

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	block_store_kvtx "github.com/s4wave/spacewave/db/block/store/kvtx"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
)

// gcPrefix isolates block_gc liveness records from default KVKey block bytes ("b/").
var gcPrefix = []byte("gc/")

// dstBucketID is the single bucket name used for named GC roots in DST runs.
const dstBucketID = "dst"

// knownBlock records the deterministic identity, payload, and DAG edges of a
// block created during simulation.
type knownBlock struct {
	// ID is the monotonic simulation block identifier matching seq.
	ID int
	// Ref is the content-addressed block reference.
	Ref *block.BlockRef
	// Key is the canonical block_gc.BlockKey byte string.
	Key string
	// Payload holds the expected exact bytes stored in s4db.
	Payload []byte
	// Children lists child block IDs recorded in this block's GC child list.
	Children []int
}

// s4dbGCStore adapts a live s4db.DB opened on a FaultDevice to block_gc.AdoptStore
// so production block_gc.Land, block_gc.Collector, and block_gc.Audit run directly
// on top of s4db with zero modifications to production storage code.
type s4dbGCStore struct {
	db   *s4db.DB
	keys *store_kvkey.KVKey
}

// newS4DBGCStore builds a block_gc.AdoptStore adapter over db.
func newS4DBGCStore(db *s4db.DB) *s4dbGCStore {
	return &s4dbGCStore{
		db:   db,
		keys: store_kvkey.NewDefaultKVKey(),
	}
}

// InitAdopted durably initializes the GC liveness state as adopted, settled,
// with frees enabled and the settled generation certified, matching
// volume_kvtx's empty-volume bootstrap.
func (s *s4dbGCStore) InitAdopted(ctx context.Context) error {
	return s.Update(ctx, func(rec *block_gc.Records, _ block.StoreOps) error {
		// Write adopted liveness state with frees turned on.
		state := &block_gc.LivenessState{
			Adoption:                   block_gc.Adoption_ADOPTION_ADOPTED,
			Frees:                      true,
			Generation:                 block_gc.Generation_GENERATION_SETTLED,
			GenerationVerifierRevision: block_gc.ListVerifierRevision,
		}
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}

		// Certify the fresh empty generation so Collector.Collect frees immediately.
		return rec.CertifyGeneration(ctx)
	})
}

// Update runs fn inside one durable s4db write transaction.
func (s *s4dbGCStore) Update(ctx context.Context, fn func(rec *block_gc.Records, blocks block.StoreOps) error) error {
	return s.updateWithOrder(ctx, false, fn)
}

// updateWithOrder runs fn in an s4db write transaction, committing either
// durably (ordered=false) or ordered without flushing (ordered=true).
func (s *s4dbGCStore) updateWithOrder(ctx context.Context, ordered bool, fn func(rec *block_gc.Records, blocks block.StoreOps) error) error {
	// Open a writable s4db transaction bound to the GC records and block ops.
	tx, err := s.db.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	rec := block_gc.NewRecords(tx, gcPrefix)
	blocks := block_store_kvtx.NewKVTxBlock(s.keys, kvtx.NewTxStore(tx), 0)

	// Run the caller's mutations and discard on any callback error.
	if err := fn(rec, blocks); err != nil {
		tx.Discard()
		return err
	}

	// Commit ordered or durably as requested.
	if ordered {
		return tx.Commit(kvtx.WithOrderedCommitContext(ctx))
	}
	return tx.Commit(ctx)
}

// View runs fn in a read-only s4db snapshot over GC records.
func (s *s4dbGCStore) View(ctx context.Context, fn func(rec *block_gc.Records) error) error {
	tx, err := s.db.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	return fn(block_gc.NewRecords(tx, gcPrefix))
}

// ViewBlocks runs fn in a read-only s4db snapshot with both GC records and raw
// block reads.
func (s *s4dbGCStore) ViewBlocks(ctx context.Context, fn func(rec *block_gc.Records, blocks block.StoreOps) error) error {
	// Open a read-only s4db transaction for consistent record and block reads.
	tx, err := s.db.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()

	// Construct GC record and block views bound to the snapshot.
	rec := block_gc.NewRecords(tx, gcPrefix)
	blocks := block_store_kvtx.NewKVTxBlock(s.keys, kvtx.NewTxStore(tx), 0)
	return fn(rec, blocks)
}

// BlockStored reports whether s4db currently holds the bytes of ref.
func (s *s4dbGCStore) BlockStored(ctx context.Context, ref *block.BlockRef) (bool, error) {
	var exists bool
	err := s.ViewBlocks(ctx, func(_ *block_gc.Records, blocks block.StoreOps) error {
		var checkErr error
		exists, checkErr = blocks.GetBlockExists(ctx, ref)
		return checkErr
	})
	return exists, err
}

// ScanBlocks streams stored block refs in bounded batches of 256 keys without
// collecting the full database into memory.
func (s *s4dbGCStore) ScanBlocks(ctx context.Context, fn func(refs []*block.BlockRef) error) error {
	// Open a read-only snapshot iterator over the block key prefix.
	tx, err := s.db.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	prefix := s.keys.GetBlockFullPrefix()
	it := tx.Iterate(ctx, prefix, false, false)
	defer it.Close()

	// Seek to the first block key and stream decoded BlockRefs in fixed-size batches.
	if err := it.Seek(nil); err != nil {
		return err
	}
	const batchLimit = 256
	batch := make([]*block.BlockRef, 0, batchLimit)
	for ; it.Valid(); it.Next() {
		ref := &block.BlockRef{}
		if err := ref.UnmarshalVT(it.Key()[len(prefix):]); err != nil || ref.GetHash().Validate() != nil {
			continue
		}
		batch = append(batch, ref)
		if len(batch) == batchLimit {
			if err := fn(batch); err != nil {
				return err
			}
			batch = batch[:0]
		}
	}

	// Flush any trailing partial batch and report iterator errors.
	if err := it.Err(); err != nil {
		return err
	}
	if len(batch) > 0 {
		return fn(batch)
	}
	return nil
}

// LandTx executes block_gc.Land in either an ordered or durable s4db transaction.
func (s *s4dbGCStore) LandTx(
	ctx context.Context,
	ordered bool,
	now time.Time,
	entries []*block.PutBatchEntry,
	puts block_gc.PutHold,
	moves ...block_gc.BucketRoots,
) error {
	return s.updateWithOrder(ctx, ordered, func(rec *block_gc.Records, blocks block.StoreOps) error {
		_, err := block_gc.Land(ctx, rec, blocks, now, entries, puts, moves...)
		return err
	})
}

// DeleteBlockLikeBuggyGC removes both a block's bytes and its GC child list
// while leaving any pointing root intact; used solely by BugReclaimPinned to
// simulate a defective GC free of a pinned block.
func (s *s4dbGCStore) DeleteBlockLikeBuggyGC(ctx context.Context, ref *block.BlockRef) error {
	return s.updateWithOrder(ctx, false, func(rec *block_gc.Records, blocks block.StoreOps) error {
		if err := blocks.RmBlock(ctx, ref); err != nil {
			return err
		}
		return rec.DeleteChildren(ctx, ref)
	})
}

// InspectLiveAndPinned reads the actual s4db snapshot to determine which known
// blocks currently have intact bytes + GC child lists (live) and which are
// transitively reachable from held named roots (pinned). Any bytes/child-list
// mismatch or unknown root/child reference fails loudly.
func (s *s4dbGCStore) InspectLiveAndPinned(
	ctx context.Context,
	knownByID map[int]*knownBlock,
	knownByKey map[string]*knownBlock,
) (live []int, pinned []int, roots map[string]int, err error) {
	// Sort known IDs so inspection and error reporting are fully deterministic.
	ids := make([]int, 0, len(knownByID))
	for id := range knownByID {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	roots = make(map[string]int)

	// Inspect bytes, GC child lists, and named roots in one consistent snapshot.
	err = s.ViewBlocks(ctx, func(rec *block_gc.Records, blocks block.StoreOps) error {
		// Verify every known block's byte integrity and bytes/child-list parity.
		for _, id := range ids {
			kb := knownByID[id]
			data, found, getErr := blocks.GetBlock(ctx, kb.Ref)
			if getErr != nil {
				return getErr
			}
			_, hasList, listErr := rec.GetChildren(ctx, kb.Ref)
			if listErr != nil {
				return listErr
			}
			if found && !hasList {
				return fmt.Errorf("block %d has bytes without GC child list", id)
			}
			if !found && hasList {
				return fmt.Errorf("block %d has orphan GC child list without bytes", id)
			}
			if found {
				if !bytes.Equal(data, kb.Payload) {
					return fmt.Errorf("block %d payload corruption: got %d bytes, want %d", id, len(data), len(kb.Payload))
				}
				live = append(live, id)
			}
		}

		// Collect all currently held named roots in the DST bucket.
		queue := make([]*knownBlock, 0, len(ids))
		seen := make(map[int]struct{}, len(ids))
		listErr := rec.ListRoots(ctx, dstBucketID, "", func(name string, entry *block_gc.RootEntry) error {
			// Resolve each held root entry to its known block and seed the BFS queue.
			held := entry.GetHeld()
			if len(held) == 0 {
				return nil
			}
			kb, ok := knownByKey[string(held)]
			if !ok {
				return fmt.Errorf("root %q references unknown block key", name)
			}
			roots[name] = kb.ID
			if _, dup := seen[kb.ID]; !dup {
				seen[kb.ID] = struct{}{}
				queue = append(queue, kb)
			}
			return nil
		})
		if listErr != nil {
			return listErr
		}

		// Walk GC child lists breadth-first from roots to compute transitive pinned set.
		for len(queue) > 0 {
			// Pop the next reachable block and load its recorded child list.
			cur := queue[0]
			queue = queue[1:]
			pinned = append(pinned, cur.ID)
			children, hasList, chErr := rec.GetChildren(ctx, cur.Ref)
			if chErr != nil {
				return chErr
			}
			if !hasList {
				continue
			}

			// Enqueue each newly discovered child block referenced by cur.
			for _, childRef := range children {
				childKB, ok := knownByKey[string(block_gc.BlockKey(childRef))]
				if !ok {
					return fmt.Errorf("block %d references unknown child key", cur.ID)
				}
				if _, dup := seen[childKB.ID]; !dup {
					seen[childKB.ID] = struct{}{}
					queue = append(queue, childKB)
				}
			}
		}
		slices.Sort(pinned)
		return nil
	})
	return live, pinned, roots, err
}

// _ is a compile-time assertion that s4dbGCStore satisfies block_gc.AdoptStore.
var _ block_gc.AdoptStore = (*s4dbGCStore)(nil)
