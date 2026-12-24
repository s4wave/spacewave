package s4db

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// TestRunFilterV2FalsePositiveRate verifies that S4R2 filters avoid the low-bit
// LCG collapse of legacy S4RN filters while keeping zero false negatives for
// both formats.
func TestRunFilterV2FalsePositiveRate(t *testing.T) {
	// Populate both filter formats with the same 1,500 keys (~50 keys/block).
	const nKeys = 1500
	const nAbsent = 20000
	f1 := newRunFilter(nKeys)
	f2 := newRunFilter(nKeys)
	hashes := make([]uint64, nKeys)
	for i := range nKeys {
		var kb [8]byte
		binary.LittleEndian.PutUint64(kb[:], uint64(i))
		h := keyHash(kb[:])
		hashes[i] = h
		f1.addHash(h)
		f2.addHashV2(h)
	}

	// Verify zero false negatives on both formats.
	for i, h := range hashes {
		if !f1.hasHash(h) {
			t.Fatalf("legacy S4RN false negative at key %d", i)
		}
		if !f2.hasHashV2(h) {
			t.Fatalf("S4R2 false negative at key %d", i)
		}
	}

	// Measure false-positive rates on absent keys.
	var fp1, fp2 int
	for i := range nAbsent {
		var kb [16]byte
		copy(kb[:8], "absent--")
		binary.LittleEndian.PutUint64(kb[8:], uint64(i))
		h := keyHash(kb[:])
		if f1.hasHash(h) {
			fp1++
		}
		if f2.hasHashV2(h) {
			fp2++
		}
	}
	rate1 := float64(fp1) / nAbsent
	rate2 := float64(fp2) / nAbsent
	t.Logf("filter FP rates at 10 bits/key: S4RN=%.4f S4R2=%.4f", rate1, rate2)
	if rate2 >= 0.02 {
		t.Fatalf("S4R2 FP rate = %.4f, want < 0.02", rate2)
	}
	if rate1 < 0.15 {
		t.Fatalf("legacy S4RN FP rate = %.4f, expected ~0.22 regression baseline", rate1)
	}
}

// TestRunFooterCompatAndMixedRuns verifies that decodeRunFooter accepts both
// S4RN and S4R2, fails closed on unknown magic, and reads mixed legacy and V2
// runs cleanly from the same backing store.
func TestRunFooterCompatAndMixedRuns(t *testing.T) {
	// Verify footer magic acceptance and fail-closed rejection.
	for _, tc := range []struct {
		name     string
		magic    [4]byte
		wantV2   bool
		wantFail bool
	}{
		{name: "S4RN", magic: footerMagic, wantV2: false},
		{name: "S4R2", magic: footerMagicV2, wantV2: true},
		{name: "unknown", magic: [4]byte{'S', '4', 'R', '9'}, wantFail: true},
	} {
		fb := binary.AppendUvarint(nil, 0)
		fb = binary.AppendUvarint(fb, 0)
		fb = binary.AppendUvarint(fb, 0)
		fb = binary.AppendUvarint(fb, 0)
		fb = append(fb, tc.magic[:]...)
		f, err := decodeRunFooter(fb)
		if tc.wantFail {
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("%s: err=%v, want ErrCorrupt", tc.name, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: decodeRunFooter: %v", tc.name, err)
		}
		if f.filterV2 != tc.wantV2 {
			t.Fatalf("%s: filterV2=%v, want %v", tc.name, f.filterV2, tc.wantV2)
		}
	}

	// Write one legacy S4RN run and one S4R2 run into the same storage and read
	// all keys back through runReader.
	path := filepath.Join(t.TempDir(), "s4r2-mixed.s4wave")
	db := openTest(t, path, Options{CacheBytes: 256 << 10, memtable: 64 << 10})
	defer func() { _ = db.Close() }()
	nextChunk := uint64(10)
	alloc := func() (uint64, error) {
		c := nextChunk
		nextChunk++
		return c, nil
	}
	writeRun := func(prefix byte, legacy bool) runMeta {
		c, err := alloc()
		if err != nil {
			t.Fatal(err)
		}
		rb := newRunBuilder(db.s, []uint64{c}, alloc, true)
		rb.legacyFilter = legacy
		for i := range 500 {
			k := fmt.Appendf(nil, "%c-%06d", prefix, i)
			val := bytes.Repeat([]byte{prefix}, 32)
			if err := rb.add(k, value{kind: valueInline, inline: val}); err != nil {
				t.Fatalf("rb.add: %v", err)
			}
		}
		m, err := rb.finish()
		if err != nil {
			t.Fatalf("rb.finish: %v", err)
		}
		return m
	}

	legacyMeta := writeRun('a', true)
	legacyMeta.id = 1
	v2Meta := writeRun('b', false)
	v2Meta.id = 2

	rs := newRuns(db.s, 1<<20)
	defer rs.close()
	for _, tc := range []struct {
		prefix byte
		meta   runMeta
		wantV2 bool
	}{
		{prefix: 'a', meta: legacyMeta, wantV2: false},
		{prefix: 'b', meta: v2Meta, wantV2: true},
	} {
		rr, err := rs.reader(tc.meta)
		if err != nil {
			t.Fatalf("reader(%c): %v", tc.prefix, err)
		}
		if rr.footer.filterV2 != tc.wantV2 {
			t.Fatalf("run %c filterV2=%v, want %v", tc.prefix, rr.footer.filterV2, tc.wantV2)
		}
		for i := range 500 {
			k := fmt.Appendf(nil, "%c-%06d", tc.prefix, i)
			v, ok, err := rr.get(k, nil)
			if err != nil || !ok || !bytes.Equal(v.inline, bytes.Repeat([]byte{tc.prefix}, 32)) {
				t.Fatalf("run %c key %q: ok=%v err=%v", tc.prefix, k, ok, err)
			}
		}
	}

	// Verify newly flushed DB runs write S4R2 footers.
	ctx := t.Context()
	dbFlushPath := filepath.Join(t.TempDir(), "s4r2-default.s4wave")
	dbFlush := openTest(t, dbFlushPath, Options{CacheBytes: 256 << 10, memtable: 64 << 10})
	for round := range 2 {
		tx, err := dbFlush.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction: %v", err)
		}
		for i := range 400 {
			k := fmt.Appendf(nil, "k-%d-%06d", round, i)
			if err := tx.Set(ctx, k, bytes.Repeat([]byte{'z'}, 200)); err != nil {
				t.Fatalf("Set: %v", err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("Commit: %v", err)
		}
	}
	waitFlushed(t, dbFlush)
	if err := dbFlush.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened := openTest(t, dbFlushPath, Options{ReadOnly: true, CacheBytes: 256 << 10})
	defer func() { _ = reopened.Close() }()
	st, stripe := reopened.acquire()
	defer reopened.release(st, stripe)
	var sawRun bool
	for _, lv := range st.m.levelSlices() {
		for _, rm := range lv {
			rr, err := reopened.runs.reader(rm)
			if err != nil {
				t.Fatalf("reader: %v", err)
			}
			if !rr.footer.filterV2 {
				t.Fatalf("newly written run %d used legacy S4RN footer", rm.id)
			}
			sawRun = true
		}
	}
	if !sawRun {
		t.Fatal("expected at least one flushed run")
	}
}
