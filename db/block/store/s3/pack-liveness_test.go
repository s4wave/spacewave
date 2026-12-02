//go:build !tinygo

package block_store_s3

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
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
				res, err = s.recountPack(ctx, id, 1, false, l.live)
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
