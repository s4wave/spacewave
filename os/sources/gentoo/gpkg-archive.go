package os_sources_gentoo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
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
		case strings.HasPrefix(base, "metadata.tar") && !strings.HasSuffix(base, ".sig"):
			if err := unpackGPKGMetadata(body, out.Metadata); err != nil {
				return nil, err
			}
		case strings.HasPrefix(base, "image.tar") && !strings.HasSuffix(base, ".sig"):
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

// VerifyGPKGSignatures verifies the internal GLEP 78 OpenPGP signatures and
// Manifest digests of an outer .gpkg.tar container without decompressing inner
// metadata.tar.* or image.tar.* payloads.
func VerifyGPKGSignatures(
	ctx context.Context,
	pkgLabel string,
	raw []byte,
	verifier os_sources.TrustVerifier,
	keyring []os_sources.KeyringPin,
) error {
	// Require a verifier, non-empty keyring, and outer tar members.
	if verifier == nil {
		verifier = os_sources.NewCompositeTrustVerifier()
	}
	if len(keyring) == 0 {
		return errors.Wrapf(os_sources.ErrUntrustedSignature, "%s: empty keyring for GLEP 78 verification", pkgLabel)
	}
	members, metaName, imgName, err := readGPKGOuterMembers(pkgLabel, raw)
	if err != nil {
		return err
	}

	// Verify required GLEP 78 members: gpkg-1, Manifest, metadata.tar.*+.sig, image.tar.*+.sig.
	if _, ok := members["gpkg-1"]; !ok {
		return errors.Wrapf(os_sources.ErrUntrustedSignature, "%s: .gpkg.tar missing gpkg-1 marker", pkgLabel)
	}
	manifestRaw, ok := members["Manifest"]
	if !ok || len(manifestRaw) == 0 {
		return errors.Wrapf(os_sources.ErrUntrustedSignature, "%s: .gpkg.tar missing Manifest", pkgLabel)
	}
	if metaName == "" || imgName == "" {
		return errors.Wrapf(os_sources.ErrUntrustedSignature, "%s: .gpkg.tar missing metadata.tar.* or image.tar.*", pkgLabel)
	}
	metaSig, hasMetaSig := members[metaName+".sig"]
	imgSig, hasImgSig := members[imgName+".sig"]
	if !hasMetaSig || len(metaSig) == 0 {
		return errors.Wrapf(os_sources.ErrUntrustedSignature, "%s: .gpkg.tar missing %s.sig", pkgLabel, metaName)
	}
	if !hasImgSig || len(imgSig) == 0 {
		return errors.Wrapf(os_sources.ErrUntrustedSignature, "%s: .gpkg.tar missing %s.sig", pkgLabel, imgName)
	}

	// Verify clearsigned Manifest and detached metadata/image signatures against keyring.
	verifiedManifest, _, err := verifier.VerifyClearsigned(ctx, manifestRaw, keyring)
	if err != nil {
		return errors.Wrapf(err, "%s: verify GLEP 78 Manifest", pkgLabel)
	}
	if _, _, err := verifier.VerifyDetached(ctx, members[metaName], metaSig, keyring); err != nil {
		return errors.Wrapf(err, "%s: verify GLEP 78 %s.sig", pkgLabel, metaName)
	}
	if _, _, err := verifier.VerifyDetached(ctx, members[imgName], imgSig, keyring); err != nil {
		return errors.Wrapf(err, "%s: verify GLEP 78 %s.sig", pkgLabel, imgName)
	}

	// Verify every DATA entry in the signed Manifest matches actual outer tar bytes.
	return verifyGPKGManifestData(pkgLabel, verifiedManifest, members, metaName, imgName)
}

