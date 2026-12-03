package kvtx

import (
	"context"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
)

// openOptimisticVolume opens a Volume over an s4db store, whose write
// transactions may run optimistically, frees off.
func openOptimisticVolume(t *testing.T) *Volume {
	t.Helper()
	ctx := t.Context()
	db, err := s4db.Open(filepath.Join(t.TempDir(), "optimistic.s4db"), s4db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	v, err := NewVolume(ctx, "test/optimistic", store_kvkey.NewDefaultKVKey(), newOrderedSeekGuard(t, db), &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close() })
	return v
}

// runPaused runs body in a goroutine, which signals paused and waits for
// resume in its first attempt, commits between while it waits, failing when
// between waits for body, and then lets body finish.
func runPaused(t *testing.T, body func(paused, resume chan struct{}) error, between func()) {
	t.Helper()
	paused, resume := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- body(paused, resume) }()
	select {
	case <-paused:
	case err := <-done:
		t.Fatalf("body ended before its first attempt paused: %v", err)
	}

	// Commit between while body reads. A body holding the writer would
	// block between.
	committed := make(chan struct{})
	go func() {
		between()
		close(committed)
	}()
	select {
	case <-committed:
	case <-time.After(5 * time.Second):
		t.Fatal("a write waited for a transaction that was reading")
	}
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestCacheFillOptimistic runs cache fills on a store with optimistic
// transactions while other writers commit. A fill reading without the writer
// lets another write commit meanwhile. A fill lands through Land, which
// advances the log positions at its commit, so a commit that only logs
// meanwhile forces no rerun. A commit that stores the block a fill found
// absent forces a rerun that finds it stored, so two writers never both give
// birth to one block, and the block keeps its child list.
func TestCacheFillOptimistic(t *testing.T) {
	ctx := t.Context()
	v := openOptimisticVolume(t)
	put := func(bucket string, data []byte) *block.BlockRef {
		t.Helper()
		ref, _, err := v.PrepareOwnedBlock(ctx, bucket, data, &block.PutOpts{RefsKnown: true})
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}

	// fill fills data referencing refs, pausing its first attempt after the
	// put so between can commit, and reports its attempts.
	fill := func(data []byte, refs []*block.BlockRef, between func()) (attempts int, existed bool) {
		t.Helper()
		runPaused(t, func(paused, resume chan struct{}) error {
			entry := &block.PutBatchEntry{Data: data, Refs: refs, RefsKnown: true}
			return v.withDirectOptimistic(ctx, func(p *physicalTx) error {
				attempts++
				found, _, err := v.landFill(ctx, p, "b", []*block.PutBatchEntry{entry})
				if err == nil {
					existed = found[0]
				}
				if err != nil || attempts != 1 {
					return err
				}
				paused <- struct{}{}
				<-resume
				return nil
			})
		}, between)
		return attempts, existed
	}

	// A commit that logs holders meanwhile forces no rerun: the fill lands
	// referencing a stored child on its first attempt.
	child := put("other", []byte("stored child"))
	moved := put("other", []byte("moved root"))
	attempts, existed := fill([]byte("filled interior"), []*block.BlockRef{child}, func() {
		if err := v.SetBucketRoots(ctx, "b", nil, []block.NamedRoot{{Name: "main", Ref: moved}}); err != nil {
			t.Error(err)
		}
	})
	if attempts != 1 || existed {
		t.Fatalf("fill beside a logging commit ran %d attempts, existed %v; want 1 attempt giving birth", attempts, existed)
	}

	// A block another writer stores after the fill found it absent makes the
	// fill run again and find it stored.
	data := []byte("absent then stored")
	var ref *block.BlockRef
	attempts, existed = fill(data, nil, func() { ref = put("other", data) })
	if attempts != 2 || !existed {
		t.Fatalf("fill of a block stored meanwhile ran %d attempts, existed %v; want 2 attempts finding it stored", attempts, existed)
	}
	got, found, err := v.GetBlock(ctx, ref)
	if err != nil || !found || string(got) != string(data) {
		t.Fatalf("filled block: found %v, data %q, err %v", found, got, err)
	}
	listed, err := v.HasChildLists(ctx, []*block.BlockRef{ref})
	if err != nil || !listed[0] {
		t.Fatalf("filled block listed %v err %v; want its child list kept", listed, err)
	}
}

