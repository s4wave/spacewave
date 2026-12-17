//go:build linux

package boot

import (
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

// TestDataReserveBytes checks that a disk below 4 GiB reserves a quarter of its
// size, which a fresh 1 GiB disk can start above, and that a disk of 4 GiB or
// more, or of unknown size, keeps the Volume's default reserve.
func TestDataReserveBytes(t *testing.T) {
	// Check each disk size against the reserve it selects.
	cases := []struct {
		name  string
		total uint64
		want  int64
	}{
		{"unknown", 0, 0},
		{"1 GiB", 1 << 30, 256 << 20},
		{"2 GiB", 2 << 30, 512 << 20},
		{"just under 4 GiB", 4<<30 - 4096, (4<<30 - 4096) / 4},
		{"4 GiB", 4 << 30, 0},
		{"64 GiB", 64 << 30, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := dataReserveBytes(c.total); got != c.want {
				t.Fatalf("dataReserveBytes(%d) = %d; want %d", c.total, got, c.want)
			}
		})
	}

	// Check the 1 GiB reserve against a fresh disk's free space. A fresh 1 GiB
	// btrfs disk leaves about 900 MiB free. The Volume enters the reserve below
	// the reserve and leaves it above the reserve plus a quarter, so the sized
	// reserve must start the disk writable.
	const freeBytes = 900 << 20
	reserve := dataReserveBytes(1 << 30)
	if freeBytes < reserve+reserve/4 {
		t.Fatalf("a 1 GiB disk with %d free starts below its %d reserve", freeBytes, reserve)
	}
}

// TestDataStoreReserve checks that the data store's reserve follows the disk
// size dataDiskTotal reports, and keeps the default when it fails.
func TestDataStoreReserve(t *testing.T) {
	// Report each disk size in turn.
	le, _ := logtest.NewNullLogger()
	entry := logrus.NewEntry(le)
	prev := dataDiskTotal
	t.Cleanup(func() { dataDiskTotal = prev })
	path := filepath.Join(t.TempDir(), dataStore)
	for total, want := range map[uint64]int64{1 << 30: 256 << 20, 8 << 30: 0} {
		dataDiskTotal = func(string) (uint64, error) { return total, nil }
		if got := dataStoreReserve(entry, path); got != want {
			t.Fatalf("disk of %d bytes reserves %d; want %d", total, got, want)
		}
	}

	// A disk that cannot be measured keeps the default.
	dataDiskTotal = func(string) (uint64, error) { return 0, filepath.ErrBadPattern }
	if got := dataStoreReserve(entry, path); got != 0 {
		t.Fatalf("an unmeasured disk reserves %d; want the default", got)
	}
}

// TestLogDataHealth checks that the open line carries the reserve and free disk
// bytes, and that a Volume starting in the reserve is warned about.
func TestLogDataHealth(t *testing.T) {
	// Log a writable Volume.
	le, hook := logtest.NewNullLogger()
	entry := logrus.NewEntry(le)
	logDataHealth(entry, &volume.VolumeHealth{
		VolumeId:      "vol",
		SizesKnown:    true,
		ReserveBytes:  256 << 20,
		FreeDiskBytes: 900 << 20,
		WriteState:    volume.VolumeWriteState_VOLUME_WRITE_STATE_WRITABLE,
	})
	got := hook.LastEntry()
	if got.Level != logrus.InfoLevel {
		t.Fatalf("a writable Volume logged at %v; want info", got.Level)
	}
	if got.Data["reserve-bytes"] != uint64(256<<20) || got.Data["free-disk-bytes"] != uint64(900<<20) {
		t.Fatalf("log fields %v lack the reserve and free bytes", got.Data)
	}

	// Log a Volume that starts below its reserve.
	hook.Reset()
	logDataHealth(entry, &volume.VolumeHealth{
		VolumeId:      "vol",
		SizesKnown:    true,
		ReserveBytes:  964 << 20,
		FreeDiskBytes: 900 << 20,
		WriteState:    volume.VolumeWriteState_VOLUME_WRITE_STATE_RESERVE,
	})
	got = hook.LastEntry()
	if got.Level != logrus.WarnLevel {
		t.Fatalf("a Volume in reserve logged at %v; want warn", got.Level)
	}
	if got.Data["reserve-bytes"] != uint64(964<<20) || got.Data["free-disk-bytes"] != uint64(900<<20) || got.Data["write-state"] != "VOLUME_WRITE_STATE_RESERVE" {
		t.Fatalf("log fields %v lack the reserve state", got.Data)
	}
}

// TestOpenDataReportsHealthAndReserve opens a real data store on a disk
// dataDiskTotal says is 1 GiB, and checks that the open logs the measured
// reserve and free disk and that the Volume carries the sized reserve, while a
// disk reported as 8 GiB keeps the larger default reserve.
func TestOpenDataReportsHealthAndReserve(t *testing.T) {
	// Replace the disk measurement, restoring it after the test.
	ctx := t.Context()
	prev := dataDiskTotal
	t.Cleanup(func() { dataDiskTotal = prev })
	var small uint64
	for _, total := range []uint64{1 << 30, 8 << 30} {
		// Open a fresh store on the stated disk, capturing its logs.
		dataDiskTotal = func(string) (uint64, error) { return total, nil }
		le, hook := logtest.NewNullLogger()
		d, err := CreateData(ctx, logrus.NewEntry(le), filepath.Join(t.TempDir(), "data"))
		if err != nil {
			t.Fatal(err)
		}

		// Read the Volume's reserve and the line the open logged.
		h, _ := d.volume.GetHealthSnapshotWithWait()
		var logged bool
		for _, e := range hook.AllEntries() {
			if _, ok := e.Data["reserve-bytes"]; ok && e.Data["free-disk-bytes"] != nil && e.Message == "data Volume opened" {
				logged = true
			}
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if !logged {
			t.Fatalf("the open of a %d byte disk logged no reserve and free disk line", total)
		}
		if total == 1<<30 {
			small = h.GetReserveBytes()
			if small != 256<<20 {
				t.Fatalf("a 1 GiB disk's Volume reserves %d; want %d", small, 256<<20)
			}
			continue
		}
		if h.GetReserveBytes() <= small {
			t.Fatalf("an 8 GiB disk's reserve %d is not above the small disk's %d", h.GetReserveBytes(), small)
		}
	}
}
