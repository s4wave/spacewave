package os_sources_gentoo

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// maxPackagesIndexBytes bounds decompressed Gentoo binhost Packages indices at
// 128 MiB so official 28 MiB+ binhost indices parse cleanly while failing closed
// on hostile decompression bombs.
const maxPackagesIndexBytes int64 = 128 << 20

// PackageEntry represents one binary package stanza from a Gentoo binhost
// Packages index file.
type PackageEntry struct {
	// CPV is the full category/package-version atom (for example,
	// "sys-apps/busybox-1.38.0-r1").
	CPV string
	// Category is the Portage category (for example, "sys-apps").
	Category string
	// PN is the package name without category or version (for example, "busybox").
	PN string
	// PF is the package name plus version without category (for example,
	// "busybox-1.38.0-r1").
	PF string
	// Version is the PMS version string (for example, "1.38.0-r1").
	Version string
	// Slot is the Gentoo SLOT string (defaults to "0").
	Slot string
	// USE lists enabled USE flags built into this binary package.
	USE []string
	// RDEPEND holds the Portage runtime dependency expression.
	RDEPEND string
	// DEPEND holds the optional build dependency expression.
	DEPEND string
	// CHOST is the compiler/libc target tuple (for example,
	// "x86_64-pc-linux-gnu" or "x86_64-pc-linux-musl").
	CHOST string
	// Path is the relative .gpkg.tar or .tbz2 path inside the binhost.
	Path string
	// SHA256 is the optional lowercase hex SHA-256 digest of the binary package.
	SHA256 string
	// BLAKE2b is the optional lowercase hex BLAKE2b-512 digest.
	BLAKE2b string
	// SHA512 is the optional lowercase hex SHA-512 digest.
	SHA512 string
	// BuildID is the optional multi-instance Portage BUILD_ID (for example, "1").
	BuildID string
	// Size is the installed or archive byte size.
	Size int64
	// License is the Gentoo LICENSE expression.
	License string
}

// ParsePackagesIndex parses a Gentoo Portage binhost Packages index (plain,
// gzip, or zstd, bounded to 128 MiB) into its header metadata map and
// per-package PackageEntry records.
func ParsePackagesIndex(raw []byte) (map[string]string, []PackageEntry, error) {
	// Transparently decompress gzip or zstd Packages indices up to 128 MiB.
	decoded, err := decodePackagesIndex(raw)
	if err != nil {
		return nil, nil, err
	}

	// Split the index into blank-line-separated key: value stanzas.
	stanzas := parseKeyValueStanzas(decoded)
	if len(stanzas) < 2 {
		return nil, nil, errors.Wrap(os_sources.ErrInvalidPin, "gentoo Packages index requires header and at least one package stanza")
	}
	header := stanzas[0]
	hdrCHOST := strings.TrimSpace(header["CHOST"])
	entries := make([]PackageEntry, 0, len(stanzas)-1)

	// Convert each package stanza after the header into a validated PackageEntry.
	for _, st := range stanzas[1:] {
		cpv := strings.TrimSpace(st["CPV"])
		if cpv == "" {
			continue
		}
		cat, pn, pf, ver, err := splitCPV(cpv)
		if err != nil {
			return nil, nil, err
		}
		sha256Hex := strings.ToLower(strings.TrimSpace(st["SHA256"]))
		blake2bHex := strings.ToLower(strings.TrimSpace(st["BLAKE2B"]))
		sha512Hex := strings.ToLower(strings.TrimSpace(st["SHA512"]))
		if sha256Hex == "" && blake2bHex == "" && sha512Hex == "" {
			return nil, nil, errors.Wrapf(os_sources.ErrInvalidPin, "gentoo package %q missing strong digest (SHA256, BLAKE2B, or SHA512) in Packages index", cpv)
		}
		size, _ := strconv.ParseInt(strings.TrimSpace(st["SIZE"]), 10, 64)
		slot := strings.TrimSpace(st["SLOT"])
		if slot == "" {
			slot = "0"
		}
		chost := strings.TrimSpace(st["CHOST"])
		if chost == "" {
			chost = hdrCHOST
		}
		pkgPath := strings.TrimSpace(st["PATH"])
		if pkgPath == "" {
			pkgPath = cpv + ".gpkg.tar"
		}
		entries = append(entries, PackageEntry{
			CPV:      cpv,
			Category: cat,
			PN:       pn,
			PF:       pf,
			Version:  ver,
			Slot:     slot,
			USE:      strings.Fields(st["USE"]),
			RDEPEND:  strings.TrimSpace(st["RDEPEND"]),
			DEPEND:   strings.TrimSpace(st["DEPEND"]),
			CHOST:    chost,
			Path:     pkgPath,
			SHA256:   sha256Hex,
			BLAKE2b:  blake2bHex,
			SHA512:   sha512Hex,
			BuildID:  strings.TrimSpace(st["BUILD_ID"]),
			Size:     size,
			License:  strings.TrimSpace(st["LICENSE"]),
		})
	}
	return header, entries, nil
}

