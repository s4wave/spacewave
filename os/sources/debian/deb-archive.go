package os_sources_debian

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
	"github.com/ulikunitz/xz"
)

// arMagic is the standard Unix ar archive header used by Debian .deb packages.
const arMagic = "!<arch>\n"

// arTrailerBacktick is ASCII 0x60 terminating every 60-byte Unix ar header.
const arTrailerBacktick = 0x60

// DebArchive holds the parsed members of one verified Debian .deb ar container.
type DebArchive struct {
	// FormatVersion is the trimmed contents of debian-binary (expected "2.0").
	FormatVersion string
	// Control maps lowercase Deb822 field names from control.tar.* ./control.
	Control map[string]string
	// ControlRaw holds the raw control file text written into /var/lib/dpkg/status.
	ControlRaw string
	// MD5Sums holds the optional md5sums file from control.tar.*.
	MD5Sums []byte
	// MaintainerScripts maps script name (preinst, postinst, prerm, postrm) to
	// its bytes. Scripts are NEVER executed on the host; they are preserved for
	// disposable sandbox execution only.
	MaintainerScripts map[string][]byte
	// DataTarRaw holds the uncompressed tar bytes extracted from data.tar.*.
	DataTarRaw []byte
	// DataMemberName records the original data.tar.* member name.
	DataMemberName string
}

// ParseDebArchive unpacks a Debian .deb ar container from memory without
// writing to the host filesystem.
func ParseDebArchive(raw []byte) (*DebArchive, error) {
	// Validate Unix ar magic header and iterate over 60-byte member headers.
	if len(raw) < len(arMagic) || string(raw[:len(arMagic)]) != arMagic {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, "not a valid Debian .deb ar archive")
	}
	members, err := parseArMembers(raw[len(arMagic):])
	if err != nil {
		return nil, err
	}

	// Verify debian-binary format version "2.0".
	debBin, ok := members["debian-binary"]
	if !ok {
		return nil, errors.Wrap(os_sources.ErrInvalidPin, ".deb archive missing debian-binary member")
	}
	ver := strings.TrimSpace(string(debBin))
	if !strings.HasPrefix(ver, "2.") {
		return nil, errors.Wrapf(os_sources.ErrInvalidPin, "unsupported .deb format version %q", ver)
	}
	arch := &DebArchive{
		FormatVersion:     ver,
		MaintainerScripts: make(map[string][]byte),
	}

	// Parse control.tar.* and decode data.tar.* into uncompressed tar bytes.
	if err := extractDebControl(members, arch); err != nil {
		return nil, err
	}
	if err := extractDebData(members, arch); err != nil {
		return nil, err
	}
	return arch, nil
}

// BuildDebArchive constructs a valid, reproducible Debian .deb ar archive
// (debian-binary + control.tar.gz + data.tar.gz) readable by both ParseDebArchive
// and real Debian dpkg-deb.
func BuildDebArchive(
	controlText string,
	scripts map[string][]byte,
	files map[string][]byte,
	symlinks map[string]string,
) ([]byte, error) {
	// Build control.tar.gz containing ./control and optional maintainer scripts.
	ctrlTar, err := buildGzipTar(buildControlFilesMap(controlText, scripts), nil)
	if err != nil {
		return nil, err
	}
	dataTar, err := buildGzipTar(files, symlinks)
	if err != nil {
		return nil, err
	}

	// Pack debian-binary, control.tar.gz, and data.tar.gz into an ar archive.
	var out bytes.Buffer
	out.WriteString(arMagic)
	writeArMember(&out, "debian-binary", []byte("2.0\n"))
	writeArMember(&out, "control.tar.gz", ctrlTar)
	writeArMember(&out, "data.tar.gz", dataTar)
	return out.Bytes(), nil
}

// parseArMembers reads standard 60-byte Unix ar member headers and payloads.
func parseArMembers(data []byte) (map[string][]byte, error) {
	// Loop over 60-byte headers honoring 2-byte alignment padding between members.
	members := make(map[string][]byte)
	pos := 0
	for pos < len(data) {
		if pos+60 > len(data) {
			return nil, errors.Wrap(os_sources.ErrInvalidPin, "truncated ar header in .deb")
		}
		hdr := data[pos : pos+60]
		if hdr[58] != arTrailerBacktick || hdr[59] != '\n' {
			return nil, errors.Wrap(os_sources.ErrInvalidPin, "corrupt ar header magic in .deb")
		}
		name := strings.TrimRight(strings.TrimSpace(string(hdr[0:16])), "/")
		size, err := strconv.Atoi(strings.TrimSpace(string(hdr[48:58])))
		if err != nil || size < 0 || pos+60+size > len(data) {
			return nil, errors.Wrapf(os_sources.ErrInvalidPin, "invalid ar member size for %q", name)
		}
		members[name] = data[pos+60 : pos+60+size]
		pos += 60 + size
		if pos%2 == 1 && pos < len(data) {
			pos++
		}
	}
	return members, nil
}

