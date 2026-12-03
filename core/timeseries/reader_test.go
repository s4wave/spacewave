//go:build !goscript

package timeseries

import (
	"bytes"
	"encoding/hex"
	"math"
	"testing"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// goldenEntries are a series page and a segment as the store wrote them
// before it moved into this package, from goldenWindow's samples. Stored
// metrics objects hold these bytes, so the reader must decode them and the
// writer must still produce them.
var goldenEntries = []struct{ key, value string }{
	{"010000000000000000", "12220a120a085f5f6e616d655f5f1206706f73655f780a0c0a056672616d65120363616d12220a120a085f5f6e616d655f5f1206706f73655f790a0c0a056672616d65120363616d"},
	{"0280000000000003e8800000000000364c", "08e80710cc6c1ad70112ac0108e80710e464180122a1010078d00f000000000000000064c44ffdac1b6036133ffdb41b605a5ac3edc0db42d2d81f45345a85fb7836e0b4b687d14d16c13d0a3429d0a342d62fdc01b785a5b83e8a68b689e851a14e851a16c17e8286828e8286829e8286828e828682d247fb883700b4b787d14d16e13d0a3429d0a342da2fd050d051d050d053d050d051d050d05b06fd028340a1d02834" +
		"0a3d028340a1d028340a7d028340a1d0283408122608c86510cc6c1801221c000a90cb01404e00000000000064e20dc02d2de1f45345ac7fee40c01a6f0801126b08e80710e86b180122610041d00f8000000000000000c801c20dac1b6036a0fb6836c0b4b587db81b685a5b03e8a68b48dfb7836e0b4b687d14d16c13d0a3429d0a342d62fdc01b785a5b83e8a68b689e851a14e851a16c17e8286828e8286829e8286828e828682d43ff0"},
}

// goldenSeries are the two series goldenWindow writes.
var goldenSeries = []labels.Labels{
	labels.FromStrings("__name__", "pose_x", "frame", "cam"),
	labels.FromStrings("__name__", "pose_y", "frame", "cam"),
}

// goldenSample is sample i of series s, or false when s has none at i.
func goldenSample(s int, i int64) (int64, float64, bool) {
	if s == 0 {
		return 1000 + i*100, float64(i) * 0.5, true
	}
	return 1000 + i*100, -float64(i), i%2 == 0
}

// TestReaderDecodesStoredSegments checks that the bytes the store wrote
// before the lift decode to the same samples, and that the lifted writer
// encodes those samples to the same bytes.
func TestReaderDecodesStoredSegments(t *testing.T) {
	// Load the stored entries into a tree.
	ctx := t.Context()
	kv, err := store_kvtx_inmem.NewStore().NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer kv.Discard()
	for _, e := range goldenEntries {
		key, _ := hex.DecodeString(e.key)
		value, _ := hex.DecodeString(e.value)
		if err := kv.Set(ctx, key, value); err != nil {
			t.Fatal(err)
		}
	}

	// The reader finds both series and every sample.
	r := NewReader(kv)
	table, err := r.Table(ctx)
	if err != nil {
		t.Fatal(err)
	}
	matched := MatchSeries(labels.EmptyLabels(), table, nil)
	if len(matched) != len(goldenSeries) {
		t.Fatalf("table holds %d series, want %d", len(matched), len(goldenSeries))
	}
	series, err := r.Select(ctx, math.MinInt64, math.MaxInt64, matched)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range series {
		idx := -1
		for i, want := range goldenSeries {
			if labels.Equal(s.Labels(), want) {
				idx = i
			}
		}
		if idx < 0 {
			t.Fatalf("unexpected series %s", s.Labels())
		}
		it := s.Iterator(nil)
		for i := range int64(130) {
			wt, wv, ok := goldenSample(idx, i)
			if !ok {
				continue
			}
			if it.Next() != chunkenc.ValFloat {
				t.Fatalf("%s ends before sample %d", s.Labels(), i)
			}
			if gt, gv := it.At(); gt != wt || gv != wv {
				t.Fatalf("%s sample %d = (%d, %v), want (%d, %v)", s.Labels(), i, gt, gv, wt, wv)
			}
		}
		if it.Next() != chunkenc.ValNone {
			t.Fatalf("%s has samples past the stored ones", s.Labels())
		}
	}

	// The lifted writer encodes the same samples to the same bytes.
	table = NewSeriesTable()
	w := NewWindow(0)
	for _, lset := range goldenSeries {
		table.Add(lset)
	}
	for i := range int64(130) {
		for s := range goldenSeries {
			if ts, v, ok := goldenSample(s, i); ok {
				if err := w.Append(uint64(s), Encoding{}, ts, v); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	batch, err := newCommitBatch(w, table)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.entries) != len(goldenEntries) {
		t.Fatalf("batch has %d entries, want %d", len(batch.entries), len(goldenEntries))
	}
	for i, e := range batch.entries {
		key, _ := hex.DecodeString(goldenEntries[i].key)
		value, _ := hex.DecodeString(goldenEntries[i].value)
		if !bytes.Equal(e.key, key) || !bytes.Equal(e.value, value) {
			t.Fatalf("entry %d is %x = %x, want %x = %x", i, e.key, e.value, key, value)
		}
	}
}
