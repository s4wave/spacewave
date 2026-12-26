package s4db

import (
	"encoding/binary"
	"path/filepath"
	"testing"
)

// BenchmarkMergeRunsLevel1Disjoint measures scheduler.mergeRuns when merging
// overlapping L0 runs against many disjoint L1 runs.
func BenchmarkMergeRunsLevel1Disjoint(b *testing.B) {
	ctx := b.Context()
	dir := b.TempDir()
	db, err := Open(filepath.Join(dir, "bench.s4db"), Options{})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })

	// Build 16 disjoint L1 runs (500 keys each) and 4 overlapping L0 runs (500 keys each).
	const (
		l1Runs     = 16
		l0Runs     = 4
		keysPerRun = 500
	)
	val := make([]byte, 64)
	var inputs []runMeta
	buildRun := func(level uint8, id uint64, start, stride int) runMeta {
		chunks, err := db.w.reserve(ctx, 2)
		if err != nil {
			b.Fatal(err)
		}
		rb := newRunBuilder(db.s, chunks, func() (uint64, error) {
			c, err := db.w.reserve(ctx, 1)
			if err != nil {
				return 0, err
			}
			return c[0], nil
		}, true)
		var key [16]byte
		for i := range keysPerRun {
			binary.BigEndian.PutUint64(key[:8], uint64(start+i*stride))
			binary.BigEndian.PutUint64(key[8:], id)
			if err := rb.add(key[:], value{inline: val}); err != nil {
				b.Fatal(err)
			}
		}
		meta, err := rb.finish()
		if err != nil {
			b.Fatal(err)
		}
		meta.id = id
		meta.level = level
		return meta
	}

	// L0 runs newest first.
	for i := range l0Runs {
		inputs = append(inputs, buildRun(0, uint64(100+i), i*5, 16))
	}
	// L1 runs in ascending key order (disjoint ranges).
	for i := range l1Runs {
		inputs = append(inputs, buildRun(1, uint64(1+i), i*keysPerRun, 1))
	}

	pick := mergePick{inputs: inputs, level: 1, bottom: true}
	sched := &scheduler{db: db}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		chunks, err := db.w.reserve(ctx, 4)
		if err != nil {
			b.Fatal(err)
		}
		outputs, unused, err := sched.mergeRuns(ctx, pick, chunks, func() (uint64, error) {
			c, err := db.w.reserve(ctx, 1)
			if err != nil {
				return 0, err
			}
			return c[0], nil
		})
		if err != nil {
			b.Fatal(err)
		}
		var toFree []uint64
		for _, out := range outputs {
			toFree = append(toFree, out.chunks...)
		}
		toFree = append(toFree, unused...)
		_ = db.w.free(ctx, toFree)
	}
}
