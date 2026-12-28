package s4db

import (
	"bytes"
	"context"
	"math"
	"slices"
	"sort"
)

// mergePick is one chosen merge: its inputs and the level its outputs take.
type mergePick struct {
	// inputs are the runs merged, newest first.
	inputs []runMeta
	// level is the output level.
	level uint8
	// bottom reports that no run below level overlaps the merge's key range,
	// so tombstones may go.
	bottom bool
	// topChunk is non-zero when the merge was chosen to evacuate the run at
	// the file's tail chunk, so mergeStep reserves strictly below it.
	topChunk uint64
}

// mergeRunNeed returns the output run chunks mergeStep reserves for inputs.
func mergeRunNeed(inputs []runMeta) uint64 {
	var inBytes uint64
	for _, r := range inputs {
		inBytes += uint64(len(r.chunks)) * chunkSize
	}
	return chunksFor(inBytes) + 1
}

// levelBytes returns the bytes of each level's runs.
func (m *manifest) levelBytes() []int64 {
	var sizes []int64
	for _, r := range m.runs {
		for len(sizes) <= int(r.level) {
			sizes = append(sizes, 0)
		}
		sizes[r.level] += int64(len(r.chunks)) * chunkSize
	}
	return sizes
}

// level returns the runs of level, a slice of the manifest's list, which
// lookupOrder keeps grouped by level.
func (m *manifest) level(level uint8) []runMeta {
	lo := sort.Search(len(m.runs), func(i int) bool { return m.runs[i].level >= level })
	hi := sort.Search(len(m.runs), func(i int) bool { return m.runs[i].level > level })
	return m.runs[lo:hi]
}

// overlapping returns the runs of level, which must be below 0, holding keys
// between lo and hi: a slice of the manifest's list, found by bisection,
// since the level's runs are in key order and do not overlap.
func (m *manifest) overlapping(level uint8, lo, hi []byte) []runMeta {
	runs := m.level(level)
	a := sort.Search(len(runs), func(i int) bool { return bytes.Compare(runs[i].largest, lo) >= 0 })
	b := sort.Search(len(runs), func(i int) bool { return bytes.Compare(runs[i].smallest, hi) > 0 })
	return runs[a:max(a, b)]
}

// pickMerge chooses the next merge of m, or reports none. The level furthest
// over its target merges, as in Pebble: level 0 scores its runs against
// level0Trigger and merges whole into level 1, and each lower level scores its
// bytes against its target and gives its run with the least overlap below.
// Scoring level 0 against the others matters under a steady commit stream,
// which keeps level 0 over its trigger: given priority, level 0 would merge
// into an ever larger level 1 that never moved down. A run holding the file's
// top chunk goes first when free chunks sit below it, so the end can fall.
// Level 0 runs overlap and are read newest first, so one of them never moves
// down alone: a level 0 run at the top takes the whole level with it. With fold
// set, a level 0 too small to be worth rewriting level 1 merges within itself.
func pickMerge(m *manifest, fold bool) (mergePick, bool) {
	// Prefer the run at the top of a file when free space below it can hold
	// the merged outputs, manifest, and log headroom without extending the
	// file.
	sizes := m.levelBytes()
	if top, ok := m.topRun(); ok {
		topChunk := m.table.end() - 1
		if pick, fits := m.pickTopRun(top, topChunk, sizes, fold); fits {
			return pick, true
		}
	}

	// Find the level furthest over its target, clamping below MaxUint8 so
	// output levels never wrap.
	bestLevel, bestRatio := -1, 1.0
	if n := m.level0(); n > level0Trigger {
		bestLevel, bestRatio = 0, float64(n)/level0Trigger
	}
	target := float64(runTarget)
	for level := 1; level < len(sizes) && level < math.MaxUint8; level++ {
		target *= levelRatio
		if ratio := float64(sizes[level]) / target; ratio > bestRatio {
			bestLevel, bestRatio = level, ratio
		}
	}
	switch {
	case bestLevel == 0:
		pick := m.pickLevel0(len(sizes))
		if fold && m.foldsLevel0(pick) {
			return m.pickFold(), true
		}
		return pick, true
	case bestLevel < 0:
		return m.pickBloatMerge(sizes)
	}

	// Select the chosen level's run with the least overlapping bytes below.
	var best runMeta
	bestOverlap := int64(-1)
	var bestBelow []runMeta
	for _, r := range m.level(uint8(bestLevel)) { // #nosec G115 -- a level.
		below := m.overlapping(r.level+1, r.smallest, r.largest)
		var overlap int64
		for _, b := range below {
			overlap += int64(len(b.chunks)) * chunkSize
		}
		if bestOverlap < 0 || overlap < bestOverlap {
			best, bestOverlap, bestBelow = r, overlap, below
		}
	}
	inputs := append([]runMeta{best}, bestBelow...)
	return mergePick{inputs: inputs, level: best.level + 1, bottom: m.bottomForRange(best.level+1, inputs, len(sizes))}, true
}

