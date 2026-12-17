//go:build linux

package boot

import (
	"context"
	"path/filepath"
	"strconv"
	"time"

	"github.com/s4wave/spacewave/db/volume"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

const (
	// smallDataDiskBytes is the disk size below which the data Volume's
	// default reserve no longer fits. The default reserve is the disk one
	// collection needs, which the default s4db budget puts near 1 GiB, and the
	// Volume refuses new data below it plus a quarter margin. A 4 GiB disk
	// holds that with room to write; a 1 GiB disk starts inside it.
	smallDataDiskBytes = 4 << 30
	// smallDataDiskReserveDivisor sets the reserve of a small disk as one part
	// in this many of the disk.
	smallDataDiskReserveDivisor = 4
	// dataHealthWait bounds the wait for the Volume's first size measurement.
	dataHealthWait = 5 * time.Second
)

// dataDiskTotal returns the total bytes of the file system holding dir. Tests
// replace it to stand in for a disk of another size.
var dataDiskTotal = func(dir string) (uint64, error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(dir, &fs); err != nil {
		return 0, err
	}
	return fs.Blocks * uint64(fs.Bsize), nil //nolint:gosec,unconvert // Bsize's type varies by arch.
}

// dataReserveBytes returns the s4db Config.ReserveBytes for a data disk of
// totalBytes. The s4db memtable budget is a constant of the database file's
// header and not an option of the Volume, so the one setting that sizes the
// Volume to its disk is the reserve. A disk of smallDataDiskBytes or more, or
// one whose size is unknown, keeps the default reserve, which is zero. A
// smaller disk reserves a quarter of its size, so a fresh disk starts with
// room to write while the Volume still stops before the disk is full.
func dataReserveBytes(totalBytes uint64) int64 {
	if totalBytes == 0 || totalBytes >= smallDataDiskBytes {
		return 0
	}
	return int64(totalBytes / smallDataDiskReserveDivisor) //nolint:gosec // below 4 GiB.
}

// dataStoreReserve returns the reserve for the data store at path, measuring
// the disk that holds its directory. A disk that cannot be measured keeps the
// default.
func dataStoreReserve(le *logrus.Entry, path string) int64 {
	// Measure the disk, keeping the default when it cannot be measured.
	total, err := dataDiskTotal(filepath.Dir(path))
	if err != nil {
		le.WithError(err).Warn("data disk size unknown; keeping the default Volume reserve")
		return 0
	}

	// Choose the reserve for the disk and say when it is not the default.
	reserve := dataReserveBytes(total)
	if reserve != 0 {
		le.WithFields(logrus.Fields{
			"disk-bytes":    total,
			"reserve-bytes": reserve,
		}).Info("small data disk; sizing the Volume reserve to the disk")
	}
	return reserve
}

// dataHealthFields returns the log fields describing the Volume's reserve and
// free disk.
func dataHealthFields(h *volume.VolumeHealth) logrus.Fields {
	return logrus.Fields{
		"volume-id":       h.GetVolumeId(),
		"reserve-bytes":   h.GetReserveBytes(),
		"free-disk-bytes": h.GetFreeDiskBytes(),
		"sizes-known":     h.GetSizesKnown(),
		"write-state":     h.GetWriteState().String(),
	}
}

// logDataHealth logs the data Volume's reserve, free disk and write state at
// open, and warns when the Volume starts in the reserve, where it refuses new
// data with volume.ErrReserve and a FUSE write fails with EIO.
func logDataHealth(le *logrus.Entry, h *volume.VolumeHealth) {
	// Report the measured sizes on one line.
	fields := dataHealthFields(h)
	le = le.WithFields(fields)
	if h.GetWriteState() != volume.VolumeWriteState_VOLUME_WRITE_STATE_RESERVE {
		le.Info("data Volume opened")
		return
	}

	// Name the cause of refused writes.
	le.Warn("data Volume starts in reserve: free disk is below the reserve, so new writes fail with EIO until space is freed or the disk is larger")
	println("SPACEWAVE_OS_DATA_RESERVE reserve_bytes=" + strconv.FormatUint(h.GetReserveBytes(), 10) +
		" free_disk_bytes=" + strconv.FormatUint(h.GetFreeDiskBytes(), 10))
}

// reportDataHealth waits for the Volume's first size measurement, then logs it.
// The wait is bounded, and a Volume that has not measured yet is reported with
// its sizes unknown.
func reportDataHealth(ctx context.Context, le *logrus.Entry, vol *volume_s4db.Volume) {
	// Wait for the first measurement, or the bound.
	ctx, cancel := context.WithTimeout(ctx, dataHealthWait)
	defer cancel()
	var h *volume.VolumeHealth
	for {
		var wait <-chan struct{}
		h, wait = vol.GetHealthSnapshotWithWait()
		if h.GetSizesKnown() {
			break
		}
		select {
		case <-wait:
		case <-ctx.Done():
			logDataHealth(le, h)
			return
		}
	}

	// Log the measured sizes and the write state.
	logDataHealth(le, h)
	println("SPACEWAVE_OS_DATA_HEALTH reserve_bytes=" + strconv.FormatUint(h.GetReserveBytes(), 10) +
		" free_disk_bytes=" + strconv.FormatUint(h.GetFreeDiskBytes(), 10) +
		" write_state=" + h.GetWriteState().String())
}
