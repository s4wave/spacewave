//go:build darwin || linux || windows

package s4db

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// cachedWrite is a write a drive still holds in its cache.
type cachedWrite struct {
	// off is the file offset.
	off int64
	// prev holds the bytes the write replaced.
	prev []byte
}

// driveCacheStorage models a drive with a write cache: a write reaches the media
// at the next durable flush, and a writeback only moves pages into the cache. At
// each job's writeback it also plays a foreground commit whose flush covered
// every published record just before the run's chunks were written, so the
// flusher's durable mark covers the state while the run is still cached.
//
// At the first write after an armed writeback, the job's record, it keeps the
// image a power cut leaves when the drive wrote that record before the chunks.
type driveCacheStorage struct {
	storage
	// db is the database, set once it is open.
	db *DB
	// armed selects the next writeback, and recording the write after it.
	armed, recording bool
	// cached are the run writes no durable flush covered.
	cached []cachedWrite
	// image is the file the power cut left.
	image []byte
}

// flushDurable moves the cached writes to the media.
func (s *driveCacheStorage) flushDurable() error {
	s.cached = nil
	return s.storage.flushDurable()
}

// writeback keeps chunks in the cache and marks every published record durable.
func (s *driveCacheStorage) writeback(chunks []uint64) error {
	if s.armed {
		s.cached = slices.DeleteFunc(s.cached, func(w cachedWrite) bool {
			return !slices.Contains(chunks, uint64(w.off)/chunkSize) // #nosec G115 -- a file offset.
		})
		s.db.flush.setDurable(s.db.cur.Load())
		s.armed, s.recording = false, true
	}
	return s.storage.writeback(chunks)
}

// WriteAt passes the write on, cached, and keeps the power cut's image at the
// job's record.
func (s *driveCacheStorage) WriteAt(p []byte, off int64) (int, error) {
	// Keep the replaced bytes, with zeros past the end of the file.
	prev := make([]byte, len(p))
	_, _ = s.ReadAt(prev, off)
	n, err := s.storage.WriteAt(p, off)
	if err != nil || !s.recording {
		s.cached = append(s.cached, cachedWrite{off: off, prev: prev})
		return n, err
	}

	// Read the file as the job's record lands, without the cached chunks.
	s.recording = false
	size, err := s.size()
	if err != nil {
		return n, err
	}
	s.image = make([]byte, size)
	if _, err := s.ReadAt(s.image, 0); err != nil {
		return n, err
	}
	for _, w := range slices.Backward(s.cached) {
		copy(s.image[w.off:], w.prev)
	}
	return n, nil
}

