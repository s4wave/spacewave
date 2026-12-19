package os_sources_debian

import (
	"bytes"
	"compress/gzip"
	"io"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// maxDebianPackagesIndexBytes caps decompressed Debian Packages indices at
// 256 MiB so full official suite indices (~50 MiB uncompressed for bookworm
// main/amd64) parse cleanly while decompression bombs still fail closed.
const maxDebianPackagesIndexBytes int64 = 256 << 20

// PackageEntry represents one binary package stanza from a Debian Packages index.
type PackageEntry struct {
	// Package is the Debian binary package name.
	Package string
	// Version is the full Debian package version string.
	Version string
	// Architecture is the Debian architecture ("amd64", "arm64", "all", etc.).
	Architecture string
	// Filename is the repository-relative path to the .deb archive.
	Filename string
	// Size is the .deb archive byte size.
	Size int64
	// InstalledSize is the installed size in bytes (converted from KiB).
	InstalledSize int64
	// SHA256 is the lowercase hex SHA-256 digest of the .deb archive.
	SHA256 string
	// PreDepends holds the raw Pre-Depends expression.
	PreDepends string
	// Depends holds the raw Depends expression.
	Depends string
	// Provides holds the raw Provides expression.
	Provides string
	// Conflicts holds the raw Conflicts expression.
	Conflicts string
	// Breaks holds the raw Breaks expression.
	Breaks string
	// Section records the Debian archive section (for example, "kernel").
	Section string
	// Maintainer records the package maintainer string.
	Maintainer string
	// License records an optional SPDX or license summary.
	License string
	// Description records the package synopsis.
	Description string
}

// ParsePackagesIndex decompresses (when gzip or zstd) and streams a Debian
// Packages index into PackageEntry records under bounded memory.
func ParsePackagesIndex(raw []byte) ([]PackageEntry, error) {
	// Open a streaming decompressor bounded by maxDebianPackagesIndexBytes.
	reader, closeFn, err := openPackagesIndexReader(raw)
	if err != nil {
		return nil, errors.Wrap(err, "decompress debian Packages index")
	}
	defer closeFn()
	lim := &io.LimitedReader{R: reader, N: maxDebianPackagesIndexBytes + 1}
	stanzas, err := ParseDeb822Reader(lim)
	if err != nil {
		return nil, err
	}
	if lim.N == 0 {
		return nil, errors.Wrapf(os_sources.ErrArtifactTooLarge, "debian Packages index exceeds limit of %d bytes", maxDebianPackagesIndexBytes)
	}

	// Convert each Deb822 stanza into a validated PackageEntry.
	entries := make([]PackageEntry, 0, len(stanzas))
	for _, st := range stanzas {
		name := strings.TrimSpace(st["package"])
		if name == "" {
			continue
		}
		size, _ := strconv.ParseInt(strings.TrimSpace(st["size"]), 10, 64)
		instKiB, _ := strconv.ParseInt(strings.TrimSpace(st["installed-size"]), 10, 64)
		sha := strings.ToLower(strings.TrimSpace(st["sha256"]))
		if sha == "" {
			return nil, errors.Wrapf(os_sources.ErrInvalidPin, "debian package %q missing SHA256 in Packages index", name)
		}
		entries = append(entries, PackageEntry{
			Package:       name,
			Version:       strings.TrimSpace(st["version"]),
			Architecture:  strings.TrimSpace(st["architecture"]),
			Filename:      strings.TrimPrefix(strings.TrimSpace(st["filename"]), "./"),
			Size:          size,
			InstalledSize: instKiB * 1024,
			SHA256:        sha,
			PreDepends:    strings.TrimSpace(st["pre-depends"]),
			Depends:       strings.TrimSpace(st["depends"]),
			Provides:      strings.TrimSpace(st["provides"]),
			Conflicts:     strings.TrimSpace(st["conflicts"]),
			Breaks:        strings.TrimSpace(st["breaks"]),
			Section:       strings.TrimSpace(st["section"]),
			Maintainer:    strings.TrimSpace(st["maintainer"]),
			License:       strings.TrimSpace(st["license"]),
			Description:   strings.TrimSpace(st["description"]),
		})
	}
	return entries, nil
}

// openPackagesIndexReader sniffs gzip or zstd headers and returns a streaming
// reader over the uncompressed Packages text.
func openPackagesIndexReader(raw []byte) (io.Reader, func(), error) {
	// Sniff gzip and zstd magic bytes before falling back to plain text.
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, func() {}, err
		}
		return gz, func() { _ = gz.Close() }, nil
	}
	if len(raw) >= 4 && raw[0] == 0x28 && raw[1] == 0xb5 && raw[2] == 0x2f && raw[3] == 0xfd {
		zr, err := zstd.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, func() {}, err
		}
		return zr, zr.Close, nil
	}
	return bytes.NewReader(raw), func() {}, nil
}
