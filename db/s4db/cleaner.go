package s4db

import (
	"math"
)

// cleanSlackDiv sets the slack bound: free chunks plus dead bytes stay under
// the live bytes divided by it. Tests lower the bound through cleanSlack.
var cleanSlackDiv int64 = 8

// cleanUrgentDiv sets the urgent bound, past which the cleaner skips the
// quiet gate: slack over the live bytes divided by it.
const cleanUrgentDiv = 2

// cleanBatch bounds the value bytes one cleaner commit moves.
const cleanBatch = 256 << 10

// cleanTailBatch bounds how many consecutive tail value chunks the cleaner
// evacuates and seals before markStep flushes and truncates them together.
const cleanTailBatch = 32

// cleaner decides which value chunk the scheduler's clean step evacuates,
// and holds the chunk buffer that step reads its victim into. It takes no
// lock, and reads the file only in scan.
type cleaner struct {
	// stuck holds the chunks a scan found damaged, with the seq each held
	// then, so the cleaner passes over them until a commit writes them again.
	stuck map[uint64]uint64
	// missed is the victim key of the last table a step found no victim in.
	// The cleaner is not due again until the key changes, so a due cleaner
	// with nothing to take does not walk the table on every wake.
	missed victimKey
	// buf is the chunk read buffer, reused by every step and dropped when a
	// step finds no victim. Nothing a step publishes may refer into it: the
	// move commit copies its keys and inline values out (record.own), so the
	// cleaner holds one chunk however much it has moved.
	buf []byte
}

// victimKey records what decides whether a table holds a victim: the manifest
// version, the open chunks, the count of value chunks, and for the top victim
// the file end and the count of free chunks. A victim appears when a chunk
// closes, a run or manifest changes, a value chunk comes or goes, or a release
// step frees chunks below the top. A stuck chunk a commit rewrites waits for
// one of those.
type victimKey struct {
	// version is the manifest version.
	version uint64
	// hot and cold are the open value chunks.
	hot, cold uint64
	// end is the table's end.
	end uint64
	// values, free, and pending count the value, free, and pending chunks.
	values, free, pending int64
}

// victimKeyOf returns the victim key of m.
func victimKeyOf(m *manifest) victimKey {
	t := m.table
	return victimKey{
		version: m.version,
		hot:     m.hot,
		cold:    m.cold,
		end:     t.end(),
		values:  t.count(chunkValue),
		free:    t.count(chunkFree),
		pending: t.count(chunkPending),
	}
}

// slack returns the live bytes and the slack: free chunks plus dead bytes in
// value chunks, from the table's tally.
func (m *manifest) slack() (live, slack int64) {
	t := m.table
	return t.live, t.count(chunkFree)*chunkSize + t.used - t.live
}

// due reports whether a step is due, and whether it is urgent: the slack
// passed its bound, or a value chunk sits at the top of a file with free
// chunks below it.
func (c *cleaner) due(m *manifest) (urgent, ok bool) {
	// A table a step found no victim in waits for its key to change.
	if c.missed == victimKeyOf(m) {
		return false, false
	}

	// The slack bounds first, then the top of the file.
	live, slack := m.slack()
	if slack > live/cleanUrgentDiv && slack >= chunkSize {
		return true, true
	}
	if slack > live/cleanSlackDiv && slack >= chunkSize {
		return false, true
	}
	_, top := c.topVictim(m)
	return false, top
}

// topVictim returns the highest value chunk at the file's tail (walking past up
// to cleanTailBatch trailing pending chunks already sealed for truncation) when
// free chunks sit strictly below it and a scan has not found it stuck. The
// chunk may be open: a commit opened it while the chunks below were pending,
// and moving out of it or sealing it closes it, else an idle file could never
// shrink below it.
func (c *cleaner) topVictim(m *manifest) (uint64, bool) {
	t := m.table
	end := t.end()
	if end <= firstChunk || t.count(chunkFree) == 0 {
		return 0, false
	}
	ch := end - 1
	for pending := 0; ch > firstChunk && t.get(ch).kind == chunkPending; ch-- {
		pending++
		if pending >= cleanTailBatch {
			return 0, false
		}
	}
	e := t.get(ch)
	if e.kind != chunkValue || t.countFreeBelow(1, ch) == 0 {
		return 0, false
	}
	if seq, stuck := c.stuck[ch]; stuck && seq == e.seq {
		return 0, false
	}
	return ch, true
}

// victim chooses the chunk to clean: the top value chunk when free chunks sit
// below it, else the closed value chunk with the best cost-benefit over its
// dead fraction and age, never the open chunks or a stuck chunk.
func (c *cleaner) victim(m *manifest) (uint64, bool) {
	// The top of the file first.
	if top, ok := c.topVictim(m); ok {
		return top, true
	}

	// Cost-benefit, Sprite LFS's (1 - u) * age / (1 + u), with age as the
	// records since the chunk was last written.
	best, bestScore := uint64(0), -1.0
	now := float64(m.version)
	for ch, e := range m.table.all() {
		if e.kind != chunkValue || ch == m.hot || ch == m.cold || e.used == 0 {
			continue
		}
		if seq, stuck := c.stuck[ch]; stuck && seq == e.seq {
			continue
		}
		u := float64(e.live) / float64(e.used)
		score := (1 - u) * math.Max(now-float64(e.seq), 1) / (1 + u)
		if e.live == 0 {
			score = math.Inf(1)
		}
		if score > bestScore {
			best, bestScore = ch, score
		}
	}
	return best, bestScore > 0
}

// choose returns the victim of m, or reports none. With none, the cleaner
// waits for the victim key to change and drops its buffer.
func (c *cleaner) choose(m *manifest) (uint64, bool) {
	victim, ok := c.victim(m)
	if !ok {
		c.missed = victimKeyOf(m)
		c.buf = nil
	}
	return victim, ok
}

// scan reads victim from s into the chunk buffer and parses its value
// entries, which refer into the buffer until the next scan overwrites it. A
// short read parses what it got.
func (c *cleaner) scan(s storage, victim uint64) ([]valueEntry, error) {
	if c.buf == nil {
		c.buf = make([]byte, chunkSize)
	}
	n, err := s.ReadAt(c.buf, fileOff(chunkStart(victim)))
	if err != nil && n == 0 {
		return nil, err
	}
	return parseValueEntries(c.buf[:n], chunkStart(victim)), nil
}

// batch splits off the first changes up to cleanBatch bytes.
func (c *cleaner) batch(live []tentry) (batch, rest []tentry) {
	n, bytes := 0, 0
	for n < len(live) && (n == 0 || bytes+len(live[n].data) <= cleanBatch) {
		bytes += len(live[n].data)
		n++
	}
	return live[:n], live[n:]
}

// remember marks a chunk stuck at its current seq.
func (c *cleaner) remember(victim, seq uint64) {
	if c.stuck == nil {
		c.stuck = make(map[uint64]uint64)
	}
	c.stuck[victim] = seq
}