// TestPutOptimistic runs block puts on a store with optimistic transactions
// while other puts commit. A put reading without the writer lets another put
// commit meanwhile, and Land advances the log heads at the commit, so a put
// that only logs meanwhile, even an up for the paused put's child, forces no
// rerun. A put that stores the block the paused put found absent forces one
// rerun, which finds it stored, so the audit finds every count whole.
func TestPutOptimistic(t *testing.T) {
	ctx := t.Context()
	v := openOptimisticVolume(t)
	entry := func(data string, refs ...*block.BlockRef) *block.PutBatchEntry {
		t.Helper()
		ref, err := block.BuildBlockRef([]byte(data), nil)
		if err != nil {
			t.Fatal(err)
		}
		return &block.PutBatchEntry{Ref: ref, Data: []byte(data), Refs: refs, RefsKnown: true}
	}
	store := func(entries ...*block.PutBatchEntry) {
		t.Helper()
		if _, err := v.PutBlockBatch(ctx, entries); err != nil {
			t.Error(err)
		}
	}

	// put puts entries through the put runner, pausing its first attempt
	// after Land so between can commit, and reports its attempts.
	put := func(entries []*block.PutBatchEntry, between func()) (attempts int) {
		t.Helper()
		runPaused(t, func(paused, resume chan struct{}) error {
			run := v.withDirectPut(true)
			_, err := v.putEntries(ctx, func(ctx context.Context, fn func(*physicalTx) error) error {
				return run(ctx, func(p *physicalTx) error {
					attempts++
					if err := fn(p); err != nil || attempts != 1 {
						return err
					}
					paused <- struct{}{}
					<-resume
					return nil
				})
			}, entries)
			return err
		}, between)
		return attempts
	}

	// A put of an unrelated block, which logs its holders, commits beside a
	// paused put without making it run again.
	if n := put([]*block.PutBatchEntry{entry("x")}, func() { store(entry("y")) }); n != 1 {
		t.Fatalf("put beside a put that only logs ran %d attempts, want 1", n)
	}

	// A put that gives the paused put's child another holder only logs an
	// up for it, as the paused put does, so neither runs again and netting
	// counts both holders.
	c := entry("shared child")
	store(c)
	p, q := entry("parent p", c.Ref), entry("parent q", c.Ref)
	if n := put([]*block.PutBatchEntry{p}, func() { store(q) }); n != 1 {
		t.Fatalf("put beside a put of its child's other parent ran %d attempts, want 1", n)
	}

	// A put that stores the block the paused put found absent makes it run
	// again and find it stored, so the block is born once.
	z := entry("absent then stored")
	if n := put([]*block.PutBatchEntry{z}, func() { store(z) }); n != 2 {
		t.Fatalf("put beside a put of the same block ran %d attempts, want 2", n)
	}
	for _, e := range []*block.PutBatchEntry{entry("x"), entry("y"), c, p, q, z} {
		if got, found, err := v.GetBlock(ctx, e.Ref); err != nil || !found || string(got) != string(e.Data) {
			t.Fatalf("block %q: found %v, err %v", e.Data, found, err)
		}
	}
	res, err := v.Audit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Undercount != 0 || res.LiveQueued != 0 {
		t.Fatalf("audit found %d undercounted (sample %v) and %d live queued blocks", res.Undercount, res.UndercountSample, res.LiveQueued)
	}
}

// TestPutOptimisticLosesNoPut tries to lose a put: writers put parents over
// shared leaves at once, while the collector runs passes, so puts conflict on
// the shared counts, on the state netting writes, and on the add revision and
// log heads their commits raise. Rooting half the parents and collecting past
// the grace period must then keep each rooted parent and every leaf, free each
// unrooted parent, and leave an audit that finds no undercount, no live block
// queued and no leak. It runs with optimistic puts and with the locked path the
// switch restores.
func TestPutOptimisticLosesNoPut(t *testing.T) {
	for _, optimistic := range []bool{true, false} {
		t.Run("optimistic="+strconv.FormatBool(optimistic), func(t *testing.T) {
			testPutsLoseNone(t, optimistic)
		})
	}
}

// testPutsLoseNone runs TestPutOptimisticLosesNoPut with optimistic puts set
// or off.
func testPutsLoseNone(t *testing.T, optimistic bool) {
	// Open an s4db Volume with frees on that lets unheld puts in.
	ctx := t.Context()
	db, err := s4db.Open(filepath.Join(t.TempDir(), "puts.s4db"), s4db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	v, clk := openLivenessVolume(t, newOrderedSeekGuard(t, db), true)
	v.optimisticPuts = optimistic
	observePuts(v)

	// Store the leaves, then build each writer's parents over two of them.
	const writers, parents, leaves = 8, 12, 8
	tr := testTree{}
	var leafNames []string
	for i := range leaves {
		name := "leaf " + strconv.Itoa(i)
		tr.add(t, name)
		leafNames = append(leafNames, name)
	}
	if _, err := v.PutBlockBatch(ctx, tr.entries(leafNames...)); err != nil {
		t.Fatal(err)
	}
	var rooted, unrooted []string
	for w := range writers {
		for j := range parents {
			name := "parent " + strconv.Itoa(w) + "/" + strconv.Itoa(j)
			tr.add(t, name, leafNames[(w+j)%leaves], leafNames[(w+j+3)%leaves])
			if j%2 == 0 {
				rooted = append(rooted, name)
			} else {
				unrooted = append(unrooted, name)
			}
		}
	}

	// Put every writer's parents at once while the collector runs.
	collectCtx, stopCollect := context.WithCancel(ctx)
	collected := make(chan error, 1)
	go func() {
		for collectCtx.Err() == nil {
			if _, err := v.Collect(collectCtx); err != nil && collectCtx.Err() == nil {
				collected <- err
				return
			}
		}
		collected <- nil
	}()
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for w := range writers {
		wg.Go(func() {
			for j := range parents {
				name := "parent " + strconv.Itoa(w) + "/" + strconv.Itoa(j)
				if _, err := v.PutBlockBatch(ctx, tr.entries(name)); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	wg.Wait()
	stopCollect()
	if err := <-collected; err != nil {
		t.Fatal(err)
	}
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	// Root the even parents, then collect past the grace period.
	roots := make([]block.NamedRoot, len(rooted))
	for i, name := range rooted {
		roots[i] = block.NamedRoot{Name: name, Ref: tr[name].Ref}
	}
	if err := v.SetBucketRoots(ctx, "b", nil, roots); err != nil {
		t.Fatal(err)
	}
	clk.Add(block_gc.DefaultGrace + time.Second)
	collectAll(t, v)

	// Every rooted parent and leaf reads, no unrooted parent stays, and
	// the counts match.
	requireReads(t, v, tr, rooted...)
	requireReads(t, v, tr, leafNames...)
	requireStored(t, v, tr, false, unrooted...)
	requireListsStored(t, v, tr)
	requireAudit(t, v, 0)
}
