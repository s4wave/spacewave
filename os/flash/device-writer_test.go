package os_flash

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// TestValidateDeviceTargetRefusesSystemDisk verifies that non-removable disks
// are rejected before opening any file descriptor.
func TestValidateDeviceTargetRefusesSystemDisk(t *testing.T) {
	// A non-removable host disk must be refused.
	err := ValidateDeviceTarget(DeviceTarget{
		Path:      "/dev/nvme0n1",
		Label:     "Internal NVMe",
		SizeBytes: 512 << 30,
		Removable: false,
	})
	if err == nil {
		t.Fatal("expected non-removable device to be refused")
	}
}

// TestWriteImageToDeviceAndExport verifies streaming write, progress reporting,
// SHA-256 readback verification, and card bundle export without a Device key.
func TestWriteImageToDeviceAndExport(t *testing.T) {
	// Create a deterministic 2.5 MiB test image to exercise multi-chunk streaming.
	dir := t.TempDir()
	imgData := make([]byte, (2<<20)+(512<<10))
	for i := range imgData {
		imgData[i] = byte((i*13 + 7) & 0xff)
	}
	wantSum := sha256.Sum256(imgData)
	wantHex := hex.EncodeToString(wantSum[:])

	// Write directly to a simulated removable block device file and verify digest.
	devPath := filepath.Join(dir, "sd-card.raw")
	var progressCalls int
	gotHex, err := WriteImageToDevice(
		context.Background(),
		bytes.NewReader(imgData),
		DeviceTarget{
			Path:      devPath,
			Label:     "Test SD Card",
			SizeBytes: int64(len(imgData) + (1 << 20)),
			Removable: true,
		},
		int64(len(imgData)),
		func(_, _ int64) { progressCalls++ },
	)
	if err != nil {
		t.Fatalf("WriteImageToDevice failed: %v", err)
	}
	if gotHex != wantHex || progressCalls < 3 {
		t.Fatalf("unexpected write result: got=%s want=%s progressCalls=%d", gotHex, wantHex, progressCalls)
	}

	// Verify ExportCardImage writes both the image and card bundle with no device key.
	exportDir := filepath.Join(dir, "export")
	exportHex, err := ExportCardImage(
		context.Background(),
		devPath,
		&CardSpec{
			Signers:       []byte("signer-1"),
			Authorization: []byte("auth-1"),
			Grant:         []byte("grant-1"),
			WifiSSID:      "LabNet",
			WifiPSK:       "secret",
		},
		exportDir,
		nil,
	)
	if err != nil {
		t.Fatalf("ExportCardImage failed: %v", err)
	}
	if exportHex != wantHex {
		t.Fatalf("export digest mismatch: got=%s want=%s", exportHex, wantHex)
	}
	if _, err := os.Stat(filepath.Join(exportDir, "card", "device.key")); !os.IsNotExist(err) {
		t.Fatal("exported card must never contain a device.key")
	}
}
