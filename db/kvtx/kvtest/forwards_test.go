package kvtx_kvtest_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_kvtest "github.com/s4wave/spacewave/db/kvtx/kvtest"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	kvtx_vlogger "github.com/s4wave/spacewave/db/kvtx/vlogger"
	"github.com/s4wave/spacewave/db/s4db"
	"github.com/sirupsen/logrus"
)

// TestWrappersForward checks that each Store, Tx and Iterator wrapper a
// Volume can open over s4db implements every optional interface s4db's own
// type does, so a store feature the Volume detects, such as deferring a
// write to the commit, survives the wrapper.
func TestWrappersForward(t *testing.T) {
	// Open an s4db store and read its own transaction and iterator types.
	ctx := t.Context()
	db, err := s4db.Open(filepath.Join(t.TempDir(), "forwards.s4db"), s4db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	baseTx, baseIt := openTypes(ctx, t, db)

	// Check each Store wrapper and the transaction and iterator it opens.
	le := logrus.NewEntry(logrus.New())
	stores := []kvtx.Store{
		kvtx_vlogger.NewVLogger(le, db),
		kvtx_prefixer.NewPrefixer(db, []byte("p/")),
		kvtx.NewOrderedStore(db),
		kvtx_kvtest.NewCountingStore(db),
		kvtx_kvtest.NewFaultStore(db, kvtx_kvtest.FaultBeforeCommit),
	}
	for _, store := range stores {
		kvtx_kvtest.RequireForwards(t, store, db, kvtx.StoreExtensions)
		tx, it := openTypes(ctx, t, store)
		kvtx_kvtest.RequireForwards(t, tx, baseTx, kvtx.TxExtensions)
		kvtx_kvtest.RequireForwards(t, it, baseIt, kvtx.IteratorExtensions)
	}

	// Check the store view a Volume opens over one s4db transaction.
	inner, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer inner.Discard()
	tx, it := openTypes(ctx, t, kvtx.NewTxStore(inner))
	kvtx_kvtest.RequireForwards(t, tx, baseTx, kvtx.TxExtensions)
	kvtx_kvtest.RequireForwards(t, it, baseIt, kvtx.IteratorExtensions)
}

// openTypes opens a write transaction of store and an iterator in it,
// closes both and returns them for their types.
func openTypes(ctx context.Context, t *testing.T, store kvtx.Store) (kvtx.Tx, kvtx.Iterator) {
	t.Helper()
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	it := tx.Iterate(ctx, nil, true, false)
	it.Close()
	return tx, it
}
