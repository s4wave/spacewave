package world_block

import (
	"bytes"
	"context"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/world"
)

// ReadThrough wraps the engine's block store: get reads every block through
// the store it wraps, and put sees every block written to it.
type ReadThrough struct {
	// Get reads ref from store.
	Get func(ctx context.Context, store block.StoreOps, ref *block.BlockRef) ([]byte, bool, error)
	// Put sees ref after store writes it.
	Put func(ref *block.BlockRef)
}

// WrapBlockStore routes the engine's block reads and writes through rt.
func WrapBlockStore(e *Engine, rt ReadThrough) {
	// Wrap the store under the publication lock, keeping its pins, stages and
	// proofs.
	locked := e.bcast.Lock()
	defer locked.Unlock()
	e.writeBlockStore = newReadThroughStore(e.writeBlockStore, rt)
}

// newReadThroughStore wraps store's reads and writes in rt.
func newReadThroughStore(store block.StoreOps, rt ReadThrough) *readThroughStore {
	leases, _ := store.(block.LeasedRoots)
	proofs, _ := store.(block.RootProofs)
	return &readThroughStore{StoreOps: store, LeasedRoots: leases, RootProofs: proofs, rt: rt}
}

// readThroughStore is a block store whose reads and writes pass through a
// ReadThrough.
type readThroughStore struct {
	block.StoreOps
	block.LeasedRoots
	block.RootProofs
	// rt sees each read and write.
	rt ReadThrough
}

// GetBlock reads ref through rt.
func (s *readThroughStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	return s.rt.Get(ctx, s.StoreOps, ref)
}

// PutBlock writes data and shows its ref to rt.
func (s *readThroughStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	ref, existed, err := s.StoreOps.PutBlock(ctx, data, opts)
	if err == nil && s.rt.Put != nil {
		s.rt.Put(ref)
	}
	return ref, existed, err
}

// PutBlockBatch writes entries and shows their refs to rt.
func (s *readThroughStore) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	existed, err := s.StoreOps.PutBlockBatch(ctx, entries)
	if err == nil && s.rt.Put != nil {
		for _, ent := range entries {
			s.rt.Put(ent.Ref)
		}
	}
	return existed, err
}

// OpenStage opens a stage on the wrapped store whose reads and writes also
// pass through rt.
func (s *readThroughStore) OpenStage(ctx context.Context) (block.StoreOps, func(), error) {
	staged, release, err := s.LeasedRoots.OpenStage(ctx)
	if err != nil {
		return nil, nil, err
	}
	return newReadThroughStore(staged, s.rt), release, nil
}

// ObjectRevWake returns the channel the next change to key closes in the
// write transaction's World state.
func ObjectRevWake(t *EngineTx, key string) <-chan struct{} {
	return t.writeTx.state.objectWake(key).Woken
}

// RevWatchKeys returns how many keys have waiters in the transaction's World
// state.
func RevWatchKeys(t *EngineTx) int {
	if t.writeTx != nil {
		return t.writeTx.state.revs.keyCount()
	}
	return t.readTx.Load().state.revs.keyCount()
}

// BuildNodeGraphRoot exposes the regeneration build to the external tests.
var BuildNodeGraphRoot = buildNodeGraphRoot

// SetTypeListBatchSize sets the postings ReadObjectTypes buffers before each
// batched log read until t ends.
func SetTypeListBatchSize(t testing.TB, n int) {
	prev := typeListBatchSize
	typeListBatchSize = n
	t.Cleanup(func() { typeListBatchSize = prev })
}

// GraphKeyValuesForTest returns every key and value of the graph tree of the
// World tx reads.
func GraphKeyValuesForTest(ctx context.Context, tx world.Tx) (map[string]string, error) {
	// Scan the graph tree under the transaction's read lock.
	etx := tx.(*EngineTx)
	return performOpValue(ctx, etx, func(t *Tx) (map[string]string, error) {
		return lockedValue(ctx, t, false, func() (map[string]string, error) {
			// Open the graph tree and copy every key and value.
			kv, err := t.state.graphKvTx(ctx)
			if err != nil {
				return nil, err
			}
			out := make(map[string]string)
			err = kv.ScanPrefix(ctx, nil, func(key, value []byte) error {
				out[string(key)] = string(value)
				return nil
			})
			return out, err
		})
	})
}

// ApplyGraphKVDiffForTest applies raw KV puts and deletes directly to the
// World's graph tree in one committed transaction, for exact per-key-family
// page-write attribution measurements.
func ApplyGraphKVDiffForTest(
	ctx context.Context,
	eng *Engine,
	puts map[string][]byte,
	dels []string,
) error {
	// Open a write transaction on the engine.
	wtx, err := eng.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	etx := wtx.(*EngineTx)

	// Apply the raw KV batch directly to the graph tree.
	err = etx.performOp(ctx, func(t *Tx) error {
		return t.locked(ctx, true, func() error {
			kv, err := t.state.graphKvTx(ctx)
			if err != nil {
				return err
			}
			if batch, ok := kv.(kvtx.WriteBatchTxOps); ok {
				entries := make([]kvtx.WriteBatchEntry, 0, len(dels)+len(puts))
				for _, k := range dels {
					entries = append(entries, kvtx.WriteBatchEntry{Key: []byte(k), Delete: true})
				}
				for k, v := range puts {
					entries = append(entries, kvtx.WriteBatchEntry{Key: []byte(k), Value: v})
				}
				slices.SortFunc(entries, func(a, b kvtx.WriteBatchEntry) int {
					return bytes.Compare(a.Key, b.Key)
				})
				if err := batch.ApplyWriteBatch(ctx, entries); err != nil {
					return err
				}
			} else {
				for _, k := range dels {
					if err := kv.Delete(ctx, []byte(k)); err != nil {
						return err
					}
				}
				for k, v := range puts {
					if err := kv.Set(ctx, []byte(k), v); err != nil {
						return err
					}
				}
			}
			t.state.bcs.MarkDirty()
			return nil
		})
	})
	if err != nil {
		wtx.Discard()
		return err
	}

	// Commit the transaction so the graph tree flushes into the new World root.
	return wtx.Commit(ctx)
}
