package kvtx

import (
	"context"
	"errors"
	"slices"
	"time"

	timestamppb "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/volume"
)

// HealthSizesFn measures a volume's storage and chooses its disk reserve.
type HealthSizesFn func(ctx context.Context) (HealthSizes, error)

// healthPoll is how often the size measurement retries a failed measurement and
// checks the age of the last measurement.
const healthPoll = time.Second

// healthMaxAge is the age past which measured sizes are measured again,
// however little the volume wrote, since other processes use the disk too.
const healthMaxAge = 30 * time.Second

// healthHeadroomDivisor sets how much of the free disk the volume's own writes
// may use before the sizes are measured again: one part in this many.
const healthHeadroomDivisor = 8

// healthMinWrite is the least the volume writes between measurements, so a
// nearly full disk is not measured on every write.
const healthMinWrite = 1 << 20

// reserveMarginDivisor sets the free disk above the reserve that a volume in
// the reserve state needs to admit writes again: one part in this many of the
// reserve, so a volume at the edge does not flap.
const reserveMarginDivisor = 4

// healthState is the collection phase and the measured sizes of a volume,
// guarded by the volume's healthBcast.
type healthState struct {
	// phase is the collection step the volume is in.
	phase volume.VolumeGCPhase
	// phaseStart is when the volume entered phase.
	phaseStart time.Time
	// sizesAt is when the sizes were measured, zero before the first.
	sizesAt time.Time
	// sizes is the last measurement.
	sizes HealthSizes
	// reserve records that free disk fell below the reserve and has not
	// passed the reserve and its margin since.
	reserve bool
	// corruptReads counts the reads whose stored bytes did not hash to their
	// ref.
	corruptReads uint64
	// corruptRefs holds the first corruptRefsMax distinct refs those reads
	// found.
	corruptRefs []string
}

// corruptRefsMax bounds the corrupt refs the health snapshot lists.
const corruptRefsMax = 16

// SetHealthSizes starts measuring the storage with fn and reports the
// measurements in the health snapshot. It measures once at once, then when the
// volume's written bytes pass a fraction of the free disk above the reserve,
// when a collection may have freed space, and at least every 30 seconds. Each
// measurement moves the write state, which the new-data entry points read. It
// is called once, before the volume is shared, and Close stops it.
func (v *Volume) SetHealthSizes(fn HealthSizesFn) {
	// Start the measurement under a context Close cancels.
	ctx, cancel := context.WithCancel(context.Background())
	v.healthSizes = fn
	v.healthWake = make(chan struct{}, 1)
	v.healthCancel = cancel
	v.healthDone = make(chan struct{})
	go v.runHealthSizes(ctx)
}

// GetHealthSnapshotWithWait returns the volume's health and a channel that
// closes when its collection phase or measured sizes change. The publication
// occupancy and the counts of blocks observed not held are read with the
// snapshot. Their changes alone do not close the channel, so a write wakes no
// watcher.
func (v *Volume) GetHealthSnapshotWithWait() (*volume.VolumeHealth, <-chan struct{}) {
	// Copy the state and subscribe to its next change.
	locked := v.healthBcast.Lock()
	st := v.health
	waitCh := locked.WaitCh()
	locked.Unlock()

	// Build the snapshot.
	h := &volume.VolumeHealth{
		VolumeId:     v.GetID(),
		GcPhase:      st.phase,
		GcPhaseStart: timestamppb.New(st.phaseStart),
		WriteState:   volume.VolumeWriteState_VOLUME_WRITE_STATE_WRITABLE,

		NotHeldRootBlocks:  v.notHeld[block_gc.NotHeldRoot].Load(),
		NotHeldChildBlocks: v.notHeld[block_gc.NotHeldChild].Load(),
		NotHeldPutBlocks:   v.notHeld[block_gc.NotHeldPut].Load(),
	}
	if st.reserve {
		h.WriteState = volume.VolumeWriteState_VOLUME_WRITE_STATE_RESERVE
	}
	h.CorruptReads = st.corruptReads
	h.CorruptRefs = slices.Clone(st.corruptRefs)
	if !st.sizesAt.IsZero() {
		h.SizesKnown = true
		h.SizesAt = timestamppb.New(st.sizesAt)
		h.FileBytes, h.LiveValueBytes = st.sizes.FileBytes, st.sizes.LiveValueBytes
		h.FreeDiskBytes, h.ReserveBytes = st.sizes.FreeDiskBytes, st.sizes.ReserveBytes
	}
	return h, waitCh
}

// noteCorrupt identifies this volume in a read's corrupt error and counts the
// read in the health snapshot, returning err. The stored bytes are left as they
// are.
func (v *Volume) noteCorrupt(err error) error {
	// Identify the volume in the error.
	var corrupt *block.CorruptError
	if !errors.As(err, &corrupt) {
		return err
	}
	if corrupt.StoreID == "" {
		corrupt.StoreID = v.GetID()
	}

	// Count the read and list its ref while there is room.
	ref := corrupt.Ref.MarshalString()
	locked := v.healthBcast.Lock()
	v.health.corruptReads++
	if len(v.health.corruptRefs) < corruptRefsMax && !slices.Contains(v.health.corruptRefs, ref) {
		v.health.corruptRefs = append(v.health.corruptRefs, ref)
	}
	locked.Broadcast()
	locked.Unlock()
	return err
}

// enterGCPhase moves the volume to phase and returns the function that moves
// it back to the phase it left, for the caller to defer.
func (v *Volume) enterGCPhase(phase volume.VolumeGCPhase) func() {
	prev := v.setGCPhase(phase)
	return func() { v.setGCPhase(prev) }
}

