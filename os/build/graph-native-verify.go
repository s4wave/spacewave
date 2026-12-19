package os_build

import (
	"archive/tar"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

// ArchiveEntry records one normalized filesystem entry extracted from a tar or
// SVR4 newc cpio archive for whole-vs-graph rootfs parity comparisons.
type ArchiveEntry struct {
	// Path is the clean slash-separated path relative to the archive root.
	Path string
	// Kind classifies the entry as "dir", "file", "symlink", "hardlink", or "other".
	Kind string
	// Mode holds the POSIX permission bits and file type mask.
	Mode fs.FileMode
	// Size is the regular file byte length (zero for non-regular entries).
	Size int64
	// SHA256 is the lowercase hex digest of regular file contents.
	SHA256 string
	// SymlinkTarget holds the symlink destination when Kind == "symlink".
	SymlinkTarget string
	// LinkTarget holds the hardlink target path when Kind == "hardlink".
	LinkTarget string
}

// ParseBuildrootMakeBanners extracts ordered, deduplicated package names from
// Buildroot ">>> <pkg> <ver> <phase>" log lines, skipping global finalization
// banners prefixed with ">>>   ".
func ParseBuildrootMakeBanners(logText string) []string {
	// Scan lines for Buildroot package step headers while ignoring indented global messages.
	seen := make(map[string]struct{})
	var pkgs []string
	for line := range strings.Lines(logText) {
		if !strings.HasPrefix(line, ">>> ") {
			continue
		}
		rest := strings.TrimPrefix(line, ">>> ")
		if strings.HasPrefix(rest, "  ") {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		pkg := fields[0]
		if _, dup := seen[pkg]; dup {
			continue
		}
		seen[pkg] = struct{}{}
		pkgs = append(pkgs, pkg)
	}
	return pkgs
}

// VerifyNoPrerequisiteRerun checks a Buildroot make log to confirm that ONLY
// targetPkg built inside a package Task (or zero packages compiled inside an
// assembly Task when targetPkg is empty).
func VerifyNoPrerequisiteRerun(targetPkg, logText string) error {
	// Collect any package banner that does not match the authorized targetPkg.
	var unexpected []string
	for _, pkg := range ParseBuildrootMakeBanners(logText) {
		if targetPkg != "" && pkg == targetPkg {
			continue
		}
		unexpected = append(unexpected, pkg)
	}
	if len(unexpected) == 0 {
		return nil
	}
	if targetPkg == "" {
		return errors.Wrapf(ErrBuildFailed, "assembly unexpectedly compiled packages: %s", strings.Join(unexpected, ", "))
	}
	return errors.Wrapf(
		ErrBuildFailed,
		"package %q unexpectedly rebuilt prerequisites: %s",
		targetPkg,
		strings.Join(unexpected, ", "),
	)
}

// InspectTarArchive streams a tar archive from r and returns sorted, normalized
// ArchiveEntry records with full mode, symlink, hardlink, and SHA-256 metadata.
func InspectTarArchive(r io.Reader) ([]ArchiveEntry, error) {
	// Read every tar header sequentially, hashing regular file payloads.
	tr := tar.NewReader(r)
	var entries []ArchiveEntry
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.Wrap(err, "read tar header")
		}
		cleanPath := normalizeArchivePath(hdr.Name)
		if cleanPath == "" {
			continue
		}
		ent := ArchiveEntry{
			Path: cleanPath,
			Mode: hdr.FileInfo().Mode(),
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			ent.Kind = "dir"
		case tar.TypeReg:
			// The matching newc archive has an eight-digit hex size field.
			if hdr.Size < 0 || hdr.Size > 1<<32-1 {
				return nil, errors.Errorf("tar member %q exceeds newc size range", cleanPath)
			}
			ent.Kind = "file"
			ent.Size = hdr.Size
			h := sha256.New()
			if _, err := io.CopyN(h, tr, hdr.Size); err != nil {
				return nil, errors.Wrapf(err, "hash tar file %q", cleanPath)
			}
			ent.SHA256 = hex.EncodeToString(h.Sum(nil))
		case tar.TypeSymlink:
			ent.Kind = "symlink"
			ent.SymlinkTarget = hdr.Linkname
		case tar.TypeLink:
			ent.Kind = "hardlink"
			ent.LinkTarget = normalizeArchivePath(hdr.Linkname)
		default:
			ent.Kind = "other"
		}
		entries = append(entries, ent)
	}

	// Sort entries deterministically by relative path.
	slices.SortFunc(entries, func(a, b ArchiveEntry) int {
		return cmp.Compare(a.Path, b.Path)
	})
	return entries, nil
}

