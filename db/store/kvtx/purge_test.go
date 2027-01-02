package store_kvtx

import (
	"context"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// strictScanStore fails a transaction that changes during its own scan, which
// a store's cursor may answer by skipping keys.
type strictScanStore struct {
	kvtx.Store
}

// NewTransaction returns a transaction that refuses deletes during its scans.
func (s *strictScanStore) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	tx, err := s.Store.NewTransaction(ctx, write)
	if err != nil {
		return nil, err
	}
	return &strictScanTx{Tx: tx}, nil
}

// strictScanTx is a transaction of a strictScanStore.
type strictScanTx struct {
	kvtx.Tx
	// scanning is set while a scan delivers keys.
	scanning bool
	// deletedInScan is set once a delete ran during a scan.
	deletedInScan bool
}

// ScanPrefix scans with deletes refused.
func (t *strictScanTx) ScanPrefix(ctx context.Context, prefix []byte, cb func(key, value []byte) error) error {
	t.scanning = true
	defer func() { t.scanning = false }()
	return t.Tx.ScanPrefix(ctx, prefix, cb)
}

// ScanPrefixKeys scans with deletes refused.
func (t *strictScanTx) ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error {
	t.scanning = true
	defer func() { t.scanning = false }()
	return t.Tx.ScanPrefixKeys(ctx, prefix, cb)
}

// Delete removes key, or skips it during a scan as a moved cursor may.
func (t *strictScanTx) Delete(ctx context.Context, key []byte) error {
	if t.scanning && t.deletedInScan {
		return nil
	}
	t.deletedInScan = t.scanning
	return t.Tx.Delete(ctx, key)
}

// TestPurgeDeletesAfterScan checks that purge removes every key of a store
// whose scans do not follow changes made underneath them.
func TestPurgeDeletesAfterScan(t *testing.T) {
	// Store keys to purge.
	ctx := t.Context()
	store := &strictScanStore{Store: store_kvtx_inmem.NewStore()}
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for i := range 100 {
		if err := tx.Set(ctx, strconv.AppendInt(nil, int64(i), 10), []byte("value")); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Nothing remains after the purge.
	if err := purge(ctx, store); err != nil {
		t.Fatal(err)
	}
	rtx, err := store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	if size, err := rtx.Size(ctx); err != nil || size != 0 {
		t.Fatalf("purge left %d keys, %v", size, err)
	}
}
