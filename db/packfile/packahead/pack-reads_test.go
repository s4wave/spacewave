package packahead

import (
	"bytes"
	"testing"
)

// TestPackAheadReopenLoadsEveryPack reopens a Log with many finalized packs,
// which load in parallel, and checks that it returns every value, tracks the
// packs in order and reports what it loaded, with the flat table and with the Go
// map.
func TestPackAheadReopenLoadsEveryPack(t *testing.T) {
	for _, table := range []string{"flat", "map"} {
		t.Run(table, func(t *testing.T) {
			t.Setenv(TableEnv, table)
			reopenLoadsEveryPack(t)
		})
	}
}

// reopenLoadsEveryPack fills a Log, reopens it and reads it back.
func reopenLoadsEveryPack(t *testing.T) {
	t.Helper()
	// Fill 24 finalized packs of 4 blocks and close the Log.
	ctx := t.Context()
	dir := t.TempDir()
	l, err := Open(ctx, dir, Options{MaxPackBlocks: 4})
	if err != nil {
		t.Fatal(err)
	}
	var blocks []Block
	for i := range 24 {
		var batch []Block
		for j := range 4 {
			batch = append(batch, testBlock(t, i*4+j, 1500))
		}
		if err := l.Append(ctx, batch); err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, batch...)
	}
	waitFinalized(t, l, 23)
	l.Close()

	// Reopen the Log and read every value back.
	l, err = Open(ctx, dir, Options{MaxPackBlocks: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	// The maintainer may have left an empty spare pack beside the 24.
	if s := l.GetOpenStats(); s.Packs < 24 || s.Packs > 25 || s.Entries != len(blocks) {
		t.Errorf("Open found %d packs and %d values, want 24 or 25 and %d", s.Packs, s.Entries, len(blocks))
	}
	last := uint64(0)
	for e := l.finals.Front(); e != nil; e = e.Next() {
		seq := e.Value.(*pack).seq
		if seq <= last {
			t.Errorf("pack %d is tracked after pack %d", seq, last)
		}
		last = seq
	}
	for _, b := range blocks {
		got, ok, err := l.Get(b.Key)
		if err != nil || !ok || !bytes.Equal(got, b.Value) {
			t.Fatalf("reopened Log misses a value: ok=%v err=%v", ok, err)
		}
	}

	// Forget one value and evict the pack that holds the first ones.
	l.Remove(blocks[len(blocks)-1].Key)
	if _, err := l.EvictCarry(ctx, 1, 0); err != nil {
		t.Fatal(err)
	}
	if logHas(t, l, blocks[0].Key) || !logHas(t, l, blocks[4].Key) {
		t.Error("evicting the first pack forgot the wrong values")
	}
	if got := l.GetStats().Entries; got != len(blocks)-4 {
		t.Errorf("the table holds %d values after the eviction, want %d", got, len(blocks)-4)
	}
}
