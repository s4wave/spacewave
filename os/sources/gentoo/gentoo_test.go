package os_sources_gentoo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_sources "github.com/s4wave/spacewave/os/sources"
	"golang.org/x/crypto/blake2b"
)

// makeELF constructs a minimal ELF64 binary with the requested arch and PT_INTERP.
func makeELF(machine elf.Machine, interp string) []byte {
	// Allocate ELF64 header, PT_INTERP header, and interpreter path.
	const ehdr = 64
	const phdr = 56
	ib := append([]byte(interp), 0)
	buf := make([]byte, ehdr+phdr+len(ib))
	copy(buf[0:4], []byte{0x7f, 'E', 'L', 'F'})
	buf[4], buf[5], buf[6] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)
	binary.LittleEndian.PutUint16(buf[16:18], uint16(elf.ET_EXEC))
	binary.LittleEndian.PutUint16(buf[18:20], uint16(machine))
	binary.LittleEndian.PutUint32(buf[20:24], uint32(elf.EV_CURRENT))

	// Set ELF program header table offsets and entry count.
	binary.LittleEndian.PutUint64(buf[32:40], ehdr)
	binary.LittleEndian.PutUint16(buf[52:54], ehdr)
	binary.LittleEndian.PutUint16(buf[54:56], phdr)
	binary.LittleEndian.PutUint16(buf[56:58], 1)

	// Populate PT_INTERP program header pointing at ib.
	ph := buf[ehdr : ehdr+phdr]
	binary.LittleEndian.PutUint32(ph[0:4], uint32(elf.PT_INTERP))
	binary.LittleEndian.PutUint32(ph[4:8], uint32(elf.PF_R))
	binary.LittleEndian.PutUint64(ph[8:16], ehdr+phdr)
	binary.LittleEndian.PutUint64(ph[32:40], uint64(len(ib)))
	binary.LittleEndian.PutUint64(ph[40:48], uint64(len(ib)))
	copy(buf[ehdr+phdr:], ib)
	return buf
}