// decodePackagesIndex transparently decompresses gzip or zstd Packages index
// streams while enforcing maxPackagesIndexBytes.
func decodePackagesIndex(raw []byte) ([]byte, error) {
	// Decompress gzip stream when 1f 8b magic header is present.
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, errors.Wrap(err, "open gentoo Packages gzip stream")
		}
		defer gz.Close() //nolint:errcheck
		return os_sources.ReadBounded(gz, maxPackagesIndexBytes, "gentoo Packages gzip index")
	}

	// Decompress zstd stream when 28 b5 2f fd magic header is present.
	if len(raw) >= 4 && raw[0] == 0x28 && raw[1] == 0xb5 && raw[2] == 0x2f && raw[3] == 0xfd {
		zr, err := zstd.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, errors.Wrap(err, "open gentoo Packages zstd stream")
		}
		defer zr.Close()
		return os_sources.ReadBounded(zr, maxPackagesIndexBytes, "gentoo Packages zstd index")
	}

	// Enforce the same upper bound on uncompressed Packages index payloads.
	if int64(len(raw)) > maxPackagesIndexBytes {
		return nil, errors.Wrapf(os_sources.ErrArtifactTooLarge, "gentoo Packages index exceeds limit of %d bytes", maxPackagesIndexBytes)
	}
	return raw, nil
}

// parseKeyValueStanzas splits RFC822-like Gentoo Packages stanzas on blank lines.
func parseKeyValueStanzas(raw []byte) []map[string]string {
	// Scan line by line collecting uppercase key: value pairs per stanza.
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	var stanzas []map[string]string
	cur := make(map[string]string)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			if len(cur) > 0 {
				stanzas = append(stanzas, cur)
				cur = make(map[string]string)
			}
			continue
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			cur[strings.ToUpper(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	if len(cur) > 0 {
		stanzas = append(stanzas, cur)
	}
	return stanzas
}

// splitCPV splits "cat/pkg-1.2.3-r1" into (cat, pkg, pkg-1.2.3-r1, 1.2.3-r1)
// by locating the true PMS version boundary from right to left.
func splitCPV(cpv string) (string, string, string, string, error) {
	// Split category and PF at the single slash.
	cat, pf, ok := strings.Cut(strings.TrimSpace(cpv), "/")
	if !ok || cat == "" || pf == "" {
		return "", "", "", "", errors.Wrapf(os_sources.ErrInvalidPin, "invalid Gentoo CPV %q", cpv)
	}

	// Strip optional trailing -rN revision before locating the last hyphen before version.
	base := pf
	if rIdx := strings.LastIndex(pf, "-r"); rIdx > 0 && rIdx+2 < len(pf) && isAllDigits(pf[rIdx+2:]) {
		base = pf[:rIdx]
	}
	idx := strings.LastIndexByte(base, '-')
	if idx <= 0 || idx+1 >= len(base) || base[idx+1] < '0' || base[idx+1] > '9' {
		return "", "", "", "", errors.Wrapf(os_sources.ErrInvalidPin, "Gentoo CPV %q lacks version suffix", cpv)
	}
	return cat, pf[:idx], pf, pf[idx+1:], nil
}

// isAllDigits reports whether s is non-empty and consists solely of ASCII digits.
func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
