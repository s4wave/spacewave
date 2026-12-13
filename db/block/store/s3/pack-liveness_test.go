//go:build !tinygo

package block_store_s3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/sirupsen/logrus"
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

// continuousStore opens a PackStore configured for fast deterministic
// continuous cleaning tests.
func continuousStore(t *testing.T, client ObjectStore, kv kvtx.Store) *PackStore {
	t.Helper()
	s := openSweepStore(client, kv)
	s.cleaner.policy.minAge = 0
	s.cleaner.retireDwell = 0
	s.cleaner.purgeRetention = 0
	s.cleaner.minReqInterval = 0
	return s
}

// assertAllLiveReadable verifies every tracked block in l is readable from s
// and matches its expected bytes.
func assertAllLiveReadable(t *testing.T, s *PackStore, l *liveSet) {
	t.Helper()
	ctx := t.Context()
	for k, ref := range l.refs {
		sb, err := s.GetStoredBlock(ctx, ref)
		if err != nil {
			t.Fatalf("read tracked block %s: %v", k, err)
		}
		if sb == nil || string(sb.Data) != l.data[k] {
			t.Fatalf("tracked block %s data mismatch: got %v", k, sb)
		}
	}
}

// TestContinuousCleanerAdversarial exercises the full continuous victim
// lifecycle: retiring hides packs from LocateBlocks and ConfirmDurable while
// keeping reads working, re-puts during retire dwell, dropped decrements,
// coalesced graph-ordered output packs, fully dead packs purged without
// copying, and crash/restart recovery at retiring, quarantined, and trashing
// states.
func TestContinuousCleanerAdversarial(t *testing.T) {
	ctx := t.Context()
	prev := SwapReclaimMode(ReclaimContinuous)
	t.Cleanup(func() { SetReclaimMode(prev) })

	_, client := newFakeBucket(t, nil)
	kv := newIndexKV(t, "sqlite")
	s := continuousStore(t, client, kv)
	defer s.Close()
	s.cleaner.retireDwell = time.Hour
	s.cleaner.purgeRetention = time.Hour

	// Populate three packs: packA (40% live -> sparse range copy), packB
	// (0% live -> delete without copy), packC (70% live -> whole-pack copy
	// once 30% dies).
	l := newLiveSet()
	a := l.put(ctx, t, s, churnDatas("a", 10, 200)...)
	b := l.put(ctx, t, s, churnDatas("b", 8, 200)...)
	c := l.put(ctx, t, s, churnDatas("c", 10, 200)...)

	packs, err := s.Packs(ctx)
	if err != nil || len(packs) != 3 {
		t.Fatalf("expected 3 packs, got %d, err=%v", len(packs), err)
	}
	// Pack ids are random, so name each pack by a block it holds.
	packA, packB, packC := packOf(t, s, a[0]), packOf(t, s, b[0]), packOf(t, s, c[0])

	// Free 60% of packA, 100% of packB, and 30% of packC. Drop decrements for
	// packC deliberately to verify recount + recheck never rely on l/ rows.
	l.free(a[:6]...)
	l.free(b...)
	l.free(c[:3]...)
	s.ObserveRemoved(a[:6])
	s.ObserveRemoved(b)
	if err := s.drainRemoved(ctx, l.live); err != nil {
		t.Fatal(err)
	}
	recountRound(t, s, l)

	// Step 1: retire eligible victims.
	t0 := time.Now()
	if err := s.continuousStep(ctx, l.live, t0); err != nil {
		t.Fatal(err)
	}

	// Verify retiring packs are skipped by LocateBlocks and ConfirmDurable
	// while normal GetStoredBlock still reads them without lifting.
	if st := heldStateOf(t, s, packA); st != PackRetiring {
		t.Fatalf("packA state = %v, want retiring", st)
	}
	loc, err := s.LocateBlocks(ctx, []*block.BlockRef{a[7]})
	if err != nil || loc[0] {
		t.Fatalf("LocateBlocks on retiring packA = %v, %v; want false", loc, err)
	}
	conf, err := s.ConfirmDurable(ctx, []*block.BlockRef{a[7]})
	if err != nil || conf[0] {
		t.Fatalf("ConfirmDurable on retiring packA = %v, %v; want false", conf, err)
	}
	assertAllLiveReadable(t, s, l)
	if st := heldStateOf(t, s, packA); st != PackRetiring {
		t.Fatalf("normal read lifted retiring packA: state = %v", st)
	}

	// Re-put a[7] during retire dwell into a new registered pack, and free a[8].
	l.put(ctx, t, s, l.data[a[7].MarshalString()])
	l.free(a[8])

	// Simulate crash/restart while packs are in PackRetiring.
	s.Close()
	s = continuousStore(t, client, kv)
	defer s.Close()
	s.cleaner.retireDwell = time.Hour
	s.cleaner.purgeRetention = time.Hour
	if err := s.loadEntries(ctx); err != nil {
		t.Fatal(err)
	}
	if st := heldStateOf(t, s, packA); st != PackRetiring {
		t.Fatalf("restarted packA state = %v, want retiring", st)
	}

	// Step 2: before dwell elapses, packs stay retiring.
	if err := s.continuousStep(ctx, l.live, t0.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if st := heldStateOf(t, s, packA); st != PackRetiring {
		t.Fatalf("packA left retiring before dwell: %v", st)
	}

	// Step 3: after dwell elapses, recheck + coalesced PackGraph copy + quarantine.
	t1 := t0.Add(2 * time.Hour)
	if err := s.continuousStep(ctx, l.live, t1); err != nil {
		t.Fatal(err)
	}
	for _, pid := range []string{packA, packB, packC} {
		if st := heldStateOf(t, s, pid); st != PackQuarantined {
			t.Fatalf("pack %s state = %v, want quarantined", pid, st)
		}
	}
	assertAllLiveReadable(t, s, l)

	// Verify none of the quarantined packs were lifted by reading all live blocks.
	for _, pid := range []string{packA, packB, packC} {
		if st := heldStateOf(t, s, pid); st != PackQuarantined {
			t.Fatalf("pack %s lifted unexpectedly after copy: %v", pid, st)
		}
	}

	// Simulate crash/restart while packs are in PackQuarantined, and also
	// simulate a crash mid-purge by putting packB in PackTrashing.
	s.Close()
	s = continuousStore(t, client, kv)
	defer s.Close()
	s.cleaner.retireDwell = time.Hour
	s.cleaner.purgeRetention = time.Hour
	if err := s.loadEntries(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginTrash(ctx, []string{packB}); err != nil {
		t.Fatal(err)
	}

	// Step 4: after retention elapses, purge all quarantined + interrupted trashing packs.
	t2 := t1.Add(2 * time.Hour)
	if err := s.continuousStep(ctx, l.live, t2); err != nil {
		t.Fatal(err)
	}
	for _, pid := range []string{packA, packB, packC} {
		if _, known := s.index.heldState(pid); known {
			t.Fatalf("pack %s still in index after purge", pid)
		}
		if _, err := client.GetObjectRange(ctx, s.bucket, PackObjectKey(s.prefix, pid), 0, 1); !errors.Is(err, ErrNotFound) {
			t.Fatalf("pack %s object still in bucket after purge: err=%v", pid, err)
		}
	}
	assertAllLiveReadable(t, s, l)
}

// TestContinuousCleanerZeroLiveNoCopy verifies a fully dead pack is
// quarantined and purged with zero copy bytes read and no output pack written.
func TestContinuousCleanerZeroLiveNoCopy(t *testing.T) {
	ctx := t.Context()
	prev := SwapReclaimMode(ReclaimContinuous)
	t.Cleanup(func() { SetReclaimMode(prev) })

	_, client := newFakeBucket(t, nil)
	kv := newIndexKV(t, "sqlite")
	s := continuousStore(t, client, kv)
	defer s.Close()
	l := newLiveSet()
	dead := l.put(ctx, t, s, churnDatas("dead", 6, 200)...)
	l.free(dead...)
	s.ObserveRemoved(dead)
	if err := s.drainRemoved(ctx, l.live); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	// Retire, then recheck/quarantine, then purge.
	for range 3 {
		if err := s.continuousStep(ctx, l.live, now); err != nil {
			t.Fatal(err)
		}
	}
	if copied := s.cleaner.totalCopiedBytes(); copied != 0 {
		t.Fatalf("fully dead pack copied %d bytes, want 0", copied)
	}
	packs, err := s.Packs(ctx)
	if err != nil || len(packs) != 0 {
		t.Fatalf("expected 0 packs after purging fully dead pack, got %d, err=%v", len(packs), err)
	}
}

// TestContinuousCleanerFallbackSwitchesOff verifies that a fallback read on a
// quarantined pack during ReclaimContinuous lifts the pack and turns
// continuous reclaim off.
func TestContinuousCleanerFallbackSwitchesOff(t *testing.T) {
	ctx := t.Context()
	prev := SwapReclaimMode(ReclaimContinuous)
	t.Cleanup(func() { SetReclaimMode(prev) })

	_, client := newFakeBucket(t, nil)
	kv := newIndexKV(t, "sqlite")
	s := continuousStore(t, client, kv)
	defer s.Close()
	l := newLiveSet()
	refs := l.put(ctx, t, s, churnDatas("fb", 4, 128)...)
	packs, err := s.Packs(ctx)
	if err != nil || len(packs) != 1 {
		t.Fatalf("expected 1 pack, got %d, err=%v", len(packs), err)
	}
	pid := packs[0].GetId()
	if err := s.Quarantine(ctx, []string{pid}); err != nil {
		t.Fatal(err)
	}

	// Reading the block triggers fallback lift and switches mode to ReclaimOff.
	sb, err := s.GetStoredBlock(ctx, refs[0])
	if err != nil || sb == nil {
		t.Fatalf("fallback read failed: %v", err)
	}
	if st := heldStateOf(t, s, pid); st != PackRegistered {
		t.Fatalf("pack state after fallback = %v, want registered", st)
	}
	if mode := GetReclaimMode(); mode != ReclaimOff {
		t.Fatalf("reclaim mode after fallback = %v, want off", mode)
	}
}

// TestContinuousCleanerModeOffLiftsQuarantined verifies that switching from
// ReclaimContinuous back to ReclaimOff lifts every quarantined pack.
func TestContinuousCleanerModeOffLiftsQuarantined(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	prev := SwapReclaimMode(ReclaimContinuous)
	t.Cleanup(func() { SetReclaimMode(prev) })

	_, client := newFakeBucket(t, nil)
	kv := newIndexKV(t, "sqlite")
	s := continuousStore(t, client, kv)
	defer s.Close()
	s.cleaner.every = time.Hour
	l := newLiveSet()
	l.put(ctx, t, s, churnDatas("m1", 4, 128)...)
	l.put(ctx, t, s, churnDatas("m2", 4, 128)...)
	packs, err := s.Packs(ctx)
	if err != nil || len(packs) != 2 {
		t.Fatalf("expected 2 packs, got %d, err=%v", len(packs), err)
	}
	p1, p2 := packs[0].GetId(), packs[1].GetId()
	if err := s.Quarantine(ctx, []string{p1, p2}); err != nil {
		t.Fatal(err)
	}

	// Start RunCleaner, then switch mode to ReclaimOff.
	done := make(chan error, 1)
	go func() {
		done <- s.RunCleaner(ctx, l.live)
	}()
	time.Sleep(15 * time.Millisecond)
	SetReclaimMode(ReclaimOff)

	// Wait briefly for RunCleaner to lift both quarantined packs.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if heldStateOf(t, s, p1) == PackRegistered && heldStateOf(t, s, p2) == PackRegistered {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if heldStateOf(t, s, p1) != PackRegistered || heldStateOf(t, s, p2) != PackRegistered {
		t.Fatalf("mode off did not lift quarantined packs: p1=%v p2=%v", heldStateOf(t, s, p1), heldStateOf(t, s, p2))
	}
	cancel()
	<-done
}

// TestContinuousCleanerBudgetAndBackoff verifies daily copy budget enforcement
// and exponential SlowDown backoff.
func TestContinuousCleanerBudgetAndBackoff(t *testing.T) {
	c := newPackCleaner()
	c.dailyCopyBudget = 1000
	now := time.Now().UTC()

	// Budget decrements and resets on the next UTC day.
	if rem := c.budgetRemaining(now); rem != 1000 {
		t.Fatalf("initial budget = %d, want 1000", rem)
	}
	c.chargeCopyBytes(now, 1000)
	if rem := c.budgetRemaining(now); rem != 0 {
		t.Fatalf("exhausted budget = %d, want 0", rem)
	}
	if rem := c.budgetRemaining(now.Add(24 * time.Hour)); rem != 1000 {
		t.Fatalf("next-day budget = %d, want 1000", rem)
	}

	// SlowDown doubles backoff and clean request resets it.
	c.noteRequestResult(&StatusError{StatusCode: 503, Code: "SlowDown"})
	if c.reqBackoff < 2*time.Second {
		t.Fatalf("backoff after 503 = %v, want >= 2s", c.reqBackoff)
	}
	first := c.reqBackoff
	c.noteRequestResult(&StatusError{StatusCode: 503, Code: "SlowDown"})
	if c.reqBackoff <= first {
		t.Fatalf("second 503 did not increase backoff: %v <= %v", c.reqBackoff, first)
	}
	c.noteRequestResult(nil)
	if c.reqBackoff != 0 {
		t.Fatalf("clean request did not reset backoff: %v", c.reqBackoff)
	}
}

// TestContinuousCleanerCostBenefitVsLeastAlive compares bytes copied by the
// cost-benefit selector against least-alive on a skewed hot/cold workload.
func TestContinuousCleanerCostBenefitVsLeastAlive(t *testing.T) {
	run := func(leastAlive bool) uint64 {
		ctx := t.Context()
		prev := SwapReclaimMode(ReclaimContinuous)
		defer SetReclaimMode(prev)

		_, client := newFakeBucket(t, nil)
		kv := newIndexKV(t, "sqlite")
		s := continuousStore(t, client, kv)
		defer s.Close()
		s.cleaner.policy.leastAlive = leastAlive
		s.cleaner.outputTargetBytes = 2048 // clean one victim at a time

		l := newLiveSet()
		now := time.Now()
		// Create 1 cold stable pack (50% dead, died 10 days ago) and 3 hot
		// churning packs (55% dead, died 1 second ago).
		cold := l.put(ctx, t, s, churnDatas("cold", 10, 400)...)
		hot1 := l.put(ctx, t, s, churnDatas("hot1", 10, 400)...)
		hot2 := l.put(ctx, t, s, churnDatas("hot2", 10, 400)...)
		l.free(cold[:5]...)
		l.free(hot1[:6]...)
		l.free(hot2[:6]...)
		s.ObserveRemoved(cold[:5])
		s.ObserveRemoved(hot1[:6])
		s.ObserveRemoved(hot2[:6])
		if err := s.drainRemoved(ctx, l.live); err != nil {
			t.Fatal(err)
		}

		// Age the cold pack's died timestamp to 10 days ago.
		// Pack ids are random, so find the cold pack by a block it holds.
		coldID := packOf(t, s, cold[5])
		err := kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
			return s.index.store.NewTransaction(ctx, true)
		}, func(ctx context.Context, tx kvtx.Tx) error {
			row, ok, err := readLiveRow(ctx, tx, coldID)
			if err != nil || !ok {
				return err
			}
			row.died = now.Add(-10 * 24 * time.Hour).Unix()
			row.born = row.died
			return tx.Set(ctx, []byte(indexLivePrefix+coldID), row.marshal())
		})
		if err != nil {
			t.Fatal(err)
		}

		// Run one selection + copy cycle; then free the rest of hot1/hot2 (simulating churn).
		if err := s.continuousStep(ctx, l.live, now); err != nil {
			t.Fatal(err)
		}
		if err := s.continuousStep(ctx, l.live, now); err != nil {
			t.Fatal(err)
		}
		// Remaining hot blocks die shortly after.
		l.free(hot1[6:]...)
		l.free(hot2[6:]...)
		s.ObserveRemoved(hot1[6:])
		s.ObserveRemoved(hot2[6:])
		if err := s.drainRemoved(ctx, l.live); err != nil {
			t.Fatal(err)
		}
		// Finish cleaning the remaining packs.
		for range 8 {
			if err := s.continuousStep(ctx, l.live, now); err != nil {
				t.Fatal(err)
			}
		}
		assertAllLiveReadable(t, s, l)
		return s.cleaner.totalCopiedBytes()
	}

	cbBytes := run(false)
	laBytes := run(true)
	t.Logf("skewed churn copied bytes: cost-benefit=%d, least-alive=%d", cbBytes, laBytes)
	if cbBytes > laBytes {
		t.Fatalf("cost-benefit copied more than least-alive on skewed churn: %d > %d", cbBytes, laBytes)
	}
}