// shaHex returns the lowercase hex SHA-256 digest of b.
func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// TestGentooPMSVersionAndUSEConditionalResolve verifies PMS version ordering,
// signed Portage Packages index resolution, USE-conditional RDEPEND evaluation,
// GPKG staging with /var/db/pkg VDB, and fail-closed CHOST/ABI/signature checks.
func TestGentooPMSVersionAndUSEConditionalResolve(t *testing.T) {
	// Verify Gentoo PMS version comparison (_rc < release < _p, -r1 < -r2).
	if CompareVersion("1.38.0_rc1", "1.38.0") >= 0 || CompareVersion("1.38.0-r1", "1.38.0-r2") >= 0 {
		t.Fatal("Gentoo PMS version comparison failed")
	}

	// Build signed Gentoo binhost fixture with real GLEP 78 .gpkg.tar archives.
	ctx := t.Context()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	glibcBin := makeELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	glibcGPKG, err := BuildGPKGArchive(
		"glibc-2.39-r1",
		map[string][]byte{"CHOST": []byte("x86_64-pc-linux-gnu\n"), "LICENSE": []byte("LGPL-2.1+\n")},
		map[string][]byte{"lib64/libc.so.6": glibcBin},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	bbGPKG, err := BuildGPKGArchive(
		"busybox-1.38.0-r1",
		map[string][]byte{"CHOST": []byte("x86_64-pc-linux-gnu\n"), "USE": []byte("ipv6\n")},
		map[string][]byte{"bin/busybox": glibcBin, "etc/init.d/net": []byte("#!/sbin/openrc-run\n")},
		map[string]string{"bin/sh": "busybox"},
	)
	if err != nil {
		t.Fatal(err)
	}
	kernGPKG, err := BuildGPKGArchive(
		"gentoo-kernel-bin-6.12.0",
		map[string][]byte{"CHOST": []byte("x86_64-pc-linux-gnu\n")},
		map[string][]byte{
			"boot/vmlinuz-6.12.0-gentoo":                  []byte("GENTOO-VMLINUZ"),
			"boot/config-6.12.0-gentoo":                   []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"),
			"lib/modules/6.12.0-gentoo/kernel/fs/s4fs.ko": []byte("s4fs"),
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Build and sign Portage binhost Packages index with USE-conditional RDEPEND.
	idxRaw := []byte(
		"ARCH: amd64\nPROFILE: default/linux/amd64/23.0\nTIMESTAMP: 1700000000\n\n" +
			"CPV: sys-libs/glibc-2.39-r1\nCHOST: x86_64-pc-linux-gnu\nSLOT: 2.2\nLICENSE: LGPL-2.1+\nPATH: sys-libs/glibc-2.39-r1.gpkg.tar\nSIZE: " + strconv.Itoa(len(glibcGPKG)) + "\nSHA256: " + shaHex(glibcGPKG) + "\n\n" +
			"CPV: sys-apps/busybox-1.38.0-r1\nCHOST: x86_64-pc-linux-gnu\nSLOT: 0\nUSE: ipv6\nRDEPEND: !static? ( >=sys-libs/glibc-2.38:2.2 )\nLICENSE: GPL-2\nPATH: sys-apps/busybox-1.38.0-r1.gpkg.tar\nSIZE: " + strconv.Itoa(len(bbGPKG)) + "\nSHA256: " + shaHex(bbGPKG) + "\n\n" +
			"CPV: sys-kernel/gentoo-kernel-bin-6.12.0\nCHOST: x86_64-pc-linux-gnu\nSLOT: 6.12.0\nRDEPEND: sys-apps/busybox\nLICENSE: GPL-2\nPATH: sys-kernel/gentoo-kernel-bin-6.12.0.gpkg.tar\nSIZE: " + strconv.Itoa(len(kernGPKG)) + "\nSHA256: " + shaHex(kernGPKG) + "\n",
	)
	idxSig := ed25519.Sign(priv, idxRaw)
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderGentoo, os_sources.ProviderGentoo)
	rcfg := &ResolveConfig{
		Snapshot: os_sources.RepoSnapshotPin{
			Name:     "gentoo-binhost",
			Revision: "20261219",
			Keyring:  []os_sources.KeyringPin{{Format: "ed25519", KeyID: "gentoo-key-1", PublicKey: pub}},
		},
		ProfilePath:      "default/linux/amd64/23.0",
		CHOST:            "x86_64-pc-linux-gnu",
		USEFlags:         []string{"ipv6"},
		PackagesIndexRaw: idxRaw,
		PackagesIndexSig: idxSig,
		RequestedAtoms:   []string{"sys-kernel/gentoo-kernel-bin"},
	}

	// Resolve the signed Gentoo snapshot and verify topological install order.
	prov := NewProvider()
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel, os_sources.OutputRoleModules},
		Config:       rcfg,
	})
	if err != nil {
		t.Fatalf("Gentoo Resolve failed: %v", err)
	}
	if len(plan.Packages) != 3 || plan.Packages[0].Name != "sys-libs/glibc-2.39-r1" {
		t.Fatalf("unexpected Gentoo install order: %+v", plan.Packages)
	}

	// Stage into Space UnixFS and assemble mixed handoff with SkiffOS board adapter.
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	outs, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, Profile: profile,
		Mode: os_sources.StageModeFixtureOnly,
		Config: &StageConfig{
			PackageBlobs: map[string][]byte{
				"sys-libs/glibc-2.39-r1.gpkg.tar":              glibcGPKG,
				"sys-apps/busybox-1.38.0-r1.gpkg.tar":          bbGPKG,
				"sys-kernel/gentoo-kernel-bin-6.12.0.gpkg.tar": kernGPKG,
			},
		},
	})
	if err != nil {
		t.Fatalf("Gentoo StagePlan failed: %v", err)
	}
	boardTrust := os_sources.TrustEvidence{Provider: os_sources.ProviderSkiffOS, Verified: true, Scheme: "digest-pin"}
	all := append(outs,
		&os_sources.StagedOutput{Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleBootloader, CanSupplyBoardAdapter: true, UnixFSRootRef: "ref-boot", ManifestDigest: "dig-boot", BootProtocol: os_sources.BootProtocolBIOSBzImage, Trust: boardTrust, SandboxIsolated: true},
		&os_sources.StagedOutput{Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleInitramfsInputs, CanSupplyBoardAdapter: true, UnixFSRootRef: "ref-initrd", ManifestDigest: "dig-initrd", Trust: boardTrust, SandboxIsolated: true},
	)
	if _, err := os_sources.AssembleHandoff(profile, all); err != nil {
		t.Fatalf("Gentoo+SkiffOS AssembleHandoff failed: %v", err)
	}

	// Fail closed on musl CHOST for a glibc profile and on untrusted signature.
	muslCfg := *rcfg
	muslCfg.CHOST = "x86_64-pc-linux-musl"
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: &muslCfg,
	}); !errors.Is(err, os_sources.ErrABIMismatch) {
		t.Fatalf("musl CHOST for glibc profile: got %v, want ErrABIMismatch", err)
	}
	badSigCfg := *rcfg
	badSigCfg.PackagesIndexSig = append([]byte(nil), idxSig...)
	badSigCfg.PackagesIndexSig[0] ^= 0xff
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: &badSigCfg,
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("bad signature: got %v, want ErrUntrustedSignature", err)
	}
}

