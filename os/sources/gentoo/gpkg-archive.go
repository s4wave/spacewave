package os_sources_gentoo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/pkg/errors"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// GPKGArchive holds the unpacked members of a Gentoo GLEP 78 .gpkg.tar binary
// package (gpkg-1 format marker, metadata.tar.* VDB entries, and image.tar.*).
type GPKGArchive struct {
	// FormatVersion holds the gpkg format marker (for example, "gpkg-1").
	FormatVersion string
	// Metadata maps Portage VDB file names (PF, SLOT, USE, LICENSE, CHOST,
	// RDEPEND, SIZE) to their contents.
	Metadata map[string][]byte
	// ImageTarRaw holds the uncompressed tar bytes of the binary image tree.
	ImageTarRaw []byte
}

// ParseGPKGArchive unpacks a Gentoo GLEP 78 .gpkg.tar archive (or falls back
// to a plain/gzip/zstd binary image tar when no gpkg-1 wrapper is present)
// entirely in memory without touching the host filesystem.
func ParseGPKGArchive(raw []byte) (*GPKGArchive, error) {
	// Inspect top-level tar entries for gpkg-1, metadata.tar.*, and image.tar.*.
	outerTar, err := decodeMaybeCompressed(raw)
	if err != nil {
		return nil, errors.Wrap(err, "decompress gentoo binary package")
	}
	out := &GPKGArchive{Metadata: make(map[string][]byte)}
	tr := tar.NewReader(bytes.NewReader(outerTar))
	hasGPKG := false
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.Wrap(err, "read gentoo gpkg tar")
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := path.Base(hdr.Name)
		body, rErr := os_sources.ReadBounded(tr, os_sources.DefaultMaxFileBytes, base)
		if rErr != nil {
			return nil, rErr
		}
		switch {
		case base == "gpkg-1":
			hasGPKG = true
			out.FormatVersion = "gpkg-1"
		case strings.HasPrefix(base, "metadata.tar"):
			if err := unpackGPKGMetadata(body, out.Metadata); err != nil {
				return nil, err
			}
		case strings.HasPrefix(base, "image.tar"):
			decoded, dErr := decodeMaybeCompressed(body)
			if dErr != nil {
				return nil, errors.Wrapf(dErr, "decode %s", base)
			}
			out.ImageTarRaw = decoded
		}
	}

	// Accept a validated GPKG container or fallback to a plain binary root tar.
	if hasGPKG {
		if len(out.ImageTarRaw) == 0 {
			return nil, errors.Wrap(os_sources.ErrInvalidPin, "gentoo .gpkg.tar missing image.tar.* member")
		}
		return out, nil
	}
	out.FormatVersion = "tar"
	out.ImageTarRaw = outerTar
	return out, nil
}

// BuildGPKGArchive constructs a valid, deterministic Gentoo GLEP 78 .gpkg.tar
// archive containing <pf>/gpkg-1, <pf>/metadata.tar.gz, and <pf>/image.tar.gz.
func BuildGPKGArchive(
	pf string,
	metadata map[string][]byte,
	files map[string][]byte,
	symlinks map[string]string,
) ([]byte, error) {
	// Build metadata.tar.gz and image.tar.gz members deterministically.
	metaTar, err := buildGzipTar(prefixMap("metadata/", metadata), nil)
	if err != nil {
		return nil, err
	}
	imgTar, err := buildGzipTar(prefixMap("image/", files), prefixSymlinks("image/", symlinks))
	if err != nil {
		return nil, err
	}

	// Wrap gpkg-1, metadata.tar.gz, and image.tar.gz into the outer .gpkg.tar.
	var outer bytes.Buffer
	tw := tar.NewWriter(&outer)
	ts := time.Unix(1700000000, 0).UTC()
	members := []struct {
		name string
		data []byte
	}{
		{pf + "/gpkg-1", []byte{}},
		{pf + "/metadata.tar.gz", metaTar},
		{pf + "/image.tar.gz", imgTar},
	}
	for _, m := range members {
		if err := tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(m.data)), ModTime: ts}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(m.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return outer.Bytes(), nil
}

// unpackGPKGMetadata decodes metadata.tar.* into VDB file name -> bytes.
func unpackGPKGMetadata(raw []byte, dst map[string][]byte) error {
	// Decompress metadata tarball and record each regular VDB metadata file.
	decoded, err := decodeMaybeCompressed(raw)
	if err != nil {
		return errors.Wrap(err, "decode gpkg metadata.tar")
	}
	tr := tar.NewReader(bytes.NewReader(decoded))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		body, rErr := os_sources.ReadBounded(tr, os_sources.DefaultMaxMetadataBytes, hdr.Name)
		if rErr != nil {
			return rErr
		}
		dst[path.Base(hdr.Name)] = body
	}
}

// decodeMaybeCompressed transparently decompresses gzip or zstd streams.
func decodeMaybeCompressed(raw []byte) ([]byte, error) {
	// Check gzip (1f 8b) and zstd (28 b5 2f fd) magic prefixes.
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer gz.Close() //nolint:errcheck
		return os_sources.ReadBounded(gz, os_sources.DefaultMaxFileBytes, "gentoo gzip stream")
	}
	if len(raw) >= 4 && raw[0] == 0x28 && raw[1] == 0xb5 && raw[2] == 0x2f && raw[3] == 0xfd {
		zr, err := zstd.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		return os_sources.ReadBounded(zr, os_sources.DefaultMaxFileBytes, "gentoo zstd stream")
	}
	return raw, nil
}

// buildGzipTar creates a deterministic gzip-compressed tar archive.
func buildGzipTar(files map[string][]byte, symlinks map[string]string) ([]byte, error) {
	// Write sorted regular files and symlinks with fixed mtime into gzip+tar.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	gz.ModTime = time.Unix(1700000000, 0).UTC()
	tw := tar.NewWriter(gz)
	ts := time.Unix(1700000000, 0).UTC()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		data := files[name]
		mode := int64(0o644)
		if strings.Contains(name, "bin/") {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: ts}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}

	// Write sorted symlinks and flush both writers.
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

// prefixMap prepends prefix to every map key cleanly.
func prefixMap(prefix string, src map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(src))
	for k, v := range src {
		out[prefix+strings.TrimPrefix(k, "/")] = v
	}
	return out
}

// prefixSymlinks prepends prefix to every symlink key cleanly.
func prefixSymlinks(prefix string, src map[string]string) map[string]string {
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[prefix+strings.TrimPrefix(k, "/")] = v
	}
	return out
}
