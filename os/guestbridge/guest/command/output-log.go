package guest_command

// maxOutputBytes is how much of a command's latest output the log keeps.
const maxOutputBytes = 512 << 10

// outputLog keeps the latest maxOutputBytes of a command's output, addressed by
// position in the whole output. It is not safe for concurrent use.
type outputLog struct {
	// ring holds the kept bytes. It grows by append until it is full.
	ring []byte
	// next is the ring index the next byte overwrites once ring is full, which
	// is also the index of the oldest kept byte.
	next int
	// total counts every byte written.
	total uint64
}

// write appends p. It allocates only until the ring is full.
func (l *outputLog) write(p []byte) {
	// Keep only the last window of a write larger than the ring.
	l.total += uint64(len(p))
	if len(p) >= maxOutputBytes {
		l.ring = append(l.ring[:0], p[len(p)-maxOutputBytes:]...)
		l.next = 0
		return
	}

	// Grow the ring to its limit, then overwrite the oldest bytes.
	if grow := min(maxOutputBytes-len(l.ring), len(p)); grow > 0 {
		l.ring = append(l.ring, p[:grow]...)
		p = p[grow:]
	}
	for len(p) != 0 {
		n := copy(l.ring[l.next:], p)
		l.next = (l.next + n) % len(l.ring)
		p = p[n:]
	}
}

// read copies up to limit kept bytes from offset. It returns the position of
// the first returned byte, which is past offset when the log no longer keeps
// the bytes there. An offset at the end of the output returns no bytes.
func (l *outputLog) read(offset uint64, limit int) (uint64, []byte) {
	// Start at the oldest kept byte when offset is older.
	offset = max(offset, l.total-uint64(len(l.ring)))
	if offset >= l.total {
		return l.total, nil
	}

	// Copy the range, which wraps past the ring's end at most once.
	skip := len(l.ring) - int(l.total-offset) //nolint:gosec // at most len(l.ring)
	out := make([]byte, min(limit, len(l.ring)-skip))
	start := (l.next + skip) % len(l.ring)
	n := copy(out, l.ring[start:])
	copy(out[n:], l.ring)
	return offset, out
}