// blake2bHex returns the lowercase hex BLAKE2b-512 digest of b.
func blake2bHex(b []byte) string {
	s := blake2b.Sum512(b)
	return hex.EncodeToString(s[:])
}

// sha512Hex returns the lowercase hex SHA-512 digest of b.
func sha512Hex(b []byte) string {
	s := sha512.Sum512(b)
	return hex.EncodeToString(s[:])
}

// gzipBytes compresses b with deterministic gzip headers.
func gzipBytes(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	gz.ModTime = time.Unix(1700000000, 0).UTC()
	if _, err := gz.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// buildSignedGPKGArchive builds a GLEP 78 .gpkg.tar with detached Ed25519
// signatures on metadata.tar.gz and image.tar.gz plus a clearsigned Manifest.
func buildSignedGPKGArchive(
	t *testing.T,
	pf string,
	metadata map[string][]byte,
	files map[string][]byte,
	symlinks map[string]string,
	priv ed25519.PrivateKey,
) []byte {
	t.Helper()

	// Build metadata.tar.gz and image.tar.gz members deterministically.
	metaTar, err := buildGzipTar(prefixMap("metadata/", metadata), nil)
	if err != nil {
		t.Fatal(err)
	}
	imgTar, err := buildGzipTar(prefixMap("image/", files), prefixSymlinks("image/", symlinks))
	if err != nil {
		t.Fatal(err)
	}
	gpkgMarker := []byte{}
	metaSig := ed25519.Sign(priv, metaTar)
	imgSig := ed25519.Sign(priv, imgTar)

	// Construct and clearsign the GLEP 78 Manifest listing DATA BLAKE2B + SHA512 digests.
	manifestBody := []byte(
		"DATA gpkg-1 0 BLAKE2B " + blake2bHex(gpkgMarker) + " SHA512 " + sha512Hex(gpkgMarker) + "\n" +
			"DATA metadata.tar.gz " + strconv.Itoa(len(metaTar)) + " BLAKE2B " + blake2bHex(metaTar) + " SHA512 " + sha512Hex(metaTar) + "\n" +
			"DATA image.tar.gz " + strconv.Itoa(len(imgTar)) + " BLAKE2B " + blake2bHex(imgTar) + " SHA512 " + sha512Hex(imgTar) + "\n",
	)
	signedManifest := os_sources.SignEd25519Envelope(manifestBody, priv)

	// Pack all outer members into a deterministic .gpkg.tar container.
	var outer bytes.Buffer
	tw := tar.NewWriter(&outer)
	ts := time.Unix(1700000000, 0).UTC()
	members := []struct {
		name string
		data []byte
	}{
		{pf + "/gpkg-1", gpkgMarker},
		{pf + "/metadata.tar.gz", metaTar},
		{pf + "/metadata.tar.gz.sig", metaSig},
		{pf + "/image.tar.gz", imgTar},
		{pf + "/image.tar.gz.sig", imgSig},
		{pf + "/Manifest", signedManifest},
	}
	for _, m := range members {
		if err := tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(m.data)), ModTime: ts}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(m.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return outer.Bytes()
}

// TestSplitCPVEdgeCases verifies right-to-left PMS version boundary parsing.
func TestSplitCPVEdgeCases(t *testing.T) {
	// Check valid CPVs with digits, hyphens, _p suffixes, -rN revisions, and wildcards.
	validCases := []struct {
		cpv string
		cat string
		pn  string
		ver string
	}{
		{"net-dns/libidn2-2.3.8", "net-dns", "libidn2", "2.3.8"},
		{"app-shells/bash-5.1_p16-r14", "app-shells", "bash", "5.1_p16-r14"},
		{"sys-libs/ncurses-6.5_p20251220", "sys-libs", "ncurses", "6.5_p20251220"},
		{"virtual/libintl-0-r2", "virtual", "libintl", "0-r2"},
		{"dev-libs/foo-2-1.0-r1", "dev-libs", "foo-2", "1.0-r1"},
		{"sys-libs/glibc-2.41*", "sys-libs", "glibc", "2.41*"},
	}
	for _, tc := range validCases {
		cat, pn, _, ver, err := splitCPV(tc.cpv)
		if err != nil {
			t.Fatalf("splitCPV(%q) unexpected error: %v", tc.cpv, err)
		}
		if cat != tc.cat || pn != tc.pn || ver != tc.ver {
			t.Fatalf("splitCPV(%q) = (%q, %q, %q), want (%q, %q, %q)", tc.cpv, cat, pn, ver, tc.cat, tc.pn, tc.ver)
		}
	}

	// Reject malformed CPVs lacking a category slash or valid version boundary.
	for _, bad := range []string{"sys-apps/no-version", "sys-apps/foo-r1", "noslash-1.0", "/pkg-1.0"} {
		if _, _, _, _, err := splitCPV(bad); !errors.Is(err, os_sources.ErrInvalidPin) {
			t.Fatalf("splitCPV(%q) = %v, want ErrInvalidPin", bad, err)
		}
	}
}

// TestGentooPackagesGzCHOSTBuildIDAndComplexRDEPEND verifies gzip Packages
// decompression with BLAKE2B+SHA512 only, header CHOST inheritance, multi-instance
// BUILD_ID USE matching, nested "|| ( ... )" RDEPEND, trailing "*" wildcards,
// and deterministic runtime cycle breaking.
func TestGentooPackagesGzCHOSTBuildIDAndComplexRDEPEND(t *testing.T) {
	// Build a gzipped Packages index using BLAKE2B+SHA512 (no SHA256) and header CHOST.
	dummy := []byte("gpkg-payload")
	b2 := blake2bHex(dummy)
	s512 := sha512Hex(dummy)
	idxText := []byte(
		"ARCH: amd64\nCHOST: x86_64-pc-linux-gnu\nPROFILE: default/linux/amd64/23.0\n\n" +
			"CPV: sys-libs/glibc-2.41-r1\nBUILD_ID: 1\nUSE: ipv6 selinux systemd\nRDEPEND: sys-apps/baselayout\nPATH: sys-libs/glibc/glibc-2.41-r1-1.gpkg.tar\nSIZE: 12\nBLAKE2B: " + b2 + "\nSHA512: " + s512 + "\n\n" +
			"CPV: sys-libs/glibc-2.41-r1\nBUILD_ID: 2\nUSE: ipv6\nRDEPEND: sys-apps/baselayout\nPATH: sys-libs/glibc/glibc-2.41-r1-2.gpkg.tar\nSIZE: 12\nBLAKE2B: " + b2 + "\nSHA512: " + s512 + "\n\n" +
			"CPV: sys-apps/baselayout-2.17\nBUILD_ID: 1\nRDEPEND: =sys-libs/glibc-2.41*\nPATH: sys-apps/baselayout/baselayout-2.17-1.gpkg.tar\nSIZE: 12\nBLAKE2B: " + b2 + "\nSHA512: " + s512 + "\n\n" +
			"CPV: app-shells/bash-5.1_p16-r14\nBUILD_ID: 1\nUSE: readline\nRDEPEND: || ( ( =sys-libs/glibc-2.41* readline? ( sys-libs/ncurses ) ) !readline? ( virtual/libintl ) )\nPATH: app-shells/bash/bash-5.1_p16-r14-1.gpkg.tar\nSIZE: 12\nBLAKE2B: " + b2 + "\nSHA512: " + s512 + "\n\n" +
			"CPV: sys-libs/ncurses-6.5_p20251220\nBUILD_ID: 1\nUSE: gpm\nPATH: sys-libs/ncurses/ncurses-6.5_p20251220-1.gpkg.tar\nSIZE: 12\nBLAKE2B: " + b2 + "\nSHA512: " + s512 + "\n\n" +
			"CPV: sys-libs/ncurses-6.5_p20251220\nBUILD_ID: 2\nUSE: \nPATH: sys-libs/ncurses/ncurses-6.5_p20251220-2.gpkg.tar\nSIZE: 12\nBLAKE2B: " + b2 + "\nSHA512: " + s512 + "\n\n" +
			"CPV: virtual/libintl-0-r2\nBUILD_ID: 1\nPATH: virtual/libintl/libintl-0-r2-1.gpkg.tar\nSIZE: 12\nBLAKE2B: " + b2 + "\nSHA512: " + s512 + "\n",
	)
	header, entries, err := ParsePackagesIndex(gzipBytes(t, idxText))
	if err != nil {
		t.Fatalf("ParsePackagesIndex(gzip) failed: %v", err)
	}
	if header["CHOST"] != "x86_64-pc-linux-gnu" || len(entries) != 7 {
		t.Fatalf("unexpected header/entries: header=%v len=%d", header, len(entries))
	}
	for _, e := range entries {
		if e.CHOST != "x86_64-pc-linux-gnu" {
			t.Fatalf("entry %s did not inherit header CHOST: got %q", e.CPV, e.CHOST)
		}
		if e.SHA256 != "" || e.BLAKE2b != b2 || e.SHA512 != s512 {
			t.Fatalf("entry %s unexpected digests: sha256=%q blake2b=%q sha512=%q", e.CPV, e.SHA256, e.BLAKE2b, e.SHA512)
		}
	}

	// Resolve bash with USE=["ipv6", "readline"] and verify BUILD_ID ranking, wildcard, nested ||, and cycle break.
	ordered, _, err := resolveGentooPackages(entries, []string{"app-shells/bash"}, []string{"ipv6", "readline"}, os_sources.ArchAMD64, os_sources.ABIGlibc)
	if err != nil {
		t.Fatalf("resolveGentooPackages failed: %v", err)
	}
	byCPV := make(map[string]PackageEntry, len(ordered))
	for _, e := range ordered {
		byCPV[e.CPV] = e
	}
	if glibc, ok := byCPV["sys-libs/glibc-2.41-r1"]; !ok || glibc.BuildID != "2" {
		t.Fatalf("expected glibc BUILD_ID=2 (fewer unrequested USE flags), got %+v", glibc)
	}
	if _, ok := byCPV["sys-apps/baselayout-2.17"]; !ok {
		t.Fatalf("expected baselayout in resolved cycle set, got %+v", ordered)
	}

	// Verify wildcard "=2.41*" matches 2.41-r1 but not 2.410.
	if !satisfiesAtomVersion("2.41-r1", "=", "2.41*") || satisfiesAtomVersion("2.410", "=", "2.41*") {
		t.Fatal("trailing * version wildcard check failed")
	}

	// Fail closed when a stanza lacks all three strong digests.
	noDigestIdx := []byte("ARCH: amd64\n\nCPV: sys-libs/glibc-2.41-r1\nSIZE: 12\n")
	if _, _, err := ParsePackagesIndex(noDigestIdx); !errors.Is(err, os_sources.ErrInvalidPin) {
		t.Fatalf("missing all strong digests: got %v, want ErrInvalidPin", err)
	}
}

// TestGentooVerifyGPKGSignaturesPassAndFailClosed verifies GLEP 78 per-archive
// OpenPGP verification during StagePlan as well as fail-closed rejections for
// VerifyGPKGSignatures=false, tampered image.tar, and missing signatures.
func TestGentooVerifyGPKGSignaturesPassAndFailClosed(t *testing.T) {
	// Build a GLEP 78 signed .gpkg.tar and gzipped unsigned Packages index with BLAKE2B+SHA512.
	ctx := t.Context()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	glibcBin := makeELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	signedGPKG := buildSignedGPKGArchive(
		t,
		"glibc-2.41-r1",
		map[string][]byte{"CHOST": []byte("x86_64-pc-linux-gnu\n"), "LICENSE": []byte("LGPL-2.1+\n")},
		map[string][]byte{"lib64/libc.so.6": glibcBin},
		nil,
		priv,
	)
	idxText := []byte(
		"ARCH: amd64\nCHOST: x86_64-pc-linux-gnu\nPROFILE: default/linux/amd64/23.0\n\n" +
			"CPV: sys-libs/glibc-2.41-r1\nBUILD_ID: 1\nLICENSE: LGPL-2.1+\nPATH: sys-libs/glibc/glibc-2.41-r1-1.gpkg.tar\nSIZE: " + strconv.Itoa(len(signedGPKG)) + "\nBLAKE2B: " + blake2bHex(signedGPKG) + "\nSHA512: " + sha512Hex(signedGPKG) + "\n",
	)
	idxGz := gzipBytes(t, idxText)
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderGentoo, os_sources.ProviderGentoo)
	prov := NewProvider()

	// Fail closed when VerifyGPKGSignatures is false and no Packages index signature is supplied.
	unsignedCfg := &ResolveConfig{
		Snapshot: os_sources.RepoSnapshotPin{
			Name:     "gentoo-official-23.0",
			Revision: "20261219",
			Keyring:  []os_sources.KeyringPin{{Format: "ed25519", KeyID: "gentoo-binhost-key", PublicKey: pub}},
		},
		ProfilePath:      "default/linux/amd64/23.0",
		CHOST:            "x86_64-pc-linux-gnu",
		PackagesIndexRaw: idxGz,
		RequestedAtoms:   []string{"sys-libs/glibc"},
	}
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: unsignedCfg,
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("VerifyGPKGSignatures=false with unsigned index: got %v, want ErrUntrustedSignature", err)
	}

	// Resolve with VerifyGPKGSignatures=true and PackagesIndexSHA256 pin, then stage cleanly.
	gpkgCfg := *unsignedCfg
	gpkgCfg.VerifyGPKGSignatures = true
	gpkgCfg.PackagesIndexSHA256 = shaHex(idxGz)
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: &gpkgCfg,
	})
	if err != nil {
		t.Fatalf("Resolve with VerifyGPKGSignatures=true failed: %v", err)
	}
	if plan.Trust.Scheme != "gentoo-gpkg-openpgp" {
		t.Fatalf("got Trust.Scheme %q, want gentoo-gpkg-openpgp", plan.Trust.Scheme)
	}
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	if _, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, Profile: profile,
		Mode: os_sources.StageModeFixtureOnly,
		Config: &StageConfig{
			PackageBlobs: map[string][]byte{"sys-libs/glibc/glibc-2.41-r1-1.gpkg.tar": signedGPKG},
		},
	}); err != nil {
		t.Fatalf("StagePlan with valid GLEP 78 signatures failed: %v", err)
	}

	// Fail closed on tampered image.tar.gz inside .gpkg.tar (bad signature and Manifest mismatch).
	imgPos := bytes.LastIndex(signedGPKG, []byte{0x1f, 0x8b, 0x08})
	if imgPos < 0 {
		t.Fatal("could not locate image.tar.gz payload in signed .gpkg.tar")
	}
	tampered := bytes.Clone(signedGPKG)
	tampered[imgPos+10] ^= 0xff
	if err := VerifyGPKGSignatures(ctx, "tampered-image", tampered, nil, gpkgCfg.Snapshot.Keyring); !errors.Is(err, os_sources.ErrUntrustedSignature) && !errors.Is(err, os_sources.ErrDigestMismatch) {
		t.Fatalf("tampered image.tar.gz: got %v, want ErrUntrustedSignature or ErrDigestMismatch", err)
	}

	// Fail closed when .gpkg.tar is missing image.tar.*.sig / Manifest (unsigned BuildGPKGArchive).
	unsignedGPKG, err := BuildGPKGArchive(
		"glibc-2.41-r1",
		map[string][]byte{"CHOST": []byte("x86_64-pc-linux-gnu\n")},
		map[string][]byte{"lib64/libc.so.6": glibcBin},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyGPKGSignatures(ctx, "missing-sig", unsignedGPKG, nil, gpkgCfg.Snapshot.Keyring); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("missing signatures: got %v, want ErrUntrustedSignature", err)
	}

	// Verify buildGentooSandboxScript preserves directory symlinks and dereferences hardlinks.
	script := buildGentooSandboxScript(true)
	for _, want := range []string{"--keep-directory-symlink", "--hard-dereference", "! -name '*.sig'"} {
		if !strings.Contains(script, want) {
			t.Fatalf("buildGentooSandboxScript missing %q:\n%s", want, script)
		}
	}

	// Verify bracketed USE-dep defaults like [abi_x86_64(-)] are not split as parens.
	groups := evalPortageDepend("dev-libs/libunistring:0/5=[abi_x86_64(-)] >=sys-libs/glibc-2.42-r5", nil)
	if len(groups) != 2 || len(groups[0]) != 1 || groups[0][0] != "dev-libs/libunistring:0/5=[abi_x86_64(-)]" {
		t.Fatalf("unexpected bracketed USE-dep tokenization: %+v", groups)
	}
}
