package packahead

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestPackAheadReopenReadsPacksAhead reopens a Log with more finalized packs
// than the read-ahead window, and checks that the window hands the packs
// back in name order and that the reopened Log returns every value.
func TestPackAheadReopenReadsPacksAhead(t *testing.T) {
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

	// Read the finalized packs three ahead and take them in name order.
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []packName
	for _, ent := range ents {
		if seq, ext, id, valid := parseName(ent.Name()); valid && ext == packExt {
			names = append(names, packName{seq: seq, path: filepath.Join(dir, ent.Name()), id: id})
		}
	}
	if len(names) < 4 {
		t.Fatalf("%d finalized packs, want more than the window of 3", len(names))
	}
	reads := readPacksAhead(names, 3)
	var seqs []uint64
	for i := range names[:len(names)-1] {
		pr := reads.take(i)
		if pr.err != nil {
			t.Fatal(pr.err)
		}
		seqs = append(seqs, pr.p.seq)
		_ = pr.p.f.Close()
	}
	reads.stop()
	if !slices.IsSorted(seqs) || seqs[0] != names[0].seq {
		t.Fatalf("packs taken out of order: %v", seqs)
	}

	// Reopen the Log and read every value back.
	l, err = Open(ctx, dir, Options{MaxPackBlocks: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, b := range blocks {
		got, ok, err := l.Get(b.Key)
		if err != nil || !ok || !bytes.Equal(got, b.Value) {
			t.Fatalf("reopened Log misses a value: ok=%v err=%v", ok, err)
		}
	}
}
