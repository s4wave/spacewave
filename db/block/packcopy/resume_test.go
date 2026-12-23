package packcopy

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	"github.com/s4wave/spacewave/db/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	store_kvtx_sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// errCrash stops a pass at a durable write.
var errCrash = errors.New("crash")

// failingStore refuses to write while failed is set.
type failingStore struct {
	kvtx.Store
	// failed is set while the store refuses.
	failed bool
}

// NewTransaction opens a transaction unless it would write to a failed store.
func (s *failingStore) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	if write && s.failed {
		return nil, errCrash
	}
	return s.Store.NewTransaction(ctx, write)
}

// resumeFixture copies test graphs into one target over several passes, each
// opening the target afresh as a restart does.
type resumeFixture struct {
	// client reaches the target's bucket.
	client *block_store_s3.Client
	// source holds every block.
	source *countingSource
	// index is the target's pack index.
	index kvtx.Store
	// proofs and account outlive a pass.
	proofs, account *failingStore
	// failPacks fails every pack after the first n.
	failPacks func(n int64)
	// healPacks lets packs land again.
	healPacks func()
}

// newResumeFixture builds a fixture whose source holds blocks.
func newResumeFixture(t *testing.T, blocks ...*testBlock) *resumeFixture {
	t.Helper()

	// Serve the blocks with their true refs.
	stored := make(map[string]*block.StoredBlock, len(blocks))
	for _, b := range blocks {
		stored[b.ref.MarshalString()] = &block.StoredBlock{Data: b.data, Refs: b.refs, RefsSource: block.RefsAsserted}
	}

	// Build the target's stores.
	bucket, client := s3test.New(t)
	return &resumeFixture{
		client:  client,
		source:  &countingSource{blocks: stored},
		index:   store_kvtx_inmem.NewStore(),
		proofs:  &failingStore{Store: store_kvtx_inmem.NewStore()},
		account: &failingStore{Store: store_kvtx_inmem.NewStore()},
		failPacks: func(n int64) {
			var packs atomic.Int64
			bucket.FailPut(func(key string) bool {
				return strings.HasPrefix(key, "v2/packs/") && packs.Add(1) > n
			})
		},
		healPacks: func() { bucket.FailPut(nil) },
	}
}

// pass copies what root reaches in packs of two blocks, one at a time.
func (f *resumeFixture) pass(ctx context.Context, root *testBlock) (*Result, error) {
	target := block_store_s3.NewPackStore(logrus.NewEntry(logrus.New()), f.client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: f.index})
	defer target.Close()
	return Copy(ctx, &Options{
		Roots:   []*block.BlockRef{root.ref},
		Target:  smallPacks{target},
		Sources: []Source{f.source},
		Proofs:  f.proofs,
		Holes:   func(*block.BlockRef, string) error { return nil },
		Uploads: 1,
		BeforeWrite: func(ctx context.Context, batch []*block.PutBatchEntry) error {
			return RecordChildLists(ctx, f.account, batch)
		},
	})
}

// checkComplete fails unless the target holds every block with its refs and
// the account store lists each block's children.
func (f *resumeFixture) checkComplete(t *testing.T, ctx context.Context, blocks ...*testBlock) {
	t.Helper()

	// Read the packs through a store that shares nothing with the copy.
	reader := block_store_s3.NewPackStore(logrus.NewEntry(logrus.New()), f.client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true})
	defer reader.Close()
	for _, b := range blocks {
		stored, err := reader.GetStoredBlock(ctx, b.ref)
		if err != nil {
			t.Fatal(err)
		}
		if stored == nil || len(stored.Refs) != len(b.refs) {
			t.Errorf("target holds %q as %v", b.data, stored)
		}
	}

	// Read the child lists.
	tx, err := f.account.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	records := volume_kvtx.OpenRecords(tx)
	for _, b := range blocks {
		kids, src, err := records.GetChildList(ctx, b.ref)
		if err != nil {
			t.Fatal(err)
		}
		if src != block.RefsAsserted || len(kids) != len(b.refs) {
			t.Errorf("child list of %q: %d children, source %v", b.data, len(kids), src)
		}
	}
}

// TestCopyResumesBelowHeldParent checks that a copy stopped after a parent's
// pack lands, but not those of its later children, copies them when it
// resumes, from the same root and from a newer one that shares the parent.
func TestCopyResumesBelowHeldParent(t *testing.T) {
	t.Run("same root", func(t *testing.T) { checkResumeBelowHeld(t, false) })
	t.Run("newer root", func(t *testing.T) { checkResumeBelowHeld(t, true) })
}

