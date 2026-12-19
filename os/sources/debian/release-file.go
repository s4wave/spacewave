package os_sources_debian

import (
	"strconv"
	"strings"

	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// ReleaseFile represents a parsed Debian APT Release or InRelease metadata file.
type ReleaseFile struct {
	// Origin names the repository origin (for example, "Debian").
	Origin string
	// Label names the repository label.
	Label string
	// Suite names the suite (for example, "stable", "bookworm").
	Suite string
	// Codename names the release codename (for example, "bookworm").
	Codename string
	// Date records the snapshot publication timestamp string.
	Date string
	// Architectures lists the Debian architectures published by this Release.
	Architectures []string
	// Components lists the repository components (for example, "main").
	Components []string
	// SHA256 maps repository-relative index path to its signed SHA-256 entry.
	SHA256 map[string]IndexEntry
	// SHA512 maps repository-relative index path to its signed SHA-512 entry.
	SHA512 map[string]IndexEntry
}

// ParseRelease parses a verified Debian Release metadata body into a ReleaseFile.
func ParseRelease(data []byte) (*ReleaseFile, error) {
	// Parse the single Deb822 stanza expected in Release.
	stanzas, err := ParseDeb822(data)
	if err != nil {
		return nil, err
	}
	if len(stanzas) == 0 {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "debian Release file is empty")
	}
	st := stanzas[0]
	rel := &ReleaseFile{
		Origin:        st["origin"],
		Label:         st["label"],
		Suite:         st["suite"],
		Codename:      st["codename"],
		Date:          st["date"],
		Architectures: strings.Fields(st["architectures"]),
		Components:    strings.Fields(st["components"]),
		SHA256:        parseReleaseChecksums(st["sha256"]),
		SHA512:        parseReleaseChecksums(st["sha512"]),
	}

	// Require at least one SHA256 checksum entry and one architecture.
	if len(rel.SHA256) == 0 {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "debian Release lacks SHA256 index table")
	}
	if len(rel.Architectures) == 0 {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "debian Release lacks Architectures field")
	}
	return rel, nil
}

// parseReleaseChecksums parses multi-line "<hex> <size> <path>" checksum tables.
func parseReleaseChecksums(raw string) map[string]IndexEntry {
	// Extract each valid 3-column checksum record into a path-keyed map.
	out := make(map[string]IndexEntry)
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		size, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		p := strings.TrimPrefix(fields[2], "./")
		out[p] = IndexEntry{
			Path:   p,
			Size:   size,
			Digest: strings.ToLower(fields[0]),
		}
	}
	return out
}