// setGCPhase moves the volume to phase, restarting the time in phase when the
// phase changes, and returns the phase it left.
func (v *Volume) setGCPhase(phase volume.VolumeGCPhase) volume.VolumeGCPhase {
	// Update the phase and wake watchers when it changes.
	locked := v.healthBcast.Lock()
	prev := v.health.phase
	if prev != phase {
		v.health.phase, v.health.phaseStart = phase, time.Now()
		locked.Broadcast()
	}
	locked.Unlock()
	return prev
}

// wakeHealthSizes asks the size measurement to run soon, without waiting.
func (v *Volume) wakeHealthSizes() {
	if v.healthWake == nil {
		return
	}
	select {
	case v.healthWake <- struct{}{}:
	default:
	}
}

// runHealthSizes measures the storage when a measurement is due, until ctx
// ends: at once, on a wake, when the sizes are old, and on each poll in the
// reserve state or after a failure. A failed measurement keeps the last sizes
// and is retried on the next poll.
func (v *Volume) runHealthSizes(ctx context.Context) {
	// Measure immediately, then sleep until the next due time or a wake.
	defer close(v.healthDone)
	timer := time.NewTimer(healthMaxAge) //gostyle:timer external the filesystem offers no size watch
	defer timer.Stop()
	var measuredAt time.Time
	due := true
	lastOK := false
	for {
		// Measure when due, in the reserve state, retrying a failure, or past
		// healthMaxAge, counting the writes from before the measurement toward
		// the next.
		if due || v.reserved.Load() || !lastOK || time.Since(measuredAt) >= healthMaxAge {
			written := v.writtenBytes.Load()
			if sizes, ok := v.measureHealthSizes(ctx); ok {
				measuredAt = time.Now()
				v.healthDueAt.Store(written + healthDueBytes(sizes))
				lastOK = true
			} else {
				lastOK = false
			}
		}

		// Arm healthPoll while in reserve or retrying a failed measurement,
		// and the remaining healthMaxAge otherwise.
		wait := healthMaxAge
		if v.reserved.Load() || !lastOK {
			wait = healthPoll
		} else if age := time.Since(measuredAt); age < healthMaxAge {
			wait = healthMaxAge - age
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)

		// Wait for the next scheduled measurement or a wake.
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			due = false
		case <-v.healthWake:
			due = true
		}
	}
}

// healthDueBytes returns how much the volume may write after a measurement of
// sizes before it measures again. Writes count against the free disk above
// the reserve, so a volume nearing the reserve measures more often.
func healthDueBytes(sizes HealthSizes) uint64 {
	headroom := sizes.FreeDiskBytes - min(sizes.ReserveBytes, sizes.FreeDiskBytes)
	return max(headroom/healthHeadroomDivisor, healthMinWrite)
}

// noteWritten counts n bytes of new data the volume admitted or committed,
// and wakes the size measurement once the count passes the mark the last
// measurement set, so a fast writer is measured before it passes the reserve.
func (v *Volume) noteWritten(n uint64) {
	if v.writtenBytes.Add(n) >= v.healthDueAt.Load() {
		v.wakeHealthSizes()
	}
}

// measureHealthSizes measures the storage, moves the write state and
// publishes both, returning the sizes and whether the measurement succeeded.
func (v *Volume) measureHealthSizes(ctx context.Context) (HealthSizes, bool) {
	// Measure, keeping the last sizes on a failure.
	sizes, err := v.healthSizes(ctx)
	if err != nil {
		return HealthSizes{}, false
	}

	// Publish the sizes and the write state they select, setting the gate
	// under the same lock so the snapshot and the gate agree.
	locked := v.healthBcast.Lock()
	v.health.sizesAt, v.health.sizes = time.Now(), sizes
	v.health.reserve = inReserve(sizes, v.health.reserve)
	v.reserved.Store(v.health.reserve)
	locked.Broadcast()
	locked.Unlock()
	return sizes, true
}

// inReserve reports whether a volume measuring sizes is in the reserve state,
// given whether it was. It enters below the reserve and leaves above the
// reserve and its margin.
func inReserve(sizes HealthSizes, was bool) bool {
	limit := sizes.ReserveBytes
	if was {
		limit += sizes.ReserveBytes / reserveMarginDivisor
	}
	return sizes.ReserveBytes != 0 && sizes.FreeDiskBytes < limit
}

// checkReserve refuses a new write of size bytes with volume.ErrReserve while
// the volume is in the reserve state, unless volume.WithReserveExempt marked
// ctx. It counts the bytes it admits toward the next size measurement. A
// publication passes zero, since the publication writer counts its commits.
func (v *Volume) checkReserve(ctx context.Context, size int) error {
	if v.reserved.Load() && !volume.ReserveExempt(ctx) {
		return volume.ErrReserve
	}
	if size != 0 {
		v.noteWritten(uint64(size)) // #nosec G115 -- a length is not negative.
	}
	return nil
}

// gateBytes returns the n bytes a put counts at its reserve check: none on a
// Volume that keeps liveness, whose putEntries counts them when it stores.
func (v *Volume) gateBytes(n int) int {
	if v.HoldsRoots() {
		return 0
	}
	return n
}

// batchBytes returns the length of the data entries write.
func batchBytes(entries []*block.PutBatchEntry) int {
	var n int
	for _, e := range entries {
		n += len(e.Data)
	}
	return n
}

// onlyTombstones reports whether every entry deletes its block.
func onlyTombstones(entries []*block.PutBatchEntry) bool {
	for _, e := range entries {
		if !e.Tombstone {
			return false
		}
	}
	return true
}

// _ is a type assertion
var _ volume.HealthWatcher = (*Volume)(nil)
