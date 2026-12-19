package os_sources_gentoo

import (
	"bufio"
	"bytes"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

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
	// SHA256 is the required lowercase hex SHA-256 digest of the binary package.
	SHA256 string
	// BLAKE2b is the optional lowercase hex BLAKE2b-512 digest.
	BLAKE2b string
	// Size is the installed or archive byte size.
	Size int64
	// License is the Gentoo LICENSE expression.
	License string
}

// ParsePackagesIndex parses a Gentoo Portage binhost Packages index into its
// header metadata map and per-package PackageEntry records.
func ParsePackagesIndex(raw []byte) (map[string]string, []PackageEntry, error) {
	// Split the index into blank-line-separated key: value stanzas.
	stanzas := parseKeyValueStanzas(raw)
	if len(stanzas) < 2 {
		return nil, nil, errors.Wrap(os_sources.ErrInvalidPin, "gentoo Packages index requires header and at least one package stanza")
	}
	header := stanzas[0]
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
		sha := strings.ToLower(strings.TrimSpace(st["SHA256"]))
		if sha == "" {
			return nil, nil, errors.Wrapf(os_sources.ErrInvalidPin, "gentoo package %q missing SHA256 in Packages index", cpv)
		}
		size, _ := strconv.ParseInt(strings.TrimSpace(st["SIZE"]), 10, 64)
		slot := strings.TrimSpace(st["SLOT"])
		if slot == "" {
			slot = "0"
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
			CHOST:    strings.TrimSpace(st["CHOST"]),
			Path:     pkgPath,
			SHA256:   sha,
			BLAKE2b:  strings.ToLower(strings.TrimSpace(st["BLAKE2B"])),
			Size:     size,
			License:  strings.TrimSpace(st["LICENSE"]),
		})
	}
	return header, entries, nil
}

// parseKeyValueStanzas splits RFC822-like Gentoo Packages stanzas on blank lines.
func parseKeyValueStanzas(raw []byte) []map[string]string {
	// Scan line by line collecting uppercase key: value pairs per stanza.
	normalized := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	scanner := bufio.NewScanner(bytes.NewReader(normalized))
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

// splitCPV splits "cat/pkg-1.2.3-r1" into (cat, pkg, pkg-1.2.3-r1, 1.2.3-r1).
func splitCPV(cpv string) (string, string, string, string, error) {
	// Split category and PF at the single slash.
	cat, pf, ok := strings.Cut(strings.TrimSpace(cpv), "/")
	if !ok || cat == "" || pf == "" {
		return "", "", "", "", errors.Wrapf(os_sources.ErrInvalidPin, "invalid Gentoo CPV %q", cpv)
	}

	// Locate the version boundary ("-<digit>") inside PF.
	for i := 0; i+1 < len(pf); i++ {
		if pf[i] == '-' && pf[i+1] >= '0' && pf[i+1] <= '9' {
			return cat, pf[:i], pf, pf[i+1:], nil
		}
	}
	return "", "", "", "", errors.Wrapf(os_sources.ErrInvalidPin, "Gentoo CPV %q lacks version suffix", cpv)
}
