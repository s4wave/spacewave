// Package logindex is an ordered key-value index on a storage Device that
// keeps the whole table in memory and writes it as a log.
//
// A commit flushes the device's earlier writes and then appends one record to
// the current log file with a flush. On a device.AtomicFlusher the record's
// flush covers the earlier writes, so the first flush is skipped. An ordered
// commit appends its record without either flush. Recovery replays records
// only while their sequence continues, so a crash loses at most a suffix of
// the ordered commits. A checkpoint writes the table to a checkpoint file and
// then a manifest selecting that checkpoint and the first log file written
// after the checkpoint, and removes the files the manifest no longer selects.
// Recovery loads the manifest's checkpoint and replays the later log records
// in sequence order.
//
// The table is a memtable, whose snapshots serve read transactions without
// locks.
package logindex

import (
	"context"
	"hash/crc32"
	"slices"
	"sync"

	"github.com/aperturerobotics/util/conc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/volume/device"
	"github.com/s4wave/spacewave/db/volume/memtable"
)

// defaultCheckpointBytes is the log length that starts a checkpoint by
// default.
const defaultCheckpointBytes = 4 << 20

// checkpointChunk is the length of each checkpoint write.
const checkpointChunk = 1 << 20

// Index is the log-structured index.
type Index struct {
	// Table serves the transactions.
	*memtable.Table

	// ctx bounds background checkpoints.
	ctx context.Context
	// dev holds the index files.
	dev device.Device
	// atomicFlush is set when each device flush is atomic, so the barrier
	// before a record is unnecessary.
	atomicFlush bool
	// opts holds the options with defaults applied.
	opts Options
	// checkpoints runs the background checkpoint, and Close waits for it to
	// go idle.
	checkpoints *conc.ConcurrentQueue

	// mtx guards the fields below.
	mtx sync.Mutex
	// durable is the highest log sequence covered by a device flush.
	durable uint64
	// seq is the sequence of the last committed record.
	seq uint64
	// log is the number of the log file taking records.
	log uint64
	// logSize is the length of the log file taking records.
	logSize int64
	// err fails every later commit once a log write or a flush fails, as stop
	// describes.
	err error
	// man is the last written manifest.
	man manifest
	// checkpointing is set while a checkpoint runs.
	checkpointing bool
	// checkpointErr is the error of the last failed background checkpoint.
	checkpointErr error
}

// Open recovers the index from dev, creating it when dev has none. ctx
// bounds the index's background checkpoints until Close.
func Open(ctx context.Context, dev device.Device, opts Options) (*Index, error) {
	// Apply the default checkpoint size and create the index and its table.
	if opts.CheckpointBytes <= 0 {
		opts.CheckpointBytes = defaultCheckpointBytes
	}
	af, ok := dev.(device.AtomicFlusher)
	i := &Index{
		ctx:         ctx,
		dev:         dev,
		opts:        opts,
		atomicFlush: ok && af.FlushesAtomically(),
		checkpoints: conc.NewConcurrentQueue(0),
	}
	i.Table = memtable.New(i.commit)

	// Find the manifest and the files.
	files, err := dev.List(ctx)
	if err != nil {
		return nil, err
	}
	sizes := make(map[string]int64, len(files))
	for _, f := range files {
		sizes[f.Name] = f.Size
	}
	i.man, err = readManifest(ctx, dev, sizes[manifestName])
	if err != nil {
		return nil, err
	}

	// Load the checkpoint and replay the later logs in order.
	i.seq = i.man.seq
	if i.man.checkpoint != 0 {
		if err := i.loadCheckpoint(ctx); err != nil {
			return nil, err
		}
	}
	var logs []uint64
	for _, f := range files {
		if n, ok := parseFile(logPrefix, f.Name); ok && n >= i.man.log {
			logs = append(logs, n)
		}
	}
	slices.Sort(logs)
	for _, n := range logs {
		if err := i.replayLog(ctx, n, sizes[fileName(logPrefix, n)]); err != nil {
			return nil, err
		}
	}

	// Take records in a new log file, since an existing one may end torn.
	i.log = i.man.log
	if len(logs) != 0 {
		i.log = logs[len(logs)-1] + 1
	}

	// Remove the files no manifest selects.
	var stale []string
	for _, f := range files {
		if n, ok := parseFile(checkpointPrefix, f.Name); ok && n != i.man.checkpoint {
			stale = append(stale, f.Name)
		}
		if n, ok := parseFile(logPrefix, f.Name); ok && n < i.man.log {
			stale = append(stale, f.Name)
		}
	}
	if len(stale) != 0 {
		if err := dev.Remove(ctx, stale); err != nil {
			return nil, err
		}
	}
	return i, nil
}

