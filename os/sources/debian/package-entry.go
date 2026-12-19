package os_sources_debian

import (
	"bytes"
	"compress/gzip"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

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

// ParsePackagesIndex decompresses (when gzip or zstd) and parses a Debian
// Packages index into PackageEntry records.
func ParsePackagesIndex(raw []byte) ([]PackageEntry, error) {
	// Automatically decompress gzip or zstd Packages indices when detected.
	decoded, err := decodeMaybeCompressed(raw)
	if err != nil {
		return nil, errors.Wrap(err, "decompress debian Packages index")
	}
	stanzas, err := ParseDeb822(decoded)
	if err != nil {
		return nil, err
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

// decodeMaybeCompressed transparently decodes gzip or zstd byte slices.
func decodeMaybeCompressed(raw []byte) ([]byte, error) {
	// Sniff gzip and zstd magic bytes before falling back to plain text.
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer gz.Close() //nolint:errcheck
		return os_sources.ReadBounded(gz, os_sources.DefaultMaxMetadataBytes, "debian Packages.gz")
	}
	if len(raw) >= 4 && raw[0] == 0x28 && raw[1] == 0xb5 && raw[2] == 0x2f && raw[3] == 0xfd {
		zr, err := zstd.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		return os_sources.ReadBounded(zr, os_sources.DefaultMaxMetadataBytes, "debian Packages.zst")
	}
	return raw, nil
}
