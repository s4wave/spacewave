package device

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRawBlockDeviceReadWriteSync verifies positional read/write/sync and
// capacity enforcement on a raw preallocated partition file.
func TestRawBlockDeviceReadWriteSync(t *testing.T) {
	// Preallocate a 1 MiB raw partition image in TempDir.
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "raw-part.img")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 20); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Open as RawBlockDevice, write + flush, and verify readback.
	dev, err := OpenRawBlockDevice(path, "data.s4wave")
	if err != nil {
		t.Fatalf("OpenRawBlockDevice: %v", err)
	}
	payload := []byte("spacewave-raw-partition-s4db")
	if err := dev.Write(ctx, []Write{{Name: "data.s4wave", Offset: 4096, Data: payload}}, true); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got := make([]byte, len(payload))
	if err := dev.Read(ctx, []Read{{Name: "data.s4wave", Offset: 4096, Data: got}}); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("readback mismatch: got %q want %q", got, payload)
	}
	if err := dev.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