// readManifest returns the valid manifest slot with the highest generation,
// or the empty index's manifest when there is none.
func readManifest(ctx context.Context, dev device.Device, size int64) (manifest, error) {
	// Read both slots and keep the valid one with the highest generation.
	best := manifest{log: 1}
	for slot := range int64(2) {
		off := slot * slotSpacing
		if size < off+slotSize {
			continue
		}
		b := make([]byte, slotSize)
		if err := dev.Read(ctx, []device.Read{{Name: manifestName, Offset: off, Data: b}}); err != nil {
			return manifest{}, errors.Wrap(err, "read manifest")
		}
		if m, ok := unmarshalManifest(b); ok && m.gen > best.gen {
			best = m
		}
	}
	return best, nil
}

// loadCheckpoint loads the manifest's checkpoint into the table. The entries
// alias the file buffer.
func (i *Index) loadCheckpoint(ctx context.Context) error {
	// Read the checkpoint file and verify its checksum.
	b := make([]byte, i.man.checkpointLen)
	name := fileName(checkpointPrefix, i.man.checkpoint)
	if err := i.dev.Read(ctx, []device.Read{{Name: name, Offset: 0, Data: b}}); err != nil {
		return errors.Wrap(err, "read checkpoint")
	}
	if crc32.Checksum(b, castagnoli) != i.man.checkpointSum {
		return errors.New("checkpoint checksum mismatch")
	}

	// Load each length-prefixed key and value into the table.
	for len(b) != 0 {
		key, rest, err := readBytes(b)
		if err != nil {
			return err
		}
		value, rest, err := readBytes(rest)
		if err != nil {
			return err
		}
		i.Load(key, value)
		b = rest
	}
	return nil
}

// replayLog applies the records of log file n that continue the sequence,
// stopping at the first torn or absent record.
func (i *Index) replayLog(ctx context.Context, n uint64, size int64) error {
	// Read the whole log file into memory.
	b := make([]byte, size)
	if err := i.dev.Read(ctx, []device.Read{{Name: fileName(logPrefix, n), Offset: 0, Data: b}}); err != nil {
		return errors.Wrap(err, "read log")
	}

	// Apply each record that continues the sequence until one does not.
	for {
		seq, ops, l, ok := readRecord(b)
		if !ok || seq != i.seq+1 {
			return nil
		}
		i.Apply(ops)
		i.seq = seq
		b = b[l:]
	}
}

// commit appends ops as one log record and starts a checkpoint of next when
// the log is long enough. Unless ordered is set, the record is flushed, after
// a flush barrier when the device's flushes are not atomic.
func (i *Index) commit(ctx context.Context, next memtable.Snapshot, ops []memtable.Op, ordered bool) error {
	// Reserve the next sequence and log position under the index lock.
	i.mtx.Lock()
	seq, log, off, err := i.seq+1, i.log, i.logSize, i.err
	i.mtx.Unlock()
	if err != nil {
		return err
	}

	// Flush the earlier writes on the device, which the record may reference,
	// so a crash during the record's own flush never keeps the record without
	// them. The barrier costs nothing on a device with no unflushed writes, and
	// an atomic flush of the record keeps them without it. A failed barrier may
	// have lost an earlier ordered record, and recovery stops at the gap, so it
	// stops the index as a failed Sync does.
	if !ordered && !i.atomicFlush {
		if err := i.dev.Write(ctx, nil, true); err != nil {
			return i.stop(ctx, errors.Wrap(err, "flush before log"))
		}
	}

	// Write the record.
	rec := appendRecord(nil, seq, ops)
	w := device.Write{Name: fileName(logPrefix, log), Offset: off, Data: rec}
	if err := i.dev.Write(ctx, []device.Write{w}, !ordered); err != nil {
		return i.stop(ctx, errors.Wrap(err, "write log"))
	}

	// Advance the log and record this commit's durability position.
	i.mtx.Lock()
	i.seq = seq
	if !ordered {
		i.durable = max(i.durable, seq)
	}
	kvtx.RecordDurability(ctx, kvtx.NewDurabilityPosition(func(ctx context.Context) error { return i.waitDurableAt(ctx, seq) }))

	// Decide on a checkpoint.
	i.logSize += int64(len(rec))
	start := !i.checkpointing && i.logSize > max(i.opts.CheckpointBytes, int64(i.man.checkpointLen/2)) //nolint:gosec
	if start {
		// Later records go to a new log, which the checkpoint's manifest
		// selects as the first to replay.
		i.checkpointing = true
		i.log++
		i.logSize = 0
	}
	log = i.log
	i.mtx.Unlock()

	// Return without a checkpoint when this commit did not start one.
	if !start {
		return nil
	}

	// Checkpoint the table the commit publishes.
	if i.opts.Foreground {
		return i.checkpoint(ctx, next, seq, log)
	}
	i.checkpoints.Enqueue(func() {
		err := i.checkpoint(i.ctx, next, seq, log)
		if err != nil {
			i.mtx.Lock()
			i.checkpointErr = err
			i.mtx.Unlock()
		}
	})
	return nil
}

