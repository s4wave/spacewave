package os_sources_arch

import (
	"archive/tar"
	"bufio"
	"bytes"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// PkgArchive holds the parsed metadata and root filesystem tar bytes of one
// verified Arch Linux .pkg.tar.zst / .pkg.tar.gz / .pkg.tar archive.
type PkgArchive struct {
	// PkgInfo maps .PKGINFO keys (pkgname, pkgver, arch, license) to values.
	PkgInfo map[string][]string
	// InstallScript holds optional .INSTALL hook bytes (preserved in pacman local
	// DB, NEVER executed on host).
	InstallScript []byte
	// RootTarRaw holds the uncompressed tar bytes with pacman dotfiles stripped.
	RootTarRaw []byte
}

// ParsePkgArchive unpacks an Arch .pkg.tar.{zst,gz,} archive in memory,
// validates .PKGINFO, extracts optional .INSTALL, and strips pacman metadata
// dotfiles from RootTarRaw.
func ParsePkgArchive(raw []byte) (*PkgArchive, error) {
	// Decompress zstd/gzip package stream and inspect entries.
	decoded, err := decodeMaybeCompressed(raw)
	if err != nil {
		return nil, errors.Wrap(err, "decompress arch .pkg.tar")
	}
	res := &PkgArchive{PkgInfo: make(map[string][]string)}
	var rootBuf bytes.Buffer
	tw := tar.NewWriter(&rootBuf)
	tr := tar.NewReader(bytes.NewReader(decoded))
	ts := time.Unix(1700000000, 0).UTC()

	// Separate pacman metadata dotfiles from root filesystem entries.
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.Wrap(err, "read arch .pkg.tar")
		}
		clean := strings.TrimPrefix(strings.TrimPrefix(hdr.Name, "./"), "/")
		switch clean {
		case ".PKGINFO":
			body, rErr := os_sources.ReadBounded(tr, os_sources.DefaultMaxMetadataBytes, clean)
			if rErr != nil {
				return nil, rErr
			}
			parsePkgInfo(body, res.PkgInfo)
		case ".INSTALL":
			body, rErr := os_sources.ReadBounded(tr, os_sources.DefaultMaxMetadataBytes, clean)
			if rErr != nil {
				return nil, rErr
			}
			res.InstallScript = body
		case ".BUILDINFO", ".MTREE", "":
			continue
		default:
			if hdr.Size < 0 || hdr.Size > os_sources.DefaultMaxFileBytes {
				return nil, errors.Wrapf(os_sources.ErrArtifactTooLarge, "arch file %q exceeds max file bytes", clean)
			}
			outHdr := *hdr
			outHdr.Name = clean
			outHdr.ModTime = ts
			if err := tw.WriteHeader(&outHdr); err != nil {
				return nil, err
			}
			if hdr.Typeflag == tar.TypeReg {
				if _, err := io.CopyN(tw, tr, hdr.Size); err != nil {
					return nil, err
				}
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if len(res.PkgInfo["pkgname"]) == 0 {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "arch .pkg.tar missing .PKGINFO")
	}
	res.RootTarRaw = rootBuf.Bytes()
	return res, nil
}

// BuildPkgArchive constructs a deterministic zstd-compressed Arch .pkg.tar.zst
// archive containing .PKGINFO, optional .INSTALL, files, and symlinks.
func BuildPkgArchive(
	pkgInfo string,
	installScript []byte,
	files map[string][]byte,
	symlinks map[string]string,
) ([]byte, error) {
	// Write .PKGINFO, optional .INSTALL, and sorted root files into zstd+tar.
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(zw)
	ts := time.Unix(1700000000, 0).UTC()
	if err := writeTarBytes(tw, ".PKGINFO", []byte(pkgInfo), 0o644, ts); err != nil {
		return nil, err
	}
	if len(installScript) > 0 {
		if err := writeTarBytes(tw, ".INSTALL", installScript, 0o644, ts); err != nil {
			return nil, err
		}
	}

	// Write sorted regular files and symlinks, then close tar and zstd cleanly.
	for _, name := range slices.Sorted(maps.Keys(files)) {
		mode := int64(0o644)
		if strings.Contains(name, "bin/") {
			mode = 0o755
		}
		if err := writeTarBytes(tw, name, files[name], mode, ts); err != nil {
			return nil, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(symlinks)) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: symlinks[name], Mode: 0o777, ModTime: ts}); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// BuildSyncDBTar packs a map of "<pkg>-<ver>/desc" files into a deterministic
// zstd-compressed pacman sync database (.db.tar.zst).
func BuildSyncDBTar(descs map[string][]byte) ([]byte, error) {
	// Initialize zstd and tar writers with a deterministic timestamp.
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(zw)
	ts := time.Unix(1700000000, 0).UTC()

	// Write sorted desc files and flush tar and zstd streams.
	for _, name := range slices.Sorted(maps.Keys(descs)) {
		if err := writeTarBytes(tw, name, descs[name], 0o644, ts); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// parsePkgInfo parses "key = value" lines from an Arch .PKGINFO file.
func parsePkgInfo(raw []byte, dst map[string][]string) {
	// Ignore comments and record each "key = value" pair.
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			key := strings.TrimSpace(k)
			dst[key] = append(dst[key], strings.TrimSpace(v))
		}
	}
}

// writeTarBytes writes one regular file entry into tw.
func writeTarBytes(tw *tar.Writer, name string, data []byte, mode int64, ts time.Time) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: ts}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}