// entryBloatTrigger and entryBloatFloor bound when pickBloatMerge compacts
// multi-level LSM trees whose entry count (including tombstones and shadowed
// versions) vastly exceeds live keys (m.count), such as after a large GC sweep.
const (
	entryBloatTrigger = 2
	entryBloatFloor   = 100_000
)

// pickBloatMerge compacts shadowed versions and tombstones downward when total
// run entries exceed entryBloatTrigger * live keys (above entryBloatFloor).
// Each merge moves a run strictly downward (skipping non-overlapping
// intermediate levels), guaranteeing finite convergence without level growth.
func (m *manifest) pickBloatMerge(sizes []int64) (mergePick, bool) {
	// Skip when entry bloat is within bounds or the tree has at most one level.
	if len(sizes) <= 1 {
		return mergePick{}, false
	}
	var totalEntries uint64
	for _, r := range m.runs {
		totalEntries += r.count
	}
	live := uint64(max(m.count, 0))
	if totalEntries <= entryBloatFloor || totalEntries <= live*entryBloatTrigger {
		return mergePick{}, false
	}

	// Pick the shallowest non-empty level >= 1 strictly above the deepest level.
	maxLevel := len(sizes) - 1
	src := -1
	for lvl := 1; lvl < maxLevel; lvl++ {
		if sizes[lvl] > 0 {
			src = lvl
			break
		}
	}
	if src < 0 {
		if m.level0() > 0 {
			return m.pickLevel0(len(sizes)), true
		}
		return mergePick{}, false
	}

	// For each run at src, skip non-overlapping intermediate levels down to the
	// first overlapping level (or maxLevel when nothing below overlaps), and
	// pick the run with the least overlapping bytes.
	var best runMeta
	var bestDst int
	var bestBelow []runMeta
	bestOverlap := int64(-1)
	for _, r := range m.level(uint8(src)) { // #nosec G115 -- a level.
		dst := maxLevel
		var below []runMeta
		for lvl := src + 1; lvl <= maxLevel; lvl++ {
			if over := m.overlapping(uint8(lvl), r.smallest, r.largest); len(over) != 0 { // #nosec G115 -- a level.
				dst = lvl
				below = over
				break
			}
		}
		var overlap int64
		for _, b := range below {
			overlap += int64(len(b.chunks)) * chunkSize
		}
		if bestOverlap < 0 || overlap < bestOverlap {
			best, bestDst, bestBelow, bestOverlap = r, dst, below, overlap
		}
	}
	inputs := append([]runMeta{best}, bestBelow...)
	dstLevel := uint8(bestDst) // #nosec G115 -- bounded by maxLevel < len(sizes).
	return mergePick{inputs: inputs, level: dstLevel, bottom: m.bottomForRange(dstLevel, inputs, len(sizes))}, true
}

// bottomForRange reports whether no run strictly below level overlaps the key
// range of inputs, so tombstones produced by a merge into level may be dropped.
func (m *manifest) bottomForRange(level uint8, inputs []runMeta, levels int) bool {
	// Compute the full key span covered by the merge's input runs.
	if len(inputs) == 0 {
		return true
	}
	lo, hi := inputs[0].smallest, inputs[0].largest
	for _, r := range inputs[1:] {
		if bytes.Compare(r.smallest, lo) < 0 {
			lo = r.smallest
		}
		if bytes.Compare(r.largest, hi) > 0 {
			hi = r.largest
		}
	}
	for lvl := int(level) + 1; lvl < levels; lvl++ {
		if len(m.overlapping(uint8(lvl), lo, hi)) != 0 { // #nosec G115 -- a level.
			return false
		}
	}
	return true
}

