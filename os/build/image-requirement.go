package os_build

import (
	"bytes"
	"encoding/binary"

	"github.com/pkg/errors"
)

// ImageFormat selects the binary header verification applied to a required
// build output artifact before the run can report PhaseSucceeded.
type ImageFormat string

const (
	// ImageFormatAny checks only that the regular file exists and meets MinBytes.
	ImageFormatAny ImageFormat = "any"
	// ImageFormatELF requires a valid ELF executable/object magic header (\x7fELF).
	ImageFormatELF ImageFormat = "elf"
	// ImageFormatLinuxBzImage requires a valid x86 Linux bzImage boot header
	// (0x55 0xaa at offset 510 and "HdrS" at offset 0x202).
	ImageFormatLinuxBzImage ImageFormat = "bzimage"
	// ImageFormatArchive requires a recognized rootfs/boot archive or filesystem
	// magic header (cpio newc, gzip, lz4, xz, ustar tar, or ext2/3/4).
	ImageFormatArchive ImageFormat = "archive"
)

// ImageRequirement declares one required artifact inside the primary output
// tree along with its binary format and minimum byte size.
type ImageRequirement struct {
	// Path is the relative slash-separated path inside the primary output tree.
	Path string
	// Format selects the binary header check enforced on the file's leading bytes.
	Format ImageFormat
	// MinBytes is the minimum acceptable file size in bytes.
	MinBytes int64
}

// ValidateHeader verifies that size and headerBytes satisfy r's format and
// minimum size contract, rejecting missing or stub files.
func (r ImageRequirement) ValidateHeader(size int64, headerBytes []byte) error {
	// Enforce minimum byte length before checking magic bytes.
	if size < r.MinBytes || size <= 0 {
		return errors.Wrapf(
			ErrInvalidArtifact,
			"artifact %q size %d is below minimum %d bytes",
			r.Path,
			size,
			max(r.MinBytes, 1),
		)
	}

	// Verify binary magic bytes according to the declared ImageFormat.
	switch r.Format {
	case "", ImageFormatAny:
		return nil
	case ImageFormatELF:
		if len(headerBytes) < 4 || !bytes.Equal(headerBytes[:4], []byte{0x7f, 'E', 'L', 'F'}) {
			return errors.Wrapf(ErrInvalidArtifact, "artifact %q lacks ELF magic header", r.Path)
		}
		return nil
	case ImageFormatLinuxBzImage:
		if len(headerBytes) < 0x206 {
			return errors.Wrapf(ErrInvalidArtifact, "artifact %q too short for Linux bzImage header", r.Path)
		}
		if headerBytes[510] != 0x55 || headerBytes[511] != 0xaa || !bytes.Equal(headerBytes[0x202:0x206], []byte("HdrS")) {
			return errors.Wrapf(ErrInvalidArtifact, "artifact %q lacks Linux bzImage HdrS/0x55aa signature", r.Path)
		}
		return nil
	case ImageFormatArchive:
		if hasArchiveMagic(headerBytes) {
			return nil
		}
		return errors.Wrapf(ErrInvalidArtifact, "artifact %q lacks recognized cpio/gzip/lz4/xz/tar/ext magic", r.Path)
	default:
		return errors.Wrapf(ErrInvalidArtifact, "artifact %q has unsupported format %q", r.Path, r.Format)
	}
}

// hasArchiveMagic checks for cpio newc, gzip, lz4, xz, ustar tar, or ext2/3/4 magic bytes.
func hasArchiveMagic(b []byte) bool {
	// Check streaming archive formats (cpio newc, gzip, lz4, xz).
	if len(b) >= 6 && (bytes.Equal(b[:6], []byte("070701")) || bytes.Equal(b[:6], []byte("070702"))) {
		return true
	}
	if len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b {
		return true
	}
	if len(b) >= 4 && bytes.Equal(b[:4], []byte{0x04, 0x22, 0x4d, 0x18}) {
		return true
	}
	if len(b) >= 6 && bytes.Equal(b[:6], []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}) {
		return true
	}

	// Check fixed-offset archive and filesystem signatures (ustar tar, ext2/3/4).
	if len(b) >= 263 && bytes.Equal(b[257:262], []byte("ustar")) {
		return true
	}
	return len(b) >= 1082 && binary.LittleEndian.Uint16(b[1080:1082]) == 0xef53
}
