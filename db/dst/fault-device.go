package dst

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"

	"github.com/s4wave/spacewave/db/volume/device"
)

// ErrNoSpace reports an injected ENOSPC disk-full fault on a device mutation.
var ErrNoSpace = errors.New("dst injected ENOSPC: no space left on device")

// ErrFsyncDropped reports an injected flush failure after partial volatile writes.
var ErrFsyncDropped = errors.New("dst injected fsync error: durable flush failed")

// FaultDevice wraps device.Memory to inject deterministic ENOSPC errors,
// torn partial write prefixes, failed fsync flushes, CrashAfter stops, and
// sector-tearing PowerLoss images using its own isolated PRNG.
//
// Empty Barrier() calls (len(writes) == 0) pass through without consuming
// data-tearing fault countdowns so armed ENOSPC, fsync-drop, and crash faults
// strike real data-bearing Sync/Write calls and exercise torn-write recovery.
type FaultDevice struct {
	mem *device.Memory

	mtx            sync.Mutex
	rng            *rand.Rand
	noSpaceAfter   int
	noSpaceTear    bool
	fsyncDropAfter int
	fsyncDropTear  bool
	crashDataAfter int
	crashed        bool
	stats          FaultStats
}

// NewFaultDevice builds a FaultDevice backed by a fresh device.Memory and its
// own isolated deterministic PRNG seeded from (seedLo, seedHi).
func NewFaultDevice(seedLo, seedHi uint64) *FaultDevice {
	return &FaultDevice{
		mem:            device.NewMemory(),
		rng:            rand.New(rand.NewPCG(seedLo, seedHi)), // #nosec G404 -- deterministic simulation PRNG
		noSpaceAfter:   -1,
		fsyncDropAfter: -1,
		crashDataAfter: -1,
	}
}

// ArmNoSpace injects ErrNoSpace after n further data-bearing Write/Truncate
// calls succeed. When tear is true, the failing Write leaves a random partial
// byte prefix in the unflushed pending buffer before returning ErrNoSpace.
func (d *FaultDevice) ArmNoSpace(n int, tear bool) {
	d.mtx.Lock()
	d.noSpaceAfter = n
	d.noSpaceTear = tear
	d.mtx.Unlock()
}

// ArmFsyncDrop injects ErrFsyncDropped after n further data-bearing flushing
// Write calls. When tear is true, a partial subset of writes is applied without
// flush before returning ErrFsyncDropped.
func (d *FaultDevice) ArmFsyncDrop(n int, tear bool) {
	d.mtx.Lock()
	d.fsyncDropAfter = n
	d.fsyncDropTear = tear
	d.mtx.Unlock()
}

// CrashAfter crashes the device on the (n+1)-th data-bearing mutating call,
// applying a torn unflushed prefix before failing with device.ErrCrashed.
func (d *FaultDevice) CrashAfter(n int) {
	d.mtx.Lock()
	d.crashDataAfter = n
	d.mtx.Unlock()
}

// ForceCrashNow immediately marks the device crashed so closing an s4db handle
// before PowerLoss fails with device.ErrCrashed instead of flushing pending
// ordered writes durably.
func (d *FaultDevice) ForceCrashNow() {
	// Mark both FaultDevice and the backing Memory device crashed.
	d.mtx.Lock()
	d.crashed = true
	d.mtx.Unlock()
	d.mem.CrashAfter(0)
}

// DisarmFaults clears any armed ENOSPC, fsync-drop, or crash triggers so
// subsequent operations proceed cleanly.
func (d *FaultDevice) DisarmFaults() {
	// Clear custom fault counters under the device lock.
	d.mtx.Lock()
	d.noSpaceAfter = -1
	d.fsyncDropAfter = -1
	d.crashDataAfter = -1
	d.crashed = false
	d.mtx.Unlock()

	// Disable any pending CrashAfter trigger on the backing memory device.
	d.mem.CrashAfter(-1)
}

// PowerLoss reconstructs a crash image from durable flushed data plus a random
// surviving/sector-torn subset of unflushed pending mutations, then clears all
// armed faults so recovery can reopen cleanly.
func (d *FaultDevice) PowerLoss(rng *rand.Rand) {
	// Reset armed fault triggers and increment the power-loss counter under lock.
	d.mtx.Lock()
	d.noSpaceAfter = -1
	d.fsyncDropAfter = -1
	d.crashDataAfter = -1
	d.crashed = false
	d.stats.PowerLosses++

	// Choose the caller's RNG or fall back to the device's isolated RNG.
	useRNG := rng
	if useRNG == nil {
		useRNG = d.rng
	}
	d.mtx.Unlock()

	// Apply power-loss sector tearing on the underlying memory device.
	d.mem.PowerLoss(useRNG)
}

// Stats returns a snapshot of the device's mutation and fault counters.
func (d *FaultDevice) Stats() FaultStats {
	d.mtx.Lock()
	defer d.mtx.Unlock()
	return d.stats
}

// Write applies writes to the underlying memory device, injecting armed ENOSPC,
// fsync-drop, or crash faults with torn prefixes on data-bearing calls.
func (d *FaultDevice) Write(ctx context.Context, writes []device.Write, flush bool) error {
	// Decide under lock whether this Write trips an armed fault.
	tornWrites, faultErr := d.decideWriteFault(writes, flush)
	if faultErr != nil {
		if len(tornWrites) > 0 {
			_ = d.mem.Write(ctx, tornWrites, false)
		}
		if errors.Is(faultErr, device.ErrCrashed) {
			d.mem.CrashAfter(0)
		}
		return faultErr
	}

	// Forward normal writes to the underlying memory device and record crashes.
	err := d.mem.Write(ctx, writes, flush)
	if errors.Is(err, device.ErrCrashed) {
		d.mtx.Lock()
		d.stats.CrashesInjected++
		d.mtx.Unlock()
	}
	return err
}