// readGPKGOuterMembers reads regular outer tar members of a .gpkg.tar archive
// without decompressing inner payloads and locates metadata.tar.* and image.tar.*.
func readGPKGOuterMembers(pkgLabel string, raw []byte) (map[string][]byte, string, string, error) {
	// Stream outer tar entries bounded by DefaultMaxFileBytes, rejecting duplicate names.
	members := make(map[string][]byte)
	metaName := ""
	imgName := ""
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return members, metaName, imgName, nil
		}
		if err != nil {
			return nil, "", "", errors.Wrapf(os_sources.ErrUntrustedSignature, "%s: read outer .gpkg.tar: %v", pkgLabel, err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := path.Base(hdr.Name)
		if _, dup := members[base]; dup {
			return nil, "", "", errors.Wrapf(os_sources.ErrUntrustedSignature, "%s: duplicate .gpkg.tar member %q", pkgLabel, base)
		}
		body, rErr := os_sources.ReadBounded(tr, os_sources.DefaultMaxFileBytes, pkgLabel+" "+base)
		if rErr != nil {
			return nil, "", "", rErr
		}
		members[base] = body
		if strings.HasPrefix(base, "metadata.tar") && !strings.HasSuffix(base, ".sig") {
			if metaName != "" {
				return nil, "", "", errors.Wrapf(os_sources.ErrUntrustedSignature, "%s: multiple metadata.tar.* members", pkgLabel)
			}
			metaName = base
		}
		if strings.HasPrefix(base, "image.tar") && !strings.HasSuffix(base, ".sig") {
			if imgName != "" {
				return nil, "", "", errors.Wrapf(os_sources.ErrUntrustedSignature, "%s: multiple image.tar.* members", pkgLabel)
			}
			imgName = base
		}
	}
}

// verifyGPKGManifestData checks every DATA entry in a verified GLEP 78 Manifest
// against the corresponding outer tar member bytes.
func verifyGPKGManifestData(
	pkgLabel string,
	verifiedManifest []byte,
	members map[string][]byte,
	metaName, imgName string,
) error {
	// Parse verified Manifest entries and check every DATA record's size and digests.
	entries := ParseManifest(verifiedManifest)
	dataCount := 0
	coveredMeta := false
	coveredImg := false
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		ent := entries[name]
		if strings.ToUpper(ent.Type) != "DATA" {
			continue
		}
		dataCount++
		memberBytes, ok := members[ent.Filename]
		if !ok {
			return errors.Wrapf(os_sources.ErrDigestMismatch, "%s: Manifest DATA member %q missing from .gpkg.tar", pkgLabel, ent.Filename)
		}
		if int64(len(memberBytes)) != ent.Size {
			return errors.Wrapf(os_sources.ErrDigestMismatch, "%s: Manifest DATA %q size mismatch: got %d want %d", pkgLabel, ent.Filename, len(memberBytes), ent.Size)
		}
		checked := 0
		if ent.BLAKE2b != "" {
			if _, err := os_sources.VerifyDigestBLAKE2b512(pkgLabel+" "+ent.Filename, memberBytes, ent.BLAKE2b); err != nil {
				return err
			}
			checked++
		}
		if ent.SHA512 != "" {
			if _, err := os_sources.VerifyDigestSHA512(pkgLabel+" "+ent.Filename, memberBytes, ent.SHA512); err != nil {
				return err
			}
			checked++
		}
		if ent.SHA256 != "" {
			if _, err := os_sources.VerifyDigestSHA256(pkgLabel+" "+ent.Filename, memberBytes, ent.SHA256); err != nil {
				return err
			}
			checked++
		}
		if checked == 0 {
			return errors.Wrapf(os_sources.ErrDigestMismatch, "%s: Manifest DATA %q lacks strong digest", pkgLabel, ent.Filename)
		}
		if ent.Filename == metaName {
			coveredMeta = true
		}
		if ent.Filename == imgName {
			coveredImg = true
		}
	}

	// Require the verified Manifest to cover at least metadata.tar.* and image.tar.*.
	if dataCount == 0 || !coveredMeta || !coveredImg {
		return errors.Wrapf(os_sources.ErrDigestMismatch, "%s: verified Manifest does not cover %s and %s", pkgLabel, metaName, imgName)
	}
	return nil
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