// pickLevel0 returns the merge of all of level 0 and the level 1 runs it
// overlaps into level 1.
func (m *manifest) pickLevel0(levels int) mergePick {
	// Take level 0, which leads the runs, and the key range it covers.
	var inputs []runMeta
	var lo, hi []byte
	for _, r := range m.runs {
		if r.level != 0 {
			break
		}
		inputs = append(inputs, r)
		if lo == nil || bytes.Compare(r.smallest, lo) < 0 {
			lo = r.smallest
		}
		if hi == nil || bytes.Compare(r.largest, hi) > 0 {
			hi = r.largest
		}
	}

	// Add the level 1 runs in that range.
	inputs = append(inputs, m.overlapping(1, lo, hi)...)
	return mergePick{inputs: inputs, level: 1, bottom: m.bottomForRange(1, inputs, levels)}
}

// foldsLevel0 reports whether level 0 should merge within itself instead of by
// down, the merge of the whole level into level 1. It should while level 0
// holds less than one full run, which bounds what a fold writes to one run, and
// less than the level 1 runs down would rewrite. A flush writes a few chunks and
// level 1 may hold hundreds, so merging down after every few flushes would
// write each flushed byte tens of times.
func (m *manifest) foldsLevel0(down mergePick) bool {
	var upper, lower int64
	for _, r := range down.inputs {
		if r.level == 0 {
			upper += int64(len(r.chunks)) * chunkSize
		} else {
			lower += int64(len(r.chunks)) * chunkSize
		}
	}
	return upper < runTarget && upper < lower
}

// pickFold returns the merge of the newest level 0 runs into one level 0 run.
// It takes at least two, then each older run no more than twice the size of
// those before it, so a byte is rewritten about once per doubling of its run.
// The output is newer than the runs it leaves, since its id comes from the
// merge's own record and level 0 reads by id, newest first. It keeps its
// tombstones, which hide keys in those runs and below. Level 0 must hold at
// least two runs.
func (m *manifest) pickFold() mergePick {
	runs := m.level(0)
	n, newer := 1, len(runs[0].chunks)
	for n < len(runs) && (n == 1 || len(runs[n].chunks) <= 2*newer) {
		newer += len(runs[n].chunks)
		n++
	}
	return mergePick{inputs: runs[:n:n]}
}

// pickFoldFor returns a level 0 fold that evacuates top, a run of m's level 0.
// It takes every run from the newest through top, so the output stays newer
// than the runs it leaves, then older runs within pickFold's doubling bound.
// It may take top alone.
func (m *manifest) pickFoldFor(top runMeta) mergePick {
	// Take newest runs through top, then older runs within the doubling bound.
	runs := m.level(0)
	idx := slices.IndexFunc(runs, func(r runMeta) bool { return r.id == top.id })
	n, newer := 1, len(runs[0].chunks)
	for n < len(runs) && (n <= idx || len(runs[n].chunks) <= 2*newer) {
		newer += len(runs[n].chunks)
		n++
	}
	return mergePick{inputs: runs[:n:n]}
}

// pickTopRun builds a tail-evacuation merge for top at topChunk when enough
// free space and log headroom exist strictly below topChunk. Runs at level >= 1
// are key-disjoint, so relocating top alone at its own level preserves lookup
// order, avoids pulling in overlapping runs below it, and still drops
// tombstones when nothing below overlaps it. Level 0 runs overlap, so a level 0
// top takes the whole level into level 1 or, when fold is set and level 0 is
// small, the runs pickFoldFor chooses into one level 0 run. Only the manifest
// requires contiguous free chunks; run chunks may scatter across any free
// chunks strictly below topChunk.
func (m *manifest) pickTopRun(top runMeta, topChunk uint64, sizes []int64, fold bool) (mergePick, bool) {
	// Build the merge inputs and target level.
	var pick mergePick
	if top.level == 0 {
		pick = m.pickLevel0(len(sizes))
		if fold && m.foldsLevel0(pick) {
			pick = m.pickFoldFor(top)
		}
	} else {
		inputs := []runMeta{top}
		pick = mergePick{
			inputs: inputs,
			level:  top.level,
			bottom: m.bottomForRange(top.level, inputs, len(sizes)),
		}
	}

	// Require contiguous manifest space plus total scattered run, manifest,
	// and log headroom strictly below topChunk.
	runNeed := mergeRunNeed(pick.inputs)
	mneed := m.manifestNeed()
	total := runNeed + mneed + tailLogHeadroom
	if !m.table.hasFreeRunBelow(mneed, topChunk) || m.table.countFreeBelow(total, topChunk) < total {
		return mergePick{}, false
	}
	pick.topChunk = topChunk
	return pick, true
}

