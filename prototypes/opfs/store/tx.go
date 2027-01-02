//go:build js && wasm

package store

import (
	"bytes"
	"context"
	"slices"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/kvtx"
	opfs "github.com/s4wave/spacewave/prototypes/opfs/go-opfs"
)

// opfsTx implements kvtx.Tx backed by OPFS flat files.
type opfsTx struct {
	store     *Store
	write     bool
	discarded atomic.Bool
}

func newTx(s *Store, write bool) *opfsTx {
	return &opfsTx{store: s, write: write}
}

// getShardDir returns the shard directory for an encoded key, creating if write.
func (t *opfsTx) getShardDir(encoded string) (*opfs.DirectoryHandle, error) {
	shard := shardPrefix(encoded)
	return t.store.data.GetDirectoryHandle(shard, t.write)
}

// Size returns the number of keys in the store.
func (t *opfsTx) Size(ctx context.Context) (uint64, error) {
	if t.discarded.Load() {
		return 0, kvtx.ErrDiscarded
	}
	// Count all files across all shard dirs.
	entries, err := t.store.data.Entries()
	if err != nil {
		return 0, err
	}
	var count uint64
	for _, e := range entries {
		if e.Kind != "directory" {
			continue
		}
		dir := e.AsDirectoryHandle()
		files, err := dir.Entries()
		if err != nil {
			return 0, err
		}
		for _, f := range files {
			if f.Kind == "file" {
				count++
			}
		}
	}
	return count, nil
}

// openKey returns the file that holds key, or nil when the key is not set.
func (t *opfsTx) openKey(key []byte) (*opfs.FileHandle, error) {
	// Reject a finished transaction and an empty key.
	if t.discarded.Load() {
		return nil, kvtx.ErrDiscarded
	}
	if len(key) == 0 {
		return nil, kvtx.ErrEmptyKey
	}

	// A key whose shard or file is missing is not set. Any other error is a
	// storage failure.
	encoded := encodeKey(key)
	dir, err := t.getShardDir(encoded)
	if opfs.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	fh, err := dir.GetFileHandle(encoded, false)
	if opfs.IsNotFound(err) {
		return nil, nil
	}
	return fh, err
}

// Get returns the value for a key.
func (t *opfsTx) Get(ctx context.Context, key []byte) ([]byte, bool, error) {
	// Find the key's file.
	fh, err := t.openKey(key)
	if err != nil || fh == nil {
		return nil, false, err
	}

	// Read the value.
	data, err := fh.ReadFile()
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// Exists checks if a key exists.
func (t *opfsTx) Exists(ctx context.Context, key []byte) (bool, error) {
	fh, err := t.openKey(key)
	return fh != nil, err
}

// Set writes a key-value pair.
func (t *opfsTx) Set(ctx context.Context, key, value []byte) error {
	if t.discarded.Load() {
		return kvtx.ErrDiscarded
	}
	if !t.write {
		return kvtx.ErrNotWrite
	}
	if len(key) == 0 {
		return kvtx.ErrEmptyKey
	}

	encoded := encodeKey(key)
	dir, err := t.getShardDir(encoded)
	if err != nil {
		return err
	}

	fh, err := dir.GetFileHandle(encoded, true)
	if err != nil {
		return err
	}

	ops, err := fh.OpenFileOps()
	if err != nil {
		return err
	}

	// Read old size for tally adjustment.
	fi, _ := ops.Stat()
	var oldSize int64
	if fi != nil {
		oldSize = fi.Size()
	}

	// Truncate first to clear old data.
	if err := ops.Truncate(0); err != nil {
		_ = ops.Close()
		return err
	}

	if len(value) > 0 {
		_, err = ops.Write(value)
		if err != nil {
			_ = ops.Close()
			return err
		}
	}

	if err := ops.Flush(); err != nil {
		_ = ops.Close()
		return err
	}

	// Update tally: subtract old, add new.
	t.store.mu.Lock()
	t.store.tally -= uint64(oldSize)
	t.store.tally += uint64(len(value))
	t.store.mu.Unlock()

	return ops.Close()
}

// Delete removes a key. Deleting a key that is not set does nothing.
func (t *opfsTx) Delete(ctx context.Context, key []byte) error {
	// Find the file, unless the transaction cannot write.
	if !t.discarded.Load() && !t.write {
		return kvtx.ErrNotWrite
	}
	fh, err := t.openKey(key)
	if err != nil || fh == nil {
		return err
	}

	// Measure the value, then remove its file.
	data, err := fh.ReadFile()
	if err != nil {
		return err
	}
	encoded := encodeKey(key)
	dir, err := t.getShardDir(encoded)
	if err != nil {
		return err
	}
	if err := dir.RemoveEntry(encoded, false); err != nil {
		return err
	}

	// Count the space only once it is free.
	t.store.mu.Lock()
	t.store.tally -= uint64(len(data))
	t.store.mu.Unlock()
	return nil
}

// ScanPrefix iterates over keys with a prefix, calling cb for each.
func (t *opfsTx) ScanPrefix(ctx context.Context, prefix []byte, cb func(key, value []byte) error) error {
	if t.discarded.Load() {
		return kvtx.ErrDiscarded
	}

	it := t.Iterate(ctx, prefix, true, false)
	defer it.Close()
	for it.Next() {
		val, err := it.Value()
		if err != nil {
			return err
		}
		if err := cb(it.Key(), val); err != nil {
			return err
		}
	}
	return it.Err()
}

// ScanPrefixKeys iterates over keys with a prefix.
func (t *opfsTx) ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error {
	if t.discarded.Load() {
		return kvtx.ErrDiscarded
	}

	it := t.Iterate(ctx, prefix, true, false)
	defer it.Close()
	for it.Next() {
		if err := cb(it.Key()); err != nil {
			return err
		}
	}
	return it.Err()
}

// Iterate returns an iterator over keys with the given prefix.
func (t *opfsTx) Iterate(ctx context.Context, prefix []byte, doSort, reverse bool) kvtx.Iterator {
	// List the shards, unless the transaction is finished.
	if t.discarded.Load() {
		return kvtx.NewErrIterator(kvtx.ErrDiscarded)
	}
	shards, err := t.store.data.Entries()
	if err != nil {
		return kvtx.NewErrIterator(err)
	}

	// Collect the matching keys of every shard.
	var keys [][]byte
	for _, shard := range shards {
		if shard.Kind != "directory" {
			continue
		}
		files, err := shard.AsDirectoryHandle().Entries()
		if err != nil {
			return kvtx.NewErrIterator(err)
		}
		for _, f := range files {
			if f.Kind != "file" {
				continue
			}
			key, err := decodeKey(f.Name)
			if err == nil && bytes.HasPrefix(key, prefix) {
				keys = append(keys, key)
			}
		}
	}

	// Put the keys in iteration order.
	if doSort {
		slices.SortFunc(keys, bytes.Compare)
		if reverse {
			slices.Reverse(keys)
		}
	}
	return &opfsIterator{tx: t, keys: keys, reverse: doSort && reverse, pos: -1}
}

// Commit commits the transaction.
func (t *opfsTx) Commit(ctx context.Context) error {
	if t.discarded.Swap(true) {
		return kvtx.ErrDiscarded
	}
	// OPFS writes are already persisted via flush in Set.
	return nil
}

// Discard discards the transaction.
func (t *opfsTx) Discard() {
	t.discarded.Store(true)
}

// _ is a type assertion
var _ kvtx.Tx = (*opfsTx)(nil)