// extractDebControl finds control.tar{,.gz,.zst} and parses control + scripts.
func extractDebControl(members map[string][]byte, out *DebArchive) error {
	// Locate the control.tar member and decompress into a tar reader.
	var raw []byte
	var name string
	for k, v := range members {
		if strings.HasPrefix(k, "control.tar") {
			name = k
			raw = v
			break
		}
	}
	if len(raw) == 0 {
		return errors.Wrap(os_sources.ErrInvalidPin, ".deb missing control.tar member")
	}
	tarBytes, err := decompressDebMember(name, raw)
	if err != nil {
		return err
	}

	// Read ./control, ./md5sums, and maintainer scripts from the control tarball.
	tr := tar.NewReader(bytes.NewReader(tarBytes))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.Wrap(err, "read .deb control tar")
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		clean := strings.TrimPrefix(strings.TrimPrefix(hdr.Name, "./"), "/")
		body, rErr := os_sources.ReadBounded(tr, os_sources.DefaultMaxMetadataBytes, clean)
		if rErr != nil {
			return rErr
		}
		switch clean {
		case "control":
			out.ControlRaw = string(body)
			stanzas, pErr := ParseDeb822(body)
			if pErr != nil || len(stanzas) == 0 {
				return errors.Wrap(os_sources.ErrInvalidPin, "invalid control stanza in .deb")
			}
			out.Control = stanzas[0]
		case "md5sums":
			out.MD5Sums = body
		case "preinst", "postinst", "prerm", "postrm":
			out.MaintainerScripts[clean] = body
		}
	}
	if len(out.Control) == 0 {
		return errors.Wrap(os_sources.ErrInvalidPin, ".deb control.tar lacks control file")
	}
	return nil
}

// extractDebData finds data.tar{,.gz,.zst} and decodes it to raw tar bytes.
func extractDebData(members map[string][]byte, out *DebArchive) error {
	// Locate the data.tar member and decompress its payload.
	for k, v := range members {
		if !strings.HasPrefix(k, "data.tar") {
			continue
		}
		decoded, err := decompressDebMember(k, v)
		if err != nil {
			return err
		}
		out.DataMemberName = k
		out.DataTarRaw = decoded
		return nil
	}
	return errors.Wrap(os_sources.ErrInvalidPin, ".deb missing data.tar member")
}

// decompressDebMember decompresses plain, gzip, xz, or zstd .deb tar members.
func decompressDebMember(name string, raw []byte) ([]byte, error) {
	// Dispatch decompression by member extension or magic bytes.
	if strings.HasSuffix(name, ".gz") || (len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b) {
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, errors.Wrapf(err, "decompress %s", name)
		}
		defer gz.Close() //nolint:errcheck
		return os_sources.ReadBounded(gz, os_sources.DefaultMaxFileBytes, name)
	}
	if strings.HasSuffix(name, ".zst") || (len(raw) >= 4 && raw[0] == 0x28 && raw[1] == 0xb5 && raw[2] == 0x2f && raw[3] == 0xfd) {
		zr, err := zstd.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, errors.Wrapf(err, "decompress %s", name)
		}
		defer zr.Close()
		return os_sources.ReadBounded(zr, os_sources.DefaultMaxFileBytes, name)
	}
	if strings.HasSuffix(name, ".xz") || bytes.HasPrefix(raw, []byte("\xfd7zXZ\x00")) {
		xr, err := xz.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, errors.Wrapf(err, "decompress %s", name)
		}
		return os_sources.ReadBounded(xr, os_sources.DefaultMaxFileBytes, name)
	}
	return raw, nil
}

// buildControlFilesMap builds the file map for control.tar.gz.
func buildControlFilesMap(controlText string, scripts map[string][]byte) map[string][]byte {
	// Copy control text and any maintainer scripts into the control tar map.
	m := map[string][]byte{"./control": []byte(controlText)}
	for k, v := range scripts {
		m["./"+strings.TrimPrefix(k, "./")] = v
	}
	return m
}

// buildGzipTar creates a deterministic gzip-compressed tar archive.
func buildGzipTar(files map[string][]byte, symlinks map[string]string) ([]byte, error) {
	// Write regular files in sorted path order into gzip+tar.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	gz.ModTime = time.Unix(1700000000, 0).UTC()
	tw := tar.NewWriter(gz)
	ts := time.Unix(1700000000, 0).UTC()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		data := files[name]
		mode := int64(0o644)
		if strings.Contains(name, "bin/") || strings.HasSuffix(name, "inst") || strings.HasSuffix(name, "rm") {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: ts}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}

	// Write symlinks in sorted path order and flush both writers.
	for _, name := range slices.Sorted(maps.Keys(symlinks)) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: symlinks[name], Mode: 0o777, ModTime: ts}); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeArMember writes one 60-byte Unix ar header plus 2-byte aligned body.
func writeArMember(w *bytes.Buffer, name string, data []byte) {
	// Format fixed-width ASCII fields required by GNU/Debian ar archives.
	pad := func(s string, n int) string {
		if len(s) >= n {
			return s[:n]
		}
		return s + strings.Repeat(" ", n-len(s))
	}
	w.WriteString(pad(name, 16))
	w.WriteString(pad("1700000000", 12))
	w.WriteString(pad("0", 6))
	w.WriteString(pad("0", 6))
	w.WriteString(pad("100644", 8))

	// Write byte size, ar trailer, payload, and optional alignment pad byte.
	w.WriteString(pad(strconv.Itoa(len(data)), 10))
	w.WriteByte(arTrailerBacktick)
	w.WriteByte('\n')
	w.Write(data)
	if len(data)%2 == 1 {
		w.WriteByte('\n')
	}
}