// topRun returns the run holding the file's last chunk when free chunks sit
// below it.
func (m *manifest) topRun() (runMeta, bool) {
	// The last chunk must be a run chunk, and since it is not free, every
	// free chunk the tally counts sits below it.
	t := m.table
	end := t.end()
	if end <= firstChunk || t.get(end-1).kind != chunkRun || t.count(chunkFree) == 0 {
		return runMeta{}, false
	}

	// Find the run.
	id := t.get(end - 1).owner
	for _, r := range m.runs {
		if r.id == id {
			return r, true
		}
	}
	return runMeta{}, false
}

// mergeStep performs one merge, combining runs level by level as the design's
// Merge path describes: pick, reserve, merge off the lock, the merge record
// under it, the manifest and superblock off it, then release. Only the
// scheduler's loop runs it.
func (s *scheduler) mergeStep(ctx context.Context) error {
	// Choose the merge on a snapshot.
	db := s.db
	st, stripe := db.acquire()
	defer db.release(st, stripe)
	pick, ok := pickMerge(st.m, db.opts.FoldLevel0)
	if !ok {
		return nil
	}

	// Reserve the output chunks (scattered) and the manifest's (contiguous).
	// A tail-evacuation merge reserves strictly below topChunk so fragmented
	// free space never extends the file.
	need := mergeRunNeed(pick.inputs)
	mneed := st.manifestNeed()
	var reserved []uint64
	var err error
	if pick.topChunk != 0 {
		var ok bool
		reserved, ok, err = db.w.reserveRunAndManifestBelow(ctx, need, mneed, pick.topChunk, tailLogHeadroom, chunkRun)
		if err != nil || !ok {
			return err
		}
	} else {
		reserved, err = db.w.reserveRunAndManifest(ctx, need, mneed)
		if err != nil {
			return err
		}
	}
	runChunks, mchunks := reserved[:need], reserved[need:]

	// Merge the inputs into output runs off the lock, on the idle thread,
	// reserving more chunks when the outputs outgrow the estimate.
	more := func() (uint64, error) {
		c, err := db.w.reserve(ctx, 1)
		if err != nil {
			return 0, err
		}
		reserved = append(reserved, c[0])
		return c[0], nil
	}
	var outputs []runMeta
	var unused []uint64
	var mergeErr error
	if err := s.idle.do(ctx, func() {
		outputs, unused, mergeErr = s.mergeRuns(ctx, pick, runChunks, more)
	}); err != nil {
		mergeErr = err
	}

	// From here the job finishes its records even when Close cancelled it,
	// so no reservation outlives a clean close.
	ctx = context.WithoutCancel(ctx)
	if mergeErr != nil {
		return s.abandon(ctx, reserved, mergeErr)
	}
	if err := db.flushRuns(); err != nil {
		return s.abandon(ctx, reserved, err)
	}

	// Append the merge record under the lock and keep the derived manifest.
	removed := make([]uint64, len(pick.inputs))
	for i, r := range pick.inputs {
		removed[i] = r.id
	}
	var next *state
	err = db.w.locked(ctx, func() error {
		// Name the outputs by the record and append it.
		seq := db.cur.Load().seq + 1
		for i := range outputs {
			outputs[i].id = seq*16 + uint64(i) // #nosec G115 -- few outputs.
			outputs[i].level = pick.level
		}
		var err error
		next, err = db.w.appendRecord(ctx, &record{kind: kindMerge, removed: removed, runs: outputs, mchunks: mchunks})
		return err
	})
	if err != nil {
		return s.abandon(ctx, reserved, err)
	}

	// Write the manifest and superblock, forget the inputs, free the unused
	// reservation, and release.
	if err := db.publishManifest(next, mchunks); err != nil {
		return err
	}
	db.runs.forget(removed)
	if err := db.w.free(ctx, unused); err != nil {
		return err
	}
	return s.releaseStep(ctx)
}