// InspectCpioNewcArchive streams an SVR4 newc/crc cpio archive ("070701" or
// "070702") from r and returns sorted ArchiveEntry records preserving POSIX
// modes, symlinks, directories, and regular file SHA-256 digests.
func InspectCpioNewcArchive(r io.Reader) ([]ArchiveEntry, error) {
	// Parse fixed 110-byte ASCII hex headers until the TRAILER!!! sentinel.
	var hdr [110]byte
	var entries []ArchiveEntry
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return nil, errors.Wrap(err, "read cpio newc header")
		}
		magic := string(hdr[0:6])
		if magic != "070701" && magic != "070702" {
			return nil, errors.Errorf("invalid cpio newc magic %q", magic)
		}
		rawMode, err := strconv.ParseUint(string(hdr[14:22]), 16, 32)
		if err != nil {
			return nil, errors.Wrap(err, "parse cpio mode")
		}
		rawSize, err := strconv.ParseUint(string(hdr[54:62]), 16, 32)
		if err != nil {
			return nil, errors.Wrap(err, "parse cpio filesize")
		}
		fileSize := int64(uint32(rawSize))
		nameSize, err := strconv.ParseUint(string(hdr[94:102]), 16, 32)
		if err != nil {
			return nil, errors.Wrap(err, "parse cpio namesize")
		}

		// Read NUL-terminated entry name and 4-byte alignment padding.
		if nameSize == 0 || nameSize > 4096 {
			return nil, errors.New("invalid cpio name length")
		}
		nameBuf := make([]byte, nameSize)
		if _, err := io.ReadFull(r, nameBuf); err != nil {
			return nil, errors.Wrap(err, "read cpio entry name")
		}
		if nameBuf[len(nameBuf)-1] != 0 {
			return nil, errors.New("unterminated cpio name")
		}
		namePad := (4 - ((110 + int(nameSize)) % 4)) % 4
		if namePad > 0 {
			if _, err := io.CopyN(io.Discard, r, int64(namePad)); err != nil {
				return nil, errors.Wrap(err, "skip cpio name padding")
			}
		}
		rawName := strings.TrimRight(string(nameBuf), "\x00")
		if rawName == "TRAILER!!!" {
			break
		}

		// Classify file type from POSIX S_IFMT bits and consume entry payload + padding.
		cleanPath := normalizeArchivePath(rawName)
		fileType := rawMode & 0o170000
		ent := ArchiveEntry{
			Path: cleanPath,
			Mode: cpioToFileMode(uint32(rawMode)),
		}
		switch fileType {
		case 0o040000:
			ent.Kind = "dir"
			if fileSize > 0 {
				if _, err := io.CopyN(io.Discard, r, fileSize); err != nil {
					return nil, errors.Wrapf(err, "skip cpio dir payload %q", cleanPath)
				}
			}
		case 0o120000:
			ent.Kind = "symlink"
			if fileSize > 4096 {
				return nil, errors.New("invalid cpio symlink length")
			}
			targetBuf := make([]byte, fileSize)
			if _, err := io.ReadFull(r, targetBuf); err != nil {
				return nil, errors.Wrapf(err, "read cpio symlink target %q", cleanPath)
			}
			ent.SymlinkTarget = string(targetBuf)
		case 0o100000:
			ent.Kind = "file"
			ent.Size = fileSize
			h := sha256.New()
			if _, err := io.CopyN(h, r, fileSize); err != nil {
				return nil, errors.Wrapf(err, "hash cpio file %q", cleanPath)
			}
			ent.SHA256 = hex.EncodeToString(h.Sum(nil))
		default:
			ent.Kind = "other"
			if fileSize > 0 {
				if _, err := io.CopyN(io.Discard, r, fileSize); err != nil {
					return nil, errors.Wrapf(err, "skip cpio special payload %q", cleanPath)
				}
			}
		}
		dataPad := (4 - (fileSize % 4)) % 4
		if dataPad > 0 {
			if _, err := io.CopyN(io.Discard, r, dataPad); err != nil {
				return nil, errors.Wrap(err, "skip cpio data padding")
			}
		}
		if cleanPath != "" {
			entries = append(entries, ent)
		}
	}

	// Sort entries deterministically by path.
	slices.SortFunc(entries, func(a, b ArchiveEntry) int {
		return cmp.Compare(a.Path, b.Path)
	})
	return entries, nil
}

// normalizeArchivePath cleans an archive member path into a relative path
// without leading slashes or "./", returning "" for the root directory itself.
func normalizeArchivePath(raw string) string {
	cleaned := path.Clean(strings.TrimPrefix(raw, "/"))
	cleaned = strings.TrimPrefix(cleaned, "./")
	if cleaned == "." || cleaned == "/" {
		return ""
	}
	return cleaned
}

// cpioToFileMode converts a raw POSIX st_mode from an SVR4 cpio header into a
// Go fs.FileMode preserving type, setuid, setgid, sticky, and permission bits.
func cpioToFileMode(raw uint32) fs.FileMode {
	// Extract rwx and special permission bits (setuid, setgid, sticky).
	mode := fs.FileMode(raw & 0o777)
	if raw&0o4000 != 0 {
		mode |= fs.ModeSetuid
	}
	if raw&0o2000 != 0 {
		mode |= fs.ModeSetgid
	}
	if raw&0o1000 != 0 {
		mode |= fs.ModeSticky
	}

	// Map POSIX S_IFMT type bits onto Go fs.FileMode flags.
	switch raw & 0o170000 {
	case 0o040000:
		mode |= fs.ModeDir
	case 0o120000:
		mode |= fs.ModeSymlink
	case 0o010000:
		mode |= fs.ModeNamedPipe
	case 0o020000:
		mode |= fs.ModeDevice | fs.ModeCharDevice
	case 0o060000:
		mode |= fs.ModeDevice
	case 0o140000:
		mode |= fs.ModeSocket
	}
	return mode
}