// stepScheduler stops db's scheduler and replaces it with one that has no loop,
// so a test runs each step itself. Close still stops it.
func stepScheduler(db *DB) *scheduler {
	db.sched.stop()
	ctx, cancel := context.WithCancel(context.Background())
	s := &scheduler{db: db, idle: newIdleThread(ctx), cleaner: &cleaner{}, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	close(s.done)
	db.sched = s
	return s
}

// commitRange sets n keys from first to values of size bytes, durably, in db
// and m.
func commitRange(t *testing.T, db *DB, m model, first, n, size int, fill byte) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for i := first; i < first+n; i++ {
		key, val := fmt.Sprintf("k/%06d", i), bytes.Repeat([]byte{fill}, size)
		if err := tx.Set(ctx, []byte(key), val); err != nil {
			t.Fatal(err)
		}
		m[key] = val
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestJobRecordFollowsRunFlush cuts the power as a flush's and a merge's record
// lands, on a drive that wrote the record before the cached run chunks, while
// the flusher already counts every published record as durable. Recovery replays
// the record without its run, so the run must have been flushed first, or every
// key in the run is lost.
func TestJobRecordFollowsRunFlush(t *testing.T) {
	// Open a database on the modelled drive and drive its jobs by hand.
	dir := t.TempDir()
	path := filepath.Join(dir, "job.s4wave")
	f, closeFile, err := OpenFile(path, func(name string) (*os.File, error) {
		return openNativeFile(name, os.O_RDWR|os.O_CREATE)
	})
	if err != nil {
		t.Fatal(err)
	}
	drive := &driveCacheStorage{storage: &osFile{File: f, path: path, closeFile: closeFile}}
	db, err := open(drive, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sched, ctx, m := stepScheduler(db), context.Background(), make(model)
	drive.db = db

	// cut runs step and opens the image a power cut at its record leaves.
	cut := func(name string, step func(context.Context) error) {
		t.Helper()
		drive.armed, drive.image = true, nil
		if err := step(ctx); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if drive.image == nil {
			t.Fatalf("%s wrote no record after its run", name)
		}
		crashed := filepath.Join(dir, name+".s4wave")
		if err := os.WriteFile(crashed, drive.image, 0o600); err != nil {
			t.Fatal(err)
		}
		reopened := openTest(t, crashed, Options{})
		defer reopened.Close()
		if got := contents(t, reopened); !maps.EqualFunc(got, m, bytes.Equal) {
			t.Fatalf("%s: a power cut at its record kept %d keys, want %d", name, len(got), len(m))
		}
	}

	// Cut the power at each flush's record, then at the merge's.
	for i := range level0Trigger + 1 {
		commitRange(t, db, m, i*50, 100, 64, byte('a'+i))
		cut(fmt.Sprintf("flush-%d", i), sched.flushStep)
	}
	cut("merge", sched.mergeStep)
	if st := db.cur.Load(); st.m.level0() != 0 {
		t.Fatalf("merge left %d level 0 runs", st.m.level0())
	}
}

// buildTestRun writes entries, in key order, as one run of db with id at level.
func buildTestRun(t testing.TB, db *DB, id uint64, level uint8, keys []string, vals map[string]value) runMeta {
	t.Helper()
	ctx := context.Background()
	chunks, err := db.w.reserve(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	rb := newRunBuilder(db.s, chunks, func() (uint64, error) {
		c, err := db.w.reserve(ctx, 1)
		if err != nil {
			return 0, err
		}
		return c[0], nil
	}, true)
	for _, key := range keys {
		if err := rb.add([]byte(key), vals[key]); err != nil {
			t.Fatal(err)
		}
	}
	meta, err := rb.finish()
	if err != nil {
		t.Fatal(err)
	}
	meta.id, meta.level = id, level
	return meta
}

// TestMergeRunsGroupsLevels merges overlapping level 0 runs over several runs of
// levels 1 and 2, all sharing keys and tombstones, and checks each output entry
// against the newest input entry for its key. Tombstones survive unless the merge
// reaches the bottom.
func TestMergeRunsGroupsLevels(t *testing.T) {
	db := openTest(t, filepath.Join(t.TempDir(), "levels.s4wave"), Options{})
	defer db.Close()
	sched, r := stepScheduler(db), rand.New(rand.NewPCG(11, 12))

	// Build the inputs newest first: three runs across the whole key space, then
	// four key-disjoint runs at each lower level.
	const space = 4000
	want := make(map[string]value)
	var inputs []runMeta
	add := func(level uint8, lo, hi int) {
		var keys []string
		vals := make(map[string]value)
		for i := lo; i < hi; i++ {
			if r.IntN(3) == 0 {
				continue
			}
			key := fmt.Sprintf("k/%06d", i)
			val := value{kind: valueInline, inline: fmt.Appendf(nil, "%d/%d", len(inputs), i)}
			if r.IntN(4) == 0 {
				val = value{kind: valueDeleted}
			}
			keys, vals[key] = append(keys, key), val
			if _, newer := want[key]; !newer {
				want[key] = val
			}
		}
		inputs = append(inputs, buildTestRun(t, db, uint64(1000-len(inputs)), level, keys, vals)) // #nosec G115 -- few runs.
	}
	for range 3 {
		add(0, 0, space)
	}
	for _, level := range []uint8{1, 2} {
		for i := range 4 {
			add(level, i*space/4, (i+1)*space/4)
		}
	}

	// Merge above the bottom and at it, and read the outputs in order.
	for _, bottom := range []bool{false, true} {
		outputs, _, err := sched.mergeRuns(t.Context(), mergePick{inputs: inputs, level: 2, bottom: bottom}, nil, func() (uint64, error) {
			c, err := db.w.reserve(t.Context(), 1)
			if err != nil {
				return 0, err
			}
			return c[0], nil
		})
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for i, out := range outputs {
			out.id = uint64(2000 + i) // #nosec G115 -- few outputs.
			if bottom {
				out.id += 100
			}
			it := &runIter{src: db.runs, meta: out}
			for it.seek(nil, false); it.valid(); it.step(false) {
				val, ok := want[string(it.key())]
				if got := it.entry().val; !ok || got.kind != val.kind || !bytes.Equal(got.inline, val.inline) {
					t.Fatalf("bottom %v: %s = %+v, want %+v", bottom, it.key(), got, val)
				}
				seen++
			}
			if err := it.failure(); err != nil {
				t.Fatal(err)
			}
		}

		// Each key appears once, a deleted one only above the bottom.
		live := 0
		for _, val := range want {
			if !bottom || val.kind != valueDeleted {
				live++
			}
		}
		if seen != live {
			t.Fatalf("bottom %v: merged %d entries, want %d", bottom, seen, live)
		}
	}
}

// TestMergeKeepsUnreadableInput merges a single run whose footer or first block
// does not read, as a tail evacuation does. The merge must fail and keep the run
// in the manifest, since an unread input looks like an empty one.
func TestMergeKeepsUnreadableInput(t *testing.T) {
	// Merge enough flushed runs into one level 1 run above reserved chunks.
	path := filepath.Join(t.TempDir(), "unreadable.s4wave")
	db := openTest(t, path, Options{})
	defer func() { _ = db.Close() }()
	sched, ctx, m := stepScheduler(db), context.Background(), make(model)
	low, err := db.w.reserve(ctx, 64)
	if err != nil {
		t.Fatal(err)
	}
	for i := range level0Trigger + 1 {
		commitRange(t, db, m, i*50, 100, 64, byte('a'+i))
		if err := sched.flushStep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := sched.mergeStep(ctx); err != nil {
		t.Fatal(err)
	}

	// Free the chunks below and move the manifest and log off the tail, until
	// the run is the file's last chunk and the next merge takes it alone.
	if err := db.w.free(ctx, low); err != nil {
		t.Fatal(err)
	}
	var pick mergePick
	for range 32 {
		var ok bool
		if pick, ok = pickMerge(db.cur.Load().m, false); ok {
			break
		}
		if _, err := sched.relocateTailStep(ctx, true); err != nil {
			t.Fatal(err)
		}
		if err := sched.releaseStep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if pick.topChunk == 0 || len(pick.inputs) != 1 {
		t.Fatalf("picked %d inputs above chunk %d, want one evacuated run", len(pick.inputs), pick.topChunk)
	}

	// Damage the footer, then the first block, and merge.
	run := pick.inputs[0]
	for name, off := range map[string]uint64{"footer": run.footer.off, "block": chunkStart(run.chunks[0])} {
		saved := make([]byte, 16)
		if _, err := db.s.ReadAt(saved, fileOff(off)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.s.WriteAt(make([]byte, 16), fileOff(off)); err != nil {
			t.Fatal(err)
		}
		db.runs.forget([]uint64{run.id})
		if err := sched.mergeStep(ctx); err == nil {
			t.Errorf("merge of a run with a damaged %s returned nil", name)
		}
		if !slices.ContainsFunc(db.cur.Load().m.runs, func(r runMeta) bool { return r.id == run.id }) {
			t.Fatalf("merge removed the run with a damaged %s", name)
		}
		if _, err := db.s.WriteAt(saved, fileOff(off)); err != nil {
			t.Fatal(err)
		}
		db.runs.forget([]uint64{run.id})
	}

	// With the bytes back, the merge succeeds and every key survives a reopen.
	if err := sched.mergeStep(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTest(t, path, Options{})
	if got := contents(t, db); !maps.EqualFunc(got, m, bytes.Equal) {
		t.Fatalf("reopened contents differ: %d keys, want %d", len(got), len(m))
	}
}