// checkpoint writes table, which holds every record through seq, as
// checkpoint number log, then a manifest selecting that checkpoint with log
// as the first log to replay, and removes the files that manifest replaces.
func (i *Index) checkpoint(ctx context.Context, table memtable.Snapshot, seq, log uint64) error {
	// Clear the checkpointing flag when the checkpoint finishes.
	defer func() {
		i.mtx.Lock()
		i.checkpointing = false
		i.mtx.Unlock()
	}()

	// Write the checkpoint in chunks, flushing the last.
	name := fileName(checkpointPrefix, log)
	sum := crc32.New(castagnoli)
	var off int64
	var buf []byte

	// Write one chunk and advance the checksum and offset.
	flushChunk := func(flush bool) error {
		// Checksum the chunk and write it at the current offset.
		_, _ = sum.Write(buf)
		w := device.Write{Name: name, Offset: off, Data: buf}
		if err := i.dev.Write(ctx, []device.Write{w}, flush); err != nil {
			return errors.Wrap(err, "write checkpoint")
		}
		off += int64(len(buf))
		buf = buf[:0]
		return nil
	}

	// Stream the table's entries into chunked checkpoint writes.
	var err error
	table.Scan(func(key, value []byte) bool {
		buf = appendBytes(buf, key)
		buf = appendBytes(buf, value)
		if len(buf) >= checkpointChunk {
			err = flushChunk(false)
		}
		return err == nil
	})
	if err != nil {
		return err
	}
	if err := flushChunk(true); err != nil {
		return err
	}

	// Write the manifest into the slot the previous one does not hold.
	i.mtx.Lock()
	prev := i.man
	i.mtx.Unlock()

	// Encode the new manifest and write it to the free slot.
	m := manifest{
		gen:           prev.gen + 1,
		checkpoint:    log,
		checkpointLen: uint64(off), //nolint:gosec
		checkpointSum: sum.Sum32(),
		seq:           seq,
		log:           log,
	}
	slot := int64(m.gen%2) * slotSpacing //nolint:gosec
	w := device.Write{Name: manifestName, Offset: slot, Data: m.marshal()}
	if err := i.dev.Write(ctx, []device.Write{w}, true); err != nil {
		return errors.Wrap(err, "write manifest")
	}

	// Retain the written manifest under the index lock.
	i.mtx.Lock()
	i.man = m
	i.mtx.Unlock()

	// Remove the replaced checkpoint and logs.
	var stale []string
	if prev.checkpoint != 0 {
		stale = append(stale, fileName(checkpointPrefix, prev.checkpoint))
	}
	for n := prev.log; n < log; n++ {
		stale = append(stale, fileName(logPrefix, n))
	}
	if err := i.dev.Remove(ctx, stale); err != nil {
		return errors.Wrap(err, "remove replaced files")
	}
	return nil
}

// stop fails every later commit with err, a failed device write, and returns
// err. The log may then end in a torn or lost record, and recovery drops every
// record after it.
//
// An error of ctx itself stops only its caller. The device lost nothing, and the
// next record takes the same sequence and offset, so it replaces whatever a
// cancelled write left there.
func (i *Index) stop(ctx context.Context, err error) error {
	// Leave the index writable when only the caller ended.
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
		return err
	}

	// Fail the later commits.
	i.mtx.Lock()
	i.err = err
	i.mtx.Unlock()
	return err
}

// Sync makes every completed ordered commit durable with one device flush.
func (i *Index) Sync(ctx context.Context) error {
	// A failed log write may have torn the log, so nothing more is durable.
	i.mtx.Lock()
	err, position := i.err, i.seq
	i.mtx.Unlock()
	if err != nil {
		return err
	}

	// An empty flushing write returns once every earlier write is durable. A
	// failed flush may have lost written data, so it stops the index.
	if err := i.dev.Write(ctx, nil, true); err != nil {
		return i.stop(ctx, err)
	}
	i.mtx.Lock()
	i.durable = max(i.durable, position)
	i.mtx.Unlock()
	return nil
}

// WaitDurable makes every completed ordered commit durable. The index has no
// background flush to wait for, so it flushes the device as Sync does.
func (i *Index) WaitDurable(ctx context.Context) error {
	return i.Sync(ctx)
}

// Close waits for a running checkpoint and returns the error of the last
// failed background checkpoint.
func (i *Index) Close() error {
	_ = i.checkpoints.WaitIdle(context.Background(), nil)
	i.mtx.Lock()
	defer i.mtx.Unlock()
	return i.checkpointErr
}

// CaptureDurability returns the current log prefix. This device-backed owner
// flushes on demand because it has no background flusher; an already durable
// captured prefix never waits for or flushes later commits.
func (i *Index) CaptureDurability() kvtx.DurabilityPosition {
	i.mtx.Lock()
	position := i.seq
	i.mtx.Unlock()
	return kvtx.NewDurabilityPosition(func(ctx context.Context) error { return i.waitDurableAt(ctx, position) })
}

// waitDurableAt flushes only when position has not already become durable.
func (i *Index) waitDurableAt(ctx context.Context, position uint64) error {
	// Return at once when an earlier flush covered the position.
	i.mtx.Lock()
	covered := i.durable >= position
	i.mtx.Unlock()
	if covered {
		return nil
	}
	return i.Sync(ctx)
}

// _ is a type assertion
var _ kvtx.OrderedCommitStore = (*Index)(nil)