// checkResumeBelowHeld stops a copy between a parent's pack and those of its
// later children, then resumes it, from another root when newer is set.
func checkResumeBelowHeld(t *testing.T, newer bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()

	// Give the parent four children. A parent is packed with its first child,
	// so the others land in later packs.
	kids := []*testBlock{newTestBlock(t, "a"), newTestBlock(t, "b"), newTestBlock(t, "c"), newTestBlock(t, "d")}
	parent := newTestBlock(t, "parent", kids...)
	root := newTestBlock(t, "root", parent)
	added := newTestBlock(t, "added")
	newRoot := newTestBlock(t, "new root", parent, added)
	f := newResumeFixture(t, append([]*testBlock{parent, root, added, newRoot}, kids...)...)

	// Stop after the first pack.
	f.failPacks(1)
	if _, err := f.pass(ctx, root); err == nil {
		t.Fatal("a failed pack must fail the run")
	}
	f.healPacks()

	// Resume.
	want := append([]*testBlock{root, parent}, kids...)
	if newer {
		root, want = newRoot, append([]*testBlock{newRoot, added, parent}, kids...)
	}
	result, err := f.pass(ctx, root)
	if err != nil || !result.Complete {
		t.Fatalf("resume: %+v, %v", result, err)
	}
	if result.Held == 0 {
		t.Fatal("the stopped pass left no held block to resume below")
	}
	f.checkComplete(t, ctx, want...)
}

// TestCopyKeepsChildListsOverCrash checks that a crash at any durable write of
// a pack leaves no copied block without its child list after a resume.
func TestCopyKeepsChildListsOverCrash(t *testing.T) {
	t.Run("lists", func(t *testing.T) {
		checkCrash(t, func(f *resumeFixture) { f.account.failed = true })
	})
	t.Run("pack", func(t *testing.T) {
		checkCrash(t, func(f *resumeFixture) { f.failPacks(0) })
	})
	t.Run("proofs", func(t *testing.T) {
		checkCrash(t, func(f *resumeFixture) { f.proofs.failed = true })
	})
}

// checkCrash copies a graph with a store failed by crash, then resumes it.
func checkCrash(t *testing.T, crash func(f *resumeFixture)) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	leaf := newTestBlock(t, "leaf")
	parent := newTestBlock(t, "parent", leaf)
	root := newTestBlock(t, "root", parent)
	f := newResumeFixture(t, leaf, parent, root)

	// Stop at the failed store.
	crash(f)
	if _, err := f.pass(ctx, root); err == nil {
		t.Fatal("a failed store must fail the run")
	}

	// Resume with every store working.
	f.account.failed, f.proofs.failed = false, false
	f.healPacks()
	result, err := f.pass(ctx, root)
	if err != nil || !result.Complete {
		t.Fatalf("resume: %+v, %v", result, err)
	}
	f.checkComplete(t, ctx, root, parent, leaf)
}

// TestRecordChildListsAtOnce checks that packs uploading at once can record
// their child lists in one SQLite account store.
func TestRecordChildListsAtOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	account, err := store_kvtx_sqlite.OpenWithPragmas(ctx, filepath.Join(t.TempDir(), "account.db"), "kv", store_kvtx_sqlite.Pragmas{Sync: store_kvtx_sqlite.SyncFull, WithoutRowID: true})
	if err != nil {
		t.Fatal(err)
	}
	defer account.Close()

	// Record eight packs at once, several times each.
	leaf := newTestBlock(t, "leaf")
	var eg errgroup.Group
	for pack := range 8 {
		eg.Go(func() error {
			for round := range 10 {
				batch := make([]*block.PutBatchEntry, 500)
				for i := range batch {
					ref, err := block.BuildBlockRef(fmt.Appendf(nil, "%d %d %d", pack, round, i), nil)
					if err != nil {
						return err
					}
					batch[i] = &block.PutBatchEntry{Ref: ref, Refs: []*block.BlockRef{leaf.ref}}
				}
				if err := RecordChildLists(ctx, account, batch); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		t.Fatal(err)
	}

	// Count the lists.
	tx, err := account.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if n, err := tx.Size(ctx); err != nil || n != 8*10*500 {
		t.Fatalf("account store holds %d lists, %v; want 40000", n, err)
	}
}