// TestRootLocalityRegroupsScatteredStructure verifies that delta packs seed
// spread on upload, recount preserves spread, and enabling SetRootLocality
// regroups a multi-commit tree's structure blocks (without leaves) into a
// single graph-ordered pack so a fresh store reads the structure in one range
// GET.
func TestRootLocalityRegroupsScatteredStructure(t *testing.T) {
	ctx := t.Context()
	if GetRootLocality() {
		t.Fatal("root locality selector must be off by default")
	}
	prevMode := SwapReclaimMode(ReclaimContinuous)
	t.Cleanup(func() {
		SetReclaimMode(prevMode)
		SetRootLocality(false)
	})
	prevGraph := packGraphOrder.Load()
	SetPackGraphOrder(true)
	t.Cleanup(func() { SetPackGraphOrder(prevGraph) })

	fb, client := newFakeBucket(t, nil)
	kv := newIndexKV(t, "sqlite")
	s := continuousStore(t, client, kv)
	defer s.Close()

	// Track blocks and child lists as a Volume would.
	l := newLiveSet()
	childLists := make(map[string][]*block.BlockRef)
	putWithRefs := func(data string, refs []*block.BlockRef) *block.BlockRef {
		ref, err := block.BuildBlockRef([]byte(data), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutBlockBatch(ctx, []*block.PutBatchEntry{{
			Ref:       ref,
			Data:      []byte(data),
			Refs:      refs,
			RefsKnown: true,
		}}); err != nil {
			t.Fatal(err)
		}
		k := ref.MarshalString()
		l.data[k] = data
		l.refs[k] = ref
		childLists[k] = refs
		return ref
	}
	s.SetChildListFunc(func(_ context.Context, ref *block.BlockRef) ([]*block.BlockRef, block.RefsSource, error) {
		kids, ok := childLists[ref.MarshalString()]
		if !ok {
			return nil, block.RefsUnknown, nil
		}
		return kids, block.RefsAsserted, nil
	})

	// Write 3 subtrees in 3 separate commits (3 packs), then a new root in a 4th pack.
	leaf1 := putWithRefs("leaf-1-payload-padding", nil)
	mid1 := putWithRefs("mid-1-structure-node", []*block.BlockRef{leaf1})
	leaf2 := putWithRefs("leaf-2-payload-padding", nil)
	mid2 := putWithRefs("mid-2-structure-node", []*block.BlockRef{leaf2})
	leaf3 := putWithRefs("leaf-3-payload-padding", nil)
	mid3 := putWithRefs("mid-3-structure-node", []*block.BlockRef{leaf3})
	root := putWithRefs("root-structure-node", []*block.BlockRef{mid1, mid2, mid3})

	// Verify the root's delta pack seeded spread == 3 on upload.
	var rootPackID string
	if err := s.index.readRows(ctx, []*block.BlockRef{root}, func(_ int, v hashValue) {
		rootPackID, _ = s.index.soleOwner(v.num)
	}); err != nil {
		t.Fatal(err)
	}
	rows := liveRows(t, s)
	if rows[rootPackID].spread != 3 {
		t.Fatalf("delta pack %s seeded spread = %d, want 3", rootPackID, rows[rootPackID].spread)
	}

	// Verify recount preserves spread == 3.
	recountRound(t, s, l)
	rows = liveRows(t, s)
	if rows[rootPackID].spread != 3 {
		t.Fatalf("delta pack %s recounted spread = %d, want 3", rootPackID, rows[rootPackID].spread)
	}

	// Enable root locality and run one continuous step.
	SetRootLocality(true)
	if err := s.continuousStep(ctx, l.live, time.Now()); err != nil {
		t.Fatal(err)
	}

	// All 4 structure blocks (root, mid1, mid2, mid3) must now live in ONE pack.
	structRefs := []*block.BlockRef{root, mid1, mid2, mid3}
	structPacks := make(map[uint32]struct{})
	if err := s.index.readRows(ctx, structRefs, func(_ int, v hashValue) {
		structPacks[v.num] = struct{}{}
	}); err != nil {
		t.Fatal(err)
	}
	if len(structPacks) != 1 {
		t.Fatalf("structure blocks span %d packs after regroup, want 1", len(structPacks))
	}

	// Leaves must NOT have been copied into the regrouped structure pack.
	var regroupPackNum uint32
	for p := range structPacks {
		regroupPackNum = p
	}
	if err := s.index.readRows(ctx, []*block.BlockRef{leaf1, leaf2, leaf3}, func(i int, v hashValue) {
		if v.num == regroupPackNum {
			t.Fatalf("leaf %d was unexpectedly copied into regrouped structure pack", i)
		}
	}); err != nil {
		t.Fatal(err)
	}

	// On a fresh restored PackStore, walking the tree's structure via
	// block.WalkGraph must take 1 bucket GET because writer.PackGraph laid out
	// the structure contiguously with reach.
	s.Close()
	restored := continuousStore(t, client, kv)
	defer restored.Close()
	if err := restored.Preload(ctx); err != nil {
		t.Fatal(err)
	}
	var gets atomic.Int64
	fb.before = func(r *http.Request) {
		if r.Method == http.MethodGet {
			gets.Add(1)
		}
	}
	visited := 0
	err := block.WalkGraph(ctx, restored, []*block.BlockRef{root}, 16, func(ref *block.BlockRef, sb *block.StoredBlock) error {
		if sb == nil || string(sb.Data) != l.data[ref.MarshalString()] {
			t.Fatalf("restored walk read of %s failed: sb=%v", ref.MarshalString(), sb)
		}
		visited++
		if bytes.HasPrefix(sb.Data, []byte("mid-")) {
			return block.ErrSkipRefs
		}
		return nil
	})
	if err != nil || visited != 4 {
		t.Fatalf("restored structure walk visited=%d/4 err=%v", visited, err)
	}
	if got := gets.Load(); got != 1 {
		t.Fatalf("restored structure walk took %d GETs, want 1", got)
	}
}

// TestContinuousCleanerEvictionSafety verifies Phase 5: ConfirmsDurable holds
// without KeepPacks in ReclaimContinuous mode, ConfirmDurable is false for
// retiring and quarantined packs, and evicting confirmed-durable local copies
// during continuous retire/copy/quarantine/purge cycles never loses a block.
func TestContinuousCleanerEvictionSafety(t *testing.T) {
	ctx := t.Context()
	prev := SwapReclaimMode(ReclaimOff)
	t.Cleanup(func() { SetReclaimMode(prev) })

	_, client := newFakeBucket(t, nil)
	kv := newIndexKV(t, "sqlite")
	s := NewPackStore(logrus.NewEntry(logrus.New()), client, "bucket", "p/", &PackStoreOptions{
		KeepPacks:  false,
		Index:      kv,
		SoleWriter: true,
	})
	defer s.Close()
	s.cleaner.policy.minAge = 0
	s.cleaner.retireDwell = time.Hour
	s.cleaner.purgeRetention = time.Hour
	s.cleaner.minReqInterval = 0

	// Without KeepPacks, ConfirmsDurable is false in off/dry-run and true in continuous.
	if s.ConfirmsDurable() {
		t.Fatal("ConfirmsDurable must be false in ReclaimOff without KeepPacks")
	}
	SetReclaimMode(ReclaimDryRun)
	if s.ConfirmsDurable() {
		t.Fatal("ConfirmsDurable must be false in ReclaimDryRun without KeepPacks")
	}
	SetReclaimMode(ReclaimContinuous)
	if !s.ConfirmsDurable() {
		t.Fatal("ConfirmsDurable must be true in ReclaimContinuous without KeepPacks")
	}

	// Write two packs and mirror them in a local cache.
	l := newLiveSet()
	local := make(map[string]string)
	putMirrored := func(tag string, n int) []*block.BlockRef {
		refs := l.put(ctx, t, s, churnDatas(tag, n, 200)...)
		for _, r := range refs {
			k := r.MarshalString()
			local[k] = l.data[k]
		}
		return refs
	}
	a := putMirrored("evict-a", 8)
	b := putMirrored("evict-b", 8)

	// Evict confirmed-durable local copies helper.
	evictConfirmed := func(refs []*block.BlockRef) int {
		if !s.ConfirmsDurable() {
			return 0
		}
		ok, err := s.ConfirmDurable(ctx, refs)
		if err != nil {
			t.Fatal(err)
		}
		evicted := 0
		for i, ref := range refs {
			if ok[i] {
				delete(local, ref.MarshalString())
				evicted++
			}
		}
		return evicted
	}

	// Free half of pack A (removing from local store) and retire it.
	l.free(a[:4]...)
	for _, r := range a[:4] {
		delete(local, r.MarshalString())
	}
	s.ObserveRemoved(a[:4])
	if err := s.drainRemoved(ctx, l.live); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	if err := s.continuousStep(ctx, l.live, t0); err != nil {
		t.Fatal(err)
	}

	// While pack A is retiring, ConfirmDurable must return false for its live blocks
	// and true for pack B's blocks.
	if n := evictConfirmed(a[4:]); n != 0 {
		t.Fatalf("evicted %d blocks from retiring pack A, want 0", n)
	}
	if n := evictConfirmed(b); n != len(b) {
		t.Fatalf("evicted %d of %d blocks from registered pack B", n, len(b))
	}

	// After dwell, pack A's live blocks are copied to a new registered pack and A is quarantined.
	t1 := t0.Add(2 * time.Hour)
	if err := s.continuousStep(ctx, l.live, t1); err != nil {
		t.Fatal(err)
	}
	// Now pack A's surviving blocks are in the new registered output pack, so ConfirmDurable is true!
	if n := evictConfirmed(a[4:]); n != len(a[4:]) {
		t.Fatalf("evicted %d of %d surviving blocks after copy to registered pack", n, len(a[4:]))
	}
	if len(local) != 0 {
		t.Fatalf("expected all live local copies evicted after durable confirmation, %d left", len(local))
	}

	// Purge quarantined pack A after retention; every tracked block must still read from remote.
	t2 := t1.Add(2 * time.Hour)
	if err := s.continuousStep(ctx, l.live, t2); err != nil {
		t.Fatal(err)
	}
	assertAllLiveReadable(t, s, l)
}

// TestContinuousCleanerCompactsSmallPacks verifies Phase 6: a store with many
// small packs (under 1/8 of the output target) and no dead blocks compacts
// them into one coalesced graph-ordered pack through the continuous cleaner.
func TestContinuousCleanerCompactsSmallPacks(t *testing.T) {
	ctx := t.Context()
	prev := SwapReclaimMode(ReclaimContinuous)
	t.Cleanup(func() { SetReclaimMode(prev) })

	_, client := newFakeBucket(t, nil)
	kv := newIndexKV(t, "sqlite")
	s := continuousStore(t, client, kv)
	defer s.Close()

	// Write 6 small packs with zero dead blocks.
	l := newLiveSet()
	for i := range 6 {
		l.put(ctx, t, s, churnDatas(fmt.Sprintf("small-%d", i), 3, 200)...)
	}
	packs, err := s.Packs(ctx)
	if err != nil || len(packs) != 6 {
		t.Fatalf("expected 6 small packs, got %d, err=%v", len(packs), err)
	}

	// Run continuous steps: retire small packs -> copy into 1 coalesced pack + quarantine -> purge.
	now := time.Now()
	for range 3 {
		if err := s.continuousStep(ctx, l.live, now); err != nil {
			t.Fatal(err)
		}
	}

	// Only 1 compacted pack should remain, and every live block must be readable.
	packs, err = s.Packs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(packs) != 1 {
		t.Fatalf("expected 1 compacted pack after small-pack cleaning, got %d", len(packs))
	}
	assertAllLiveReadable(t, s, l)
}