// decideWriteFault updates armed fault countdowns under lock on data-bearing
// writes and prepares any torn prefix writes to emit before failing.
func (d *FaultDevice) decideWriteFault(writes []device.Write, flush bool) ([]device.Write, error) {
	// Reject calls on an already-crashed device and count write/flush totals.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	d.stats.Writes++
	if flush {
		d.stats.Flushes++
	}
	if d.crashed {
		return nil, device.ErrCrashed
	}

	// Skip empty Barrier() writes so armed data-tearing faults strike real bytes.
	if len(writes) == 0 {
		return nil, nil
	}

	// Evaluate armed ENOSPC, fsync-drop, and data-crash triggers in priority order.
	var faultErr error
	var tear bool
	if d.noSpaceAfter == 0 {
		faultErr, tear, d.noSpaceAfter = ErrNoSpace, d.noSpaceTear, -1
		d.stats.NoSpaceInjected++
	} else if d.noSpaceAfter > 0 {
		d.noSpaceAfter--
	}
	if faultErr == nil && flush {
		if d.fsyncDropAfter == 0 {
			faultErr, tear, d.fsyncDropAfter = ErrFsyncDropped, d.fsyncDropTear, -1
			d.stats.FsyncDropsInjected++
		} else if d.fsyncDropAfter > 0 {
			d.fsyncDropAfter--
		}
	}
	if faultErr == nil {
		if d.crashDataAfter == 0 {
			faultErr, tear, d.crashDataAfter, d.crashed = device.ErrCrashed, true, -1, true
			d.stats.CrashesInjected++
		} else if d.crashDataAfter > 0 {
			d.crashDataAfter--
		}
	}

	// Slice a deterministic partial prefix when tearing is enabled.
	if faultErr != nil && tear {
		torn := d.buildTornPrefixLocked(writes)
		if len(torn) > 0 {
			d.stats.TornPrefixesWritten++
		}
		return torn, faultErr
	}
	return nil, faultErr
}

// Truncate changes a file's length, honoring armed ENOSPC and crash triggers.
func (d *FaultDevice) Truncate(ctx context.Context, name string, size int64) error {
	// Check whether an ENOSPC or crash fault is due on this truncation.
	var faultErr error
	d.mtx.Lock()
	d.stats.Truncates++
	if d.crashed {
		faultErr = device.ErrCrashed
	} else if d.noSpaceAfter == 0 {
		faultErr, d.noSpaceAfter = ErrNoSpace, -1
		d.stats.NoSpaceInjected++
	} else if d.noSpaceAfter > 0 {
		d.noSpaceAfter--
	}
	if faultErr == nil {
		if d.crashDataAfter == 0 {
			faultErr, d.crashDataAfter, d.crashed = device.ErrCrashed, -1, true
			d.stats.CrashesInjected++
		} else if d.crashDataAfter > 0 {
			d.crashDataAfter--
		}
	}
	d.mtx.Unlock()

	// Report any injected fault or delegate truncation to the memory device.
	if faultErr != nil {
		return faultErr
	}
	return d.mem.Truncate(ctx, name, size)
}

// Remove deletes files on the underlying memory device.
func (d *FaultDevice) Remove(ctx context.Context, names []string) error {
	// Reject calls after a crash and check armed crash countdown.
	d.mtx.Lock()
	if d.crashed {
		d.mtx.Unlock()
		return device.ErrCrashed
	}
	if d.crashDataAfter == 0 {
		d.crashDataAfter, d.crashed = -1, true
		d.stats.CrashesInjected++
		d.mtx.Unlock()
		return device.ErrCrashed
	}
	if d.crashDataAfter > 0 {
		d.crashDataAfter--
	}
	d.mtx.Unlock()
	return d.mem.Remove(ctx, names)
}

// Read delegates reads to the underlying memory device.
func (d *FaultDevice) Read(ctx context.Context, reads []device.Read) error {
	// Reject reads while the device is crashed before delegating to memory.
	d.mtx.Lock()
	crashed := d.crashed
	d.mtx.Unlock()
	if crashed {
		return device.ErrCrashed
	}
	return d.mem.Read(ctx, reads)
}

// List delegates file listing to the underlying memory device.
func (d *FaultDevice) List(ctx context.Context) ([]device.File, error) {
	// Reject listing while the device is crashed before delegating to memory.
	d.mtx.Lock()
	crashed := d.crashed
	d.mtx.Unlock()
	if crashed {
		return nil, device.ErrCrashed
	}
	return d.mem.List(ctx)
}

// buildTornPrefixLocked slices a deterministic prefix of writes to simulate a
// partial write before ENOSPC, fsync failure, or crash. Caller holds d.mtx.
func (d *FaultDevice) buildTornPrefixLocked(writes []device.Write) []device.Write {
	// Pick how many leading writes to keep (at least one) and tear the last one.
	keep := 1
	if len(writes) > 1 {
		keep = 1 + d.rng.IntN(len(writes))
	}
	out := make([]device.Write, keep)
	copy(out, writes[:keep])
	last := out[keep-1]
	if len(last.Data) > 1 {
		cut := 1 + d.rng.IntN(len(last.Data)-1)
		last.Data = last.Data[:cut]
		out[keep-1] = last
	}
	return out
}

// _ is a compile-time interface assertion.
var _ device.Device = (*FaultDevice)(nil)
