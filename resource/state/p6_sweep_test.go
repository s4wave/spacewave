package resource_state

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/object"
)

type hookObjStore struct {
	object.ObjectStore
	mtx       sync.Mutex
	val       []byte
	onGetRead func()
}

type hookTx struct {
	kvtx.Tx
	store *hookObjStore
	write bool
	snap  []byte
	pend  []byte
	dirty bool
}

func (s *hookObjStore) NewTransaction(_ context.Context, write bool) (kvtx.Tx, error) {
	s.mtx.Lock()
	snap := append([]byte(nil), s.val...)
	s.mtx.Unlock()
	return &hookTx{store: s, write: write, snap: snap}, nil
}

func (t *hookTx) Get(_ context.Context, _ []byte) ([]byte, bool, error) {
	if t.store.onGetRead != nil {
		t.store.onGetRead()
	}
	if len(t.snap) == 0 {
		return nil, false, nil
	}
	return t.snap, true, nil
}

func (t *hookTx) Set(_ context.Context, _ []byte, val []byte) error {
	t.pend = append([]byte(nil), val...)
	t.dirty = true
	return nil
}

func (t *hookTx) Commit(_ context.Context) error {
	if t.dirty {
		t.store.mtx.Lock()
		t.store.val = t.pend
		t.store.mtx.Unlock()
	}
	return nil
}

func (t *hookTx) Discard() {}

func TestObjectStoreStateAtomGetDoesNotPairStaleDataWithNewSeqno(t *testing.T) {
	ctx := t.Context()
	store := &hookObjStore{val: []byte(`{"v":0}`)}
	atom := NewObjectStoreStateAtom("test-atom", store)

	// Simulate a Set completing right after Get's read transaction snapshots
	// the old value, before Get returns. Get must NOT stamp the old value with
	// the new seqno, otherwise WatchState would skip the update forever.
	var fired atomic.Bool
	store.onGetRead = func() {
		if fired.CompareAndSwap(false, true) {
			if _, err := atom.Set(ctx, `{"v":1}`); err != nil {
				t.Errorf("concurrent Set failed: %v", err)
			}
		}
	}

	gotVal, gotSeqno, err := atom.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gotVal == `{"v":0}` && gotSeqno >= 1 {
		t.Fatalf("Get paired stale value %s with new seqno %d (missed-update race)", gotVal, gotSeqno)
	}
}

func TestStateAtomManagerReleaseClearsCachedStores(t *testing.T) {
	released := false
	mgr := NewStateAtomManager(nil, "store-id", "vol-id")
	mgr.objStore = &hookObjStore{}
	mgr.releaseObjStore = func() { released = true }
	mgr.stores["s1"] = NewObjectStoreStateAtom("s1", mgr.objStore)

	mgr.Release()

	if !released {
		t.Fatal("Release did not call releaseObjStore")
	}
	if mgr.objStore != nil {
		t.Fatal("Release left stale objStore cached")
	}
	if len(mgr.stores) != 0 {
		t.Fatalf("Release left %d stale stores cached", len(mgr.stores))
	}
}