// mergeRuns reads the inputs through a merge of their layers, newest first,
// and writes output runs of runTarget into chunks, taking more when they run
// out, returning the runs and the chunks left unused. It checks ctx
// periodically so Close does not wait behind a long idle-priority merge.
//
// Invariant: a nil error means every layer was read to its end, so the outputs
// hold every entry of the inputs the caller then retires. A layer that failed
// reads as an ended one, so each seek and step checks for a failure.
func (s *scheduler) mergeRuns(ctx context.Context, pick mergePick, chunks []uint64, more func() (uint64, error)) ([]runMeta, []uint64, error) {
	// Open a layer per overlapping level 0 run, and group consecutive
	// key-disjoint runs of any lower level into one levelIter.
	layers := make([]layer, 0, len(pick.inputs))
	for i := 0; i < len(pick.inputs); {
		r := pick.inputs[i]
		if r.level == 0 {
			layers = append(layers, &runIter{src: s.db.runs, meta: r})
			i++
			continue
		}
		j := i + 1
		for j < len(pick.inputs) && pick.inputs[j].level == r.level {
			j++
		}
		if j-i == 1 {
			layers = append(layers, &runIter{src: s.db.runs, meta: r})
		} else {
			layers = append(layers, newLevelIter(s.db.runs, pick.inputs[i:j], false))
		}
		i = j
	}
	for _, l := range layers {
		l.seek(nil, false)
	}
	if err := layerFailure(layers); err != nil {
		return nil, nil, err
	}

	// Write entries in order into runs of runTarget each. Each run takes
	// the chunks the one before it left. A layer's entry lasts until its
	// step may reload the block it sits in, so the entry is written before
	// the step, and key holds the current key past the step. The run
	// builder copies what it keeps.
	var outputs []runMeta
	var rb *runBuilder
	var key []byte
	var steps int
	for {
		// Stop before the next key when Close cancelled the scheduler.
		if steps&63 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
		}
		steps++

		// Find the smallest key and the newest layer holding it.
		var best []byte
		var ent ientry
		for _, l := range layers {
			if !l.valid() {
				continue
			}
			if best == nil || bytes.Compare(l.key(), best) < 0 {
				best, ent = l.key(), l.entry()
			}
		}
		if best == nil {
			break
		}
		key = append(key[:0], best...)

		// Drop a tombstone at the bottom. Write the rest.
		if !ent.del || !pick.bottom {
			if rb == nil {
				rb = newRunBuilder(s.db.s, chunks, more, !s.db.opts.WritePartialPages)
			}
			if err := rb.add(key, ent.val); err != nil {
				return nil, nil, err
			}
			if rb.written+int64(len(rb.buf)) >= runTarget {
				meta, err := rb.finish()
				if err != nil {
					return nil, nil, err
				}
				outputs = append(outputs, meta)
				chunks = rb.unused()
				s.db.written.Add(rb.written)
				rb = nil
			}
		}

		// Step every layer past the key.
		for _, l := range layers {
			if l.valid() && bytes.Equal(l.key(), key) {
				l.step(false)
			}
		}
		if err := layerFailure(layers); err != nil {
			return nil, nil, err
		}
	}

	// Finish the last run unless Close cancelled the scheduler or a layer
	// ended on a failure.
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if err := layerFailure(layers); err != nil {
		return nil, nil, err
	}
	if rb != nil && rb.count != 0 {
		meta, err := rb.finish()
		if err != nil {
			return nil, nil, err
		}
		outputs = append(outputs, meta)
		chunks = rb.unused()
		s.db.written.Add(rb.written)
	}
	return outputs, chunks, nil
}

// layerFailure returns the first error a layer hit.
func layerFailure(layers []layer) error {
	for _, l := range layers {
		if err := l.failure(); err != nil {
			return err
		}
	}
	return nil
}
