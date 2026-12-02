//go:build !tinygo

package block_store_s3

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile"
)

// liveSet is the set of blocks a test's collector tracks.
type liveSet struct {
	// data is the bytes of each tracked block by its ref string.
	data map[string]string
	// refs is each tracked block's ref by its ref string.
	refs map[string]*block.BlockRef
}

// newLiveSet builds an empty set.
func newLiveSet() *liveSet {
	return &liveSet{data: make(map[string]string), refs: make(map[string]*block.BlockRef)}
}

// put writes datas as one pack and tracks their blocks.
func (l *liveSet) put(ctx context.Context, t *testing.T, s *PackStore, datas ...string) []*block.BlockRef {
	t.Helper()
	refs := putDatas(ctx, t, s, datas...)
	for i, ref := range refs {
		l.data[ref.MarshalString()] = datas[i]
		l.refs[ref.MarshalString()] = ref
	}
	return refs
}

// free stops tracking refs.
func (l *liveSet) free(refs ...*block.BlockRef) {
	for _, ref := range refs {
		delete(l.data, ref.MarshalString())
		delete(l.refs, ref.MarshalString())
	}
}

// live reports whether each of refs is tracked, as the collector does.
func (l *liveSet) live(_ context.Context, refs []*block.BlockRef) ([]bool, error) {
	out := make([]bool, len(refs))
	for i, ref := range refs {
		_, out[i] = l.data[ref.MarshalString()]
	}
	return out, nil
}

// measured is a pack's live blocks and bytes as db/block/measure counts them.
type measured struct {
	live      uint32
	liveBytes uint64
}

