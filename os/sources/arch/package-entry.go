// Package os_sources_arch implements reproducible Arch Linux pacman sync
// database verification, coherent ALPM transaction resolution, and disposable
// sandboxed .pkg.tar staging with preserved /var/lib/pacman/local DB into
// Space UnixFS artifacts.
package os_sources_arch

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"path"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// PackageEntry represents one parsed package record from an Arch Linux pacman
// sync database (.db.tar.gz / .db.tar.zst) "<pkg>-<ver>/desc" file.
type PackageEntry struct {
	// Name is the Arch package name (%NAME%).
	Name string
	// Version is the full ALPM package version (%VERSION%).
	Version string
	// Filename is the repository archive filename (%FILENAME%).
	Filename string
	// Arch is the Arch architecture string ("x86_64", "aarch64", "any").
	Arch string
	// SHA256 is the required lowercase hex SHA-256 digest (%SHA256SUM%).
	SHA256 string
	// PGPSig is the optional base64-encoded package signature (%PGPSIG%).
	PGPSig string
	// CSize is the compressed archive size in bytes (%CSIZE%).
	CSize int64
	// ISize is the installed size in bytes (%ISIZE%).
	ISize int64
	// Depends lists %DEPENDS% constraint strings.
	Depends []string
	// Provides lists %PROVIDES% virtual package entries.
	Provides []string
	// Conflicts lists %CONFLICTS% entries.
	Conflicts []string
	// Licenses lists %LICENSE% expressions.
	Licenses []string
	// DescRaw holds the raw desc text written into /var/lib/pacman/local/.
	DescRaw string
}

// ParseSyncDB decompresses and parses a pacman sync database tarball
// (.db.tar, .db.tar.gz, or .db.tar.zst) into PackageEntry records.
func ParseSyncDB(raw []byte) ([]PackageEntry, error) {
	// Automatically decompress gzip or zstd sync database streams.
	decoded, err := decodeMaybeCompressed(raw)
	if err != nil {
		return nil, errors.Wrap(err, "decompress arch pacman sync DB")
	}
	tr := tar.NewReader(bytes.NewReader(decoded))
	var entries []PackageEntry

	// Parse every "<pkg>-<ver>/desc" regular file inside the sync DB tarball.
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.Wrap(err, "read arch pacman sync DB tar")
		}
		if hdr.Typeflag != tar.TypeReg || path.Base(hdr.Name) != "desc" {
			continue
		}
		body, rErr := os_sources.ReadBounded(tr, os_sources.DefaultMaxMetadataBytes, hdr.Name)
		if rErr != nil {
			return nil, rErr
		}
		ent, pErr := parsePacmanDesc(body)
		if pErr != nil {
			return nil, pErr
		}
		entries = append(entries, ent)
	}
	if len(entries) == 0 {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "arch pacman sync DB contains no package desc records")
	}
	return entries, nil
}

// parsePacmanDesc parses one pacman "%SECTION%" desc file into a PackageEntry.
func parsePacmanDesc(raw []byte) (PackageEntry, error) {
	// Parse "%KEY%" section headers and their line-delimited values.
	sections := make(map[string][]string)
	curKey := ""
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			curKey = ""
			continue
		}
		if strings.HasPrefix(trimmed, "%") && strings.HasSuffix(trimmed, "%") && len(trimmed) > 2 {
			curKey = trimmed[1 : len(trimmed)-1]
			continue
		}
		if curKey != "" {
			sections[curKey] = append(sections[curKey], trimmed)
		}
	}

	// Build validated PackageEntry requiring %NAME%, %VERSION%, and %SHA256SUM%.
	first := func(k string) string {
		if vals := sections[k]; len(vals) > 0 {
			return vals[0]
		}
		return ""
	}
	name := first("NAME")
	ver := first("VERSION")
	sha := strings.ToLower(first("SHA256SUM"))
	if name == "" || ver == "" || sha == "" {
		return PackageEntry{}, errors.Wrapf(os_sources.ErrInvalidPin, "pacman desc missing NAME, VERSION, or SHA256SUM (%q)", name)
	}
	csize, _ := strconv.ParseInt(first("CSIZE"), 10, 64)
	isize, _ := strconv.ParseInt(first("ISIZE"), 10, 64)
	return PackageEntry{
		Name:      name,
		Version:   ver,
		Filename:  first("FILENAME"),
		Arch:      first("ARCH"),
		SHA256:    sha,
		PGPSig:    first("PGPSIG"),
		CSize:     csize,
		ISize:     isize,
		Depends:   sections["DEPENDS"],
		Provides:  sections["PROVIDES"],
		Conflicts: sections["CONFLICTS"],
		Licenses:  sections["LICENSE"],
		DescRaw:   string(raw),
	}, nil
}

// decodeMaybeCompressed transparently decodes gzip or zstd archives.
func decodeMaybeCompressed(raw []byte) ([]byte, error) {
	// Sniff gzip and zstd magic headers before falling back to plain tar.
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer gz.Close() //nolint:errcheck
		return os_sources.ReadBounded(gz, os_sources.DefaultMaxFileBytes, "arch gzip stream")
	}
	if len(raw) >= 4 && raw[0] == 0x28 && raw[1] == 0xb5 && raw[2] == 0x2f && raw[3] == 0xfd {
		zr, err := zstd.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		return os_sources.ReadBounded(zr, os_sources.DefaultMaxFileBytes, "arch zstd stream")
	}
	return raw, nil
}
