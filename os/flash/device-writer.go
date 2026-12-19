package os_flash

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const flashChunkBytes = 1 << 20

// DeviceTarget describes a removable SD-card or USB block device candidate for
// direct flashing.
type DeviceTarget struct {
	// Path is the OS device or image file path (for example /dev/rdisk4).
	Path string
	// Label is the human-readable model and size shown in the flash wizard.
	Label string
	// SizeBytes is the detected capacity of the target in bytes.
	SizeBytes int64
	// Removable must be true before direct writing is permitted.
	Removable bool
}

// ValidateDeviceTarget refuses non-removable system disks and malformed paths
// so the flasher can never overwrite a host boot drive.
func ValidateDeviceTarget(target DeviceTarget) error {
	// Require a clean path, positive capacity, and explicit removable flag.
	cleaned := filepath.Clean(strings.TrimSpace(target.Path))
	if cleaned == "" || cleaned == "." || strings.Contains(cleaned, "..") {
		return errors.New("flash: invalid target device path")
	}
	if !target.Removable {
		return errors.New("flash: refusing to write to non-removable device " + cleaned)
	}
	if target.SizeBytes <= 0 {
		return errors.New("flash: target device reports zero capacity")
	}
	return nil
}

// WriteImageToDevice streams image onto target.Path in 1 MiB chunks, fsyncs
// the device, and verifies the written bytes with a full SHA-256 readback.
func WriteImageToDevice(
	ctx context.Context,
	image io.Reader,
	target DeviceTarget,
	expectedBytes int64,
	onProgress func(written, total int64),
) (string, error) {
	// Validate target safety and capacity before opening the device for writing.
	if err := ValidateDeviceTarget(target); err != nil {
		return "", err
	}
	if image == nil {
		return "", errors.New("flash: image reader is required")
	}
	if expectedBytes <= 0 {
		return "", errors.New("flash: image size must be positive")
	}
	if expectedBytes > target.SizeBytes {
		return "", errors.New("flash: image exceeds target device capacity")
	}

	// Stream chunks to the target device while hashing the written payload.
	f, err := os.OpenFile(target.Path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // validated flash target
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	writeHash := sha256.New()
	written, err := copyWithProgress(ctx, f, image, writeHash, expectedBytes, onProgress)
	if err != nil {
		return "", err
	}
	if err := f.Sync(); err != nil {
		return "", err
	}

	// Read back the written byte range and verify SHA-256 matches exactly.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	readHash := sha256.New()
	if _, err := io.CopyN(readHash, f, written); err != nil {
		return "", err
	}
	wantHex := hex.EncodeToString(writeHash.Sum(nil))
	if gotHex := hex.EncodeToString(readHash.Sum(nil)); gotHex != wantHex {
		return "", errors.New("flash: readback digest mismatch after write")
	}
	return wantHex, nil
}

// ExportCardImage writes a ready-to-flash image copy and card bundle (signers,
// grant, optional wifi.conf, and authorization; never a Device identity key)
// into outDir and returns the verified image SHA-256 hex digest.
func ExportCardImage(
	ctx context.Context,
	baseImagePath string,
	spec *CardSpec,
	outDir string,
	onProgress func(written, total int64),
) (string, error) {
	// Validate and write the card trust bundle before exporting the image file.
	if err := WriteCard(filepath.Join(outDir, "card"), spec); err != nil {
		return "", err
	}
	src, err := os.Open(baseImagePath) //nolint:gosec // caller-provided built image
	if err != nil {
		return "", err
	}
	defer func() { _ = src.Close() }()
	info, err := src.Stat()
	if err != nil {
		return "", err
	}

	// Stream and verify the exported .img file using WriteImageToDevice.
	outTarget := DeviceTarget{
		Path:      filepath.Join(outDir, "spacewave-os.img"),
		Label:     "Exported image",
		SizeBytes: max(info.Size(), 1),
		Removable: true,
	}
	return WriteImageToDevice(ctx, src, outTarget, info.Size(), onProgress)
}

// copyWithProgress copies src to dst in 1 MiB chunks while updating hasher and
// invoking onProgress on each chunk.
func copyWithProgress(
	ctx context.Context,
	dst io.Writer,
	src io.Reader,
	hasher io.Writer,
	total int64,
	onProgress func(written, total int64),
) (int64, error) {
	// Never send bytes beyond the declared extent to the target. Probe for
	// trailing input separately so even a maximum int64 length cannot wrap.
	buf := make([]byte, flashChunkBytes)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		if written == total {
			n, err := io.ReadFull(src, buf[:1])
			if n != 0 {
				return written, errors.New("flash: image exceeds declared length")
			}
			if err == io.EOF {
				return written, nil
			}
			return written, err
		}
		n, rerr := src.Read(buf[:min(int64(len(buf)), total-written)])
		if n > 0 {
			if count, werr := dst.Write(buf[:n]); werr != nil {
				return written, werr
			} else if count != n {
				return written, io.ErrShortWrite
			}
			_, _ = hasher.Write(buf[:n])
			written += int64(n)
			if onProgress != nil {
				onProgress(written, total)
			}
		}
		if errors.Is(rerr, io.EOF) {
			if written != total {
				return written, io.ErrUnexpectedEOF
			}
			return written, nil
		}
		if rerr != nil {
			return written, rerr
		}
	}
}