// measure counts each pack's live blocks and bytes the way db/block/measure
// does: each tracked block belongs to the pack its h row's number names, and
// counts its encoded length.
func (l *liveSet) measure(t *testing.T, s *PackStore) map[string]measured {
	t.Helper()
	keys := slices.Sorted(maps.Keys(l.refs))
	refs := make([]*block.BlockRef, len(keys))
	for i, k := range keys {
		refs[i] = l.refs[k]
	}
	out := make(map[string]measured)
	seen := 0
	err := s.index.readRows(t.Context(), refs, func(i int, v hashValue) {
		id, ok := s.index.soleOwner(v.num)
		if !ok || !v.extent {
			t.Errorf("block %s: pack %d owned %v, extent %v", keys[i], v.num, ok, v.extent)
			return
		}
		seen++
		m := out[id]
		m.live++
		m.liveBytes += uint64(v.size)
		out[id] = m
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen != len(refs) {
		t.Fatalf("measured %d of %d tracked blocks", seen, len(refs))
	}
	return out
}

// liveRows reads every l/ row by pack id.
func liveRows(t *testing.T, s *PackStore) map[string]liveRow {
	t.Helper()
	ctx := t.Context()
	tx, err := s.index.store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	out := make(map[string]liveRow)
	prefix := []byte(indexLivePrefix)
	err = tx.ScanPrefix(ctx, prefix, func(key, value []byte) error {
		row, err := unmarshalLiveRow(value)
		if err != nil {
			return err
		}
		out[string(key[len(prefix):])] = row
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// checkRows fails unless every indexed pack has an l/ row that matches the
// measure, in blocks and bytes.
func checkRows(t *testing.T, s *PackStore, l *liveSet) {
	t.Helper()
	want := l.measure(t, s)
	rows := liveRows(t, s)
	s.index.mtx.RLock()
	ids := slices.Sorted(maps.Keys(s.index.rows))
	s.index.mtx.RUnlock()
	for _, id := range ids {
		row, ok := rows[id]
		if !ok {
			t.Errorf("pack %s has no live row", id)
			continue
		}
		if m := want[id]; row.live != m.live || row.liveBytes != m.liveBytes {
			t.Errorf("pack %s: index live %d (%d bytes), measure %d (%d bytes)", id, row.live, row.liveBytes, m.live, m.liveBytes)
		}
	}
}

// recountRound recounts every indexed pack once, and returns the cost of each.
func recountRound(t *testing.T, s *PackStore, l *liveSet) []recountResult {
	t.Helper()
	s.index.mtx.RLock()
	n := len(s.index.rows)
	s.index.mtx.RUnlock()
	out := make([]recountResult, 0, n)
	for range n {
		res, err := s.recountNext(t.Context(), l.live)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, res)
	}
	return out
}

// churnDatas returns n blocks of about size bytes, distinct under tag.
func churnDatas(tag string, n, size int) []string {
	out := make([]string, n)
	for i := range out {
		d := fmt.Sprintf("%s block %d ", tag, i)
		for len(d) < size {
			d += "x"
		}
		out[i] = d
	}
	return out
}

// dryRunStore opens a store in dry-run mode that may choose a pack of any age.
func dryRunStore(t *testing.T, kind string) (*PackStore, ObjectStore, kvtx.Store) {
	t.Helper()
	prev := GetReclaimMode()
	SetReclaimMode(ReclaimDryRun)
	t.Cleanup(func() { SetReclaimMode(prev) })
	_, client := newFakeBucket(t, nil)
	kv := newIndexKV(t, kind)
	s := openSweepStore(client, kv)
	s.cleaner.policy.minAge = 0
	return s, client, kv
}

// TestLivenessDryRunMatchesMeasure churns a store with frees, evictions and
// re-writes that move blocks between packs, and finds every pack's l/ row,
// and the dry run's chosen pack and its recheck, equal to the measure's
// per-pack count.
func TestLivenessDryRunMatchesMeasure(t *testing.T) {
	eachIndexVolume(t, func(t *testing.T, kind string) {
		ctx := t.Context()
		s, _, _ := dryRunStore(t, kind)
		defer s.Close()
		l := newLiveSet()

		// Write three packs of varied block sizes.
		a := l.put(ctx, t, s, churnDatas("a", 8, 40)...)
		b := l.put(ctx, t, s, churnDatas("b", 6, 300)...)
		c := l.put(ctx, t, s, churnDatas("c", 5, 1200)...)

		// Free blocks: the Volume reports them and the collector drops them.
		freed := []*block.BlockRef{a[0], a[1], a[2], a[3], a[4], b[0], c[1]}
		l.free(freed...)
		s.ObserveRemoved(freed)

		// Evict blocks the collector still tracks: no decrement.
		s.ObserveRemoved([]*block.BlockRef{a[5], b[1], c[2]})
		if err := s.drainRemoved(ctx, l.live); err != nil {
			t.Fatal(err)
		}

		// Write some of b's blocks again in a new pack: their h rows move.
		datas := churnDatas("b", 6, 300)
		l.put(ctx, t, s, datas[2], datas[3], "d fresh block")
		checkRows(t, s, l)

		// The dry run chooses a pack, and the index and the recheck agree
		// with the measure.
		choice, err := s.dryRun(ctx, l.live, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if choice == nil {
			t.Fatal("the dry run chose no pack")
		}
		m := l.measure(t, s)[choice.id]
		for name, row := range map[string]liveRow{"index": choice.index, "recheck": choice.recheck} {
			if row.live != m.live || row.liveBytes != m.liveBytes {
				t.Errorf("%s: pack %s live %d (%d bytes), measure %d (%d bytes)", name, choice.id, row.live, row.liveBytes, m.live, m.liveBytes)
			}
		}
	})
}

// TestLivenessRecountConverges frees blocks whose removals never reach the
// cleaner, as when the store stops between the Volume's commit and the
// index's, restarts the store, and finds every row correct after one recount
// round.
func TestLivenessRecountConverges(t *testing.T) {
	eachIndexVolume(t, func(t *testing.T, kind string) {
		ctx := t.Context()
		s, client, kv := dryRunStore(t, kind)
		l := newLiveSet()
		a := l.put(ctx, t, s, churnDatas("a", 6, 64)...)
		b := l.put(ctx, t, s, churnDatas("b", 4, 900)...)

		// The Volume commits the frees, and the store stops before the
		// cleaner applies them.
		l.free(a[0], a[3], b[2])
		s.ObserveRemoved([]*block.BlockRef{a[0], a[3], b[2]})
		s.Close()

		// After a restart a removal applies before anything loads the table,
		// and the rows still overstate their packs, until one round.
		s = openSweepStore(client, kv)
		defer s.Close()
		l.free(a[1])
		s.ObserveRemoved([]*block.BlockRef{a[1]})
		if err := s.drainRemoved(ctx, l.live); err != nil {
			t.Fatal(err)
		}
		if row := liveRows(t, s)[packOf(t, s, a[2])]; row.live != 5 {
			t.Fatalf("live %d before the recount, want the stale 6 less 1", row.live)
		}
		for _, res := range recountRound(t, s, l) {
			t.Logf("recount pack %s: %d keys, %d tail bytes, %d live calls, %v", res.id, res.cost.keys, res.cost.tailBytes, res.cost.liveCalls, res.cost.took)
		}
		checkRows(t, s, l)
	})
}

// TestLivenessSeedByRecount opens a store written before the liveness index,
// with moved and freed blocks and no l/ rows, and finds every pack seeded with
// its correct row by one recount round.
func TestLivenessSeedByRecount(t *testing.T) {
	eachIndexVolume(t, func(t *testing.T, kind string) {
		ctx := t.Context()
		s, client, kv := dryRunStore(t, kind)
		l := newLiveSet()
		a := l.put(ctx, t, s, churnDatas("a", 5, 128)...)
		l.put(ctx, t, s, churnDatas("b", 7, 700)...)
		datas := churnDatas("a", 5, 128)
		l.put(ctx, t, s, datas[1], datas[2], "c fresh block")
		l.free(a[4])
		s.Close()

		// Drop the liveness index, as a store from an older build lacks it.
		err := kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
			return kv.NewTransaction(ctx, true)
		}, func(ctx context.Context, tx kvtx.Tx) error {
			var keys [][]byte
			err := tx.ScanPrefixKeys(ctx, []byte(indexLivePrefix), func(key []byte) error {
				keys = append(keys, slices.Clone(key))
				return nil
			})
			if err != nil {
				return err
			}
			keys = append(keys, []byte(indexRecountKey))
			for _, key := range keys {
				if err := tx.Delete(ctx, key); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		s = openSweepStore(client, kv)
		defer s.Close()
		if err := s.loadEntries(ctx); err != nil {
			t.Fatal(err)
		}
		if n := len(liveRows(t, s)); n != 0 {
			t.Fatalf("%d live rows before the recount, want none", n)
		}
		results := recountRound(t, s, l)
		for _, res := range results {
			if !res.seeded {
				t.Errorf("pack %s was not seeded by its recount", res.id)
			}
		}
		checkRows(t, s, l)
	})
}

// TestLivenessRecheckKeepsCopyOfRemovedRow removes a pack while x's h row still
// names it, so x reads only from another pack, and finds the recheck of that
// pack counting x live.
func TestLivenessRecheckKeepsCopyOfRemovedRow(t *testing.T) {
	eachIndexVolume(t, func(t *testing.T, kind string) {
		ctx := t.Context()
		s, client, _ := dryRunStore(t, kind)
		defer s.Close()
		l := newLiveSet()

		// Write x into P, then into Q, which its row names.
		p := l.put(ctx, t, s, "x shared block", "p own block")
		q := l.put(ctx, t, s, "x shared block", "q own block")
		packP, packQ := packOf(t, s, p[1]), packOf(t, s, q[1])
		if packOf(t, s, p[0]) != packQ {
			t.Fatal("x's row does not name Q")
		}

		// Remove Q with a holder snapshot that misses P, so x's row keeps Q's
		// removed number.
		if err := s.Quarantine(ctx, []string{packQ}); err != nil {
			t.Fatal(err)
		}
		if err := s.BeginTrash(ctx, []string{packQ}); err != nil {
			t.Fatal(err)
		}
		trashMove(ctx, t, client, "p/", packQ)
		keys := []KeyHolders{{Key: hashKey(p[0])}, {Key: hashKey(q[1])}}
		if err := s.Remove(ctx, []string{packQ}, keys); err != nil {
			t.Fatal(err)
		}
		l.free(q[1])

		// x is tracked and still reads, from P.
		data, ok, err := s.GetBlock(ctx, p[0])
		if err != nil || !ok || string(data) != "x shared block" {
			t.Fatalf("read x = %q, %v, %v", data, ok, err)
		}

		// The recheck of P counts x live.
		res, err := s.recountPack(ctx, packP, 1, recountRecheck, l.live)
		if err != nil {
			t.Fatal(err)
		}
		if res.row.live != 2 {
			t.Errorf("recheck of P: live %d of %d, want 2 (P holds x's only copy)", res.row.live, res.row.blocks)
		}
	})
}

// TestLivenessRecountSkipsBadPack corrupts the first pack in id order and finds
// the recount recording it and moving on to the next pack, and the dry run
// choosing the good pack instead of failing on the bad one.
func TestLivenessRecountSkipsBadPack(t *testing.T) {
	ctx := t.Context()
	s, client, _ := dryRunStore(t, "memory")
	defer s.Close()
	l := newLiveSet()
	a := l.put(ctx, t, s, "a0", "a1")
	b := l.put(ctx, t, s, "b0", "b1")
	packA, packB := packOf(t, s, a[0]), packOf(t, s, b[0])
	bad, good := packA, packB
	if packB < packA {
		bad, good = packB, packA
	}

	// Overwrite the bad pack with bytes of the same length.
	rc, err := client.GetObject(ctx, "bucket", "p/"+packDir+bad)
	if err != nil {
		t.Fatal(err)
	}
	var buf [1 << 16]byte
	n, _ := rc.Read(buf[:])
	rc.Close()
	junk := bytes.Repeat([]byte{0xff}, n)
	if err := client.PutObject(ctx, "bucket", "p/"+packDir+bad, junk, ""); err != nil {
		t.Fatal(err)
	}

	// Each step moves on: the bad pack is recorded, the good one counted.
	for i := range 4 {
		res, err := s.recountNext(ctx, l.live)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if (res.id == bad) != (res.fault != nil) {
			t.Fatalf("step %d: pack %s fault %v", i, res.id, res.fault)
		}
	}
	if _, cursor, _ := s.index.readRecount(ctx); cursor != good {
		t.Errorf("cursor %q after 4 steps, want the good pack %s", cursor, good)
	}
	if !s.cleaner.faulted(bad) || s.cleaner.faulted(good) {
		t.Errorf("faulted: bad %v, good %v", s.cleaner.faulted(bad), s.cleaner.faulted(good))
	}

	// With both packs dead, the dry run chooses the good one.
	l.free(a...)
	l.free(b...)
	if err := s.index.decrementDead(ctx, append(slices.Clone(a), b...), l.live); err != nil {
		t.Fatal(err)
	}
	choice, err := s.dryRun(ctx, l.live, time.Now())
	if err != nil || choice == nil || choice.id != good {
		t.Fatalf("dry run chose %+v, %v; want the good pack %s", choice, err, good)
	}
}

// TestLivenessSliceReadsOutsideWrite moves every key of a pack to a new one and
// finds the move decremented without an h row read inside the write
// transaction, which a Volume commit on the same store would wait behind.
func TestLivenessSliceReadsOutsideWrite(t *testing.T) {
	ctx := t.Context()
	kv := &heldStore{Store: newIndexKV(t, "memory")}
	x := newPackIndex(kv, false)
	keys := make([][]byte, 16)
	for i := range keys {
		keys[i] = fmt.Appendf(nil, "key-%08d-padding-to-a-digest-length", i)
	}
	for _, id := range []string{"pack-a", "pack-b"} {
		e := &packfile.PackfileEntry{Id: id, SizeBytes: 1 << 20, BlockCount: uint64(len(keys))}
		if err := x.addWritten(ctx, e, keys, nil); err != nil {
			t.Fatal(err)
		}
	}
	if kv.hReads != 0 {
		t.Errorf("%d h row reads inside write transactions, want none", kv.hReads)
	}
	tx, err := kv.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	row, ok, err := readLiveRow(ctx, tx, "pack-a")
	if err != nil || !ok || row.live != 0 || row.blocks != uint32(len(keys)) {
		t.Errorf("pack-a row %+v (%v, %v), want every block moved out", row, ok, err)
	}
}

// TestLivenessRecheckReusesTail runs the dry run twice on an unchanged choice
// and finds the second recheck reading no tail bytes from the bucket.
func TestLivenessRecheckReusesTail(t *testing.T) {
	ctx := t.Context()
	s, _, _ := dryRunStore(t, "memory")
	defer s.Close()
	l := newLiveSet()
	a := l.put(ctx, t, s, "a0", "a1", "a2")
	l.free(a[0], a[1])
	if err := s.index.decrementDead(ctx, a, l.live); err != nil {
		t.Fatal(err)
	}
	var read []uint64
	for range 2 {
		choice, err := s.dryRun(ctx, l.live, time.Now())
		if err != nil || choice == nil {
			t.Fatalf("dry run chose %+v, %v", choice, err)
		}
		if choice.recheck.live != 1 {
			t.Fatalf("recheck live %d, want 1", choice.recheck.live)
		}
		read = append(read, choice.cost.tailBytes)
	}
	if read[0] == 0 || read[1] != 0 {
		t.Errorf("recheck tail bytes read %v, want some then none", read)
	}
}

// BenchmarkRecountPack recounts one full pack of packMaxBlocks 1 KiB blocks,
// every block live, for each index volume that backs a production store.
func BenchmarkRecountPack(b *testing.B) {
	for _, kind := range []string{"sqlite", "bolt", "s4db"} {
		b.Run(kind, func(b *testing.B) {
			ctx := b.Context()
			_, client := newFakeBucket(b, nil)
			s := openSweepStore(client, newIndexKV(b, kind))
			defer s.Close()
			l := newLiveSet()
			batch := make([]*block.PutBatchEntry, packMaxBlocks)
			for i := range batch {
				d := fmt.Sprintf("bench block %d %01024d", i, i)
				ref, err := block.BuildBlockRef([]byte(d), nil)
				if err != nil {
					b.Fatal(err)
				}
				batch[i] = &block.PutBatchEntry{Ref: ref, Data: []byte(d), RefsKnown: true}
				l.data[ref.MarshalString()] = d
				l.refs[ref.MarshalString()] = ref
			}
			if _, err := s.PutBlockBatch(ctx, batch); err != nil {
				b.Fatal(err)
			}
			id, _ := s.index.nextIndexed("")
			var res recountResult
			for b.Loop() {
				var err error
				res, err = s.recountPack(ctx, id, 1, recountStep, l.live)
				if err != nil {
					b.Fatal(err)
				}
			}
			if res.row.live != packMaxBlocks {
				b.Fatalf("counted %d live of %d", res.row.live, packMaxBlocks)
			}
			b.ReportMetric(float64(res.cost.tailBytes), "tail-bytes/op")
			b.ReportMetric(float64(res.cost.liveCalls), "live-calls/op")
		})
	}
}

// heldStore is a store that totals the time its write transactions are open,
// from NewTransaction to Commit or Discard, and counts the h rows they read.
type heldStore struct {
	kvtx.Store
	// held totals the write transactions' open time.
	held time.Duration
	// hReads counts the h row reads inside write transactions.
	hReads int
}

// NewTransaction opens a transaction, timing it when it writes.
func (s *heldStore) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	tx, err := s.Store.NewTransaction(ctx, write)
	if err != nil || !write {
		return tx, err
	}
	return &heldTx{Tx: tx, s: s, start: time.Now()}, nil
}

// heldTx is a write transaction of a heldStore.
type heldTx struct {
	kvtx.Tx
	// s is the store that totals the transaction.
	s *heldStore
	// start is when the transaction opened, zero once it ended.
	start time.Time
}

// Get counts an h row read.
func (t *heldTx) Get(ctx context.Context, key []byte) ([]byte, bool, error) {
	if bytes.HasPrefix(key, []byte(indexHashPrefix)) {
		t.s.hReads++
	}
	return t.Tx.Get(ctx, key)
}

// end adds the transaction's open time once.
func (t *heldTx) end() {
	if !t.start.IsZero() {
		t.s.held += time.Since(t.start)
		t.start = time.Time{}
	}
}

// Commit commits and ends the transaction.
func (t *heldTx) Commit(ctx context.Context) error {
	err := t.Tx.Commit(ctx)
	t.end()
	return err
}

// Discard discards and ends the transaction.
func (t *heldTx) Discard() {
	t.Tx.Discard()
	t.end()
}

// BenchmarkAddWrittenSlice indexes one indexBatchKeys pack, of fresh keys or of
// keys whose rows name an earlier pack (every row moves), and reports the time
// its write transactions hold the store's writer, which a Volume commit on the
// same store waits behind.
func BenchmarkAddWrittenSlice(b *testing.B) {
	for _, kind := range []string{"sqlite", "bolt", "s4db"} {
		for _, moved := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/moved=%v", kind, moved), func(b *testing.B) {
				ctx := b.Context()
				kv := &heldStore{Store: newIndexKV(b, kind)}
				x := newPackIndex(kv, false)
				keys := make([][]byte, indexBatchKeys)
				for i := range keys {
					keys[i] = fmt.Appendf(nil, "key-%08d-padding-to-a-digest-length", i)
				}
				n := 0
				write := func() {
					n++
					e := &packfile.PackfileEntry{Id: fmt.Sprintf("pack-%06d", n), SizeBytes: 1 << 20, BlockCount: uint64(len(keys))}
					if err := x.addWritten(ctx, e, keys, nil); err != nil {
						b.Fatal(err)
					}
				}
				if moved {
					write()
				}
				kv.held = 0
				b.ResetTimer()
				for range b.N {
					if !moved {
						b.StopTimer()
						for i := range keys {
							keys[i] = fmt.Appendf(nil, "key-%d-%08d-padding-to-a-digest", n, i)
						}
						b.StartTimer()
					}
					write()
				}
				b.ReportMetric(float64(kv.held.Nanoseconds())/float64(b.N), "write-held-ns/op")
			})
		}
	}
}
