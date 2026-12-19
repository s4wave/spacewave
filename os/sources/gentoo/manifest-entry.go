// Package os_sources_gentoo implements reproducible Gentoo Portage repository
// resolution (profile, USE flags, CHOST/ABI verification, Portage Packages
// index and Manifest hash verification) and disposable sandboxed GPKG/VDB
// staging into Space UnixFS artifacts.
package os_sources_gentoo

import (
	"bufio"
	"bytes"
	"strconv"
	"strings"
)

// ManifestEntry holds one parsed Portage Manifest checksum entry (DIST, EBUILD,
// AUX, or MISC) with SHA-256, SHA-512, and BLAKE2b-512 digests.
type ManifestEntry struct {
	// Type is the Portage Manifest record kind ("DIST", "EBUILD", "AUX", "MISC").
	Type string
	// Filename is the archive or ebuild filename.
	Filename string
	// Size is the expected byte length recorded in Manifest.
	Size int64
	// SHA256 is the lowercase hex SHA-256 digest when present.
	SHA256 string
	// SHA512 is the lowercase hex SHA-512 digest when present.
	SHA512 string
	// BLAKE2b is the lowercase hex BLAKE2b-512 digest when present.
	BLAKE2b string
}

// ParseManifest parses a Portage Manifest file into a filename-keyed map.
func ParseManifest(raw []byte) map[string]ManifestEntry {
	// Parse whitespace-delimited "<TYPE> <NAME> <SIZE> <ALG> <HEX> ..." lines.
	out := make(map[string]ManifestEntry)
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 5 {
			continue
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			continue
		}
		ent := ManifestEntry{
			Type:     fields[0],
			Filename: fields[1],
			Size:     size,
		}
		for i := 3; i+1 < len(fields); i += 2 {
			switch strings.ToUpper(fields[i]) {
			case "SHA256":
				ent.SHA256 = strings.ToLower(fields[i+1])
			case "SHA512":
				ent.SHA512 = strings.ToLower(fields[i+1])
			case "BLAKE2B":
				ent.BLAKE2b = strings.ToLower(fields[i+1])
			}
		}
		out[ent.Filename] = ent
	}
	return out
}
