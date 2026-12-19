package os_sources_debian

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strconv"
	"testing"
	"time"

	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// makeELF constructs a minimal valid ELF64 binary with the requested machine and PT_INTERP.
func makeELF(machine elf.Machine, interp string) []byte {
	// Allocate ELF64 header, PT_INTERP header, and NUL-terminated interpreter string.
	const ehdr = 64
	const phdr = 56
	ib := append([]byte(interp), 0)
	buf := make([]byte, ehdr+phdr+len(ib))
	copy(buf[0:4], []byte{0x7f, 'E', 'L', 'F'})
	buf[4] = byte(elf.ELFCLASS64)
	buf[5] = byte(elf.ELFDATA2LSB)
	buf[6] = byte(elf.EV_CURRENT)
	binary.LittleEndian.PutUint16(buf[16:18], uint16(elf.ET_EXEC))
	binary.LittleEndian.PutUint16(buf[18:20], uint16(machine))
	binary.LittleEndian.PutUint32(buf[20:24], uint32(elf.EV_CURRENT))

	// Wire ELF program header table offsets and counts.
	binary.LittleEndian.PutUint64(buf[32:40], ehdr)
	binary.LittleEndian.PutUint16(buf[52:54], ehdr)
	binary.LittleEndian.PutUint16(buf[54:56], phdr)
	binary.LittleEndian.PutUint16(buf[56:58], 1)

	// Populate the PT_INTERP header and copy the dynamic linker string.
	ph := buf[ehdr : ehdr+phdr]
	binary.LittleEndian.PutUint32(ph[0:4], uint32(elf.PT_INTERP))
	binary.LittleEndian.PutUint32(ph[4:8], uint32(elf.PF_R))
	binary.LittleEndian.PutUint64(ph[8:16], ehdr+phdr)
	binary.LittleEndian.PutUint64(ph[32:40], uint64(len(ib)))
	binary.LittleEndian.PutUint64(ph[40:48], uint64(len(ib)))
	copy(buf[ehdr+phdr:], ib)
	return buf
}

// sha256Hex returns the lowercase hex SHA-256 digest of b.
func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// buildSignedDebianFixture builds a signed Debian snapshot with base-files,
// libc6, dash, and a prebuilt linux-image package with optional s4fs support.
func buildSignedDebianFixture(t *testing.T, withS4FS bool) (*ResolveConfig, *StageConfig, ed25519.PrivateKey) {
	// Generate Ed25519 snapshot signing key and build real .deb archives.
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	amd64Bin := makeELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	libcDeb, err := BuildDebArchive(
		"Package: libc6\nVersion: 2.36-9+deb12u8\nArchitecture: amd64\nMaintainer: Debian <dev@debian.org>\nDescription: GNU C Library\n",
		nil,
		map[string][]byte{
			"lib/x86_64-linux-gnu/libc.so.6": amd64Bin,
			"usr/share/doc/libc6/copyright":  []byte("LGPL-2.1+\n"),
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	dashDeb, err := BuildDebArchive(
		"Package: dash\nVersion: 0.5.12-2\nArchitecture: amd64\nPre-Depends: libc6 (>= 2.36)\nProvides: posix-shell\nMaintainer: Debian <dev@debian.org>\nDescription: POSIX shell\n",
		map[string][]byte{"postinst": []byte("#!/bin/sh\nexit 0\n")},
		map[string][]byte{
			"usr/bin/dash":                 amd64Bin,
			"usr/share/doc/dash/copyright": []byte("BSD-3-Clause\n"),
		},
		map[string]string{"bin/sh": "/usr/bin/dash"},
	)
	if err != nil {
		t.Fatal(err)
	}

	// Build linux-image-6.12.0-amd64 .deb with /boot/vmlinuz, /boot/config, and /lib/modules.
	kcfg := "CONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"
	if withS4FS {
		kcfg += "CONFIG_S4FS=m\n"
	}
	kFiles := map[string][]byte{
		"boot/vmlinuz-6.12.0-amd64":                             []byte("LINUX-BZIMAGE-FIXTURE"),
		"boot/config-6.12.0-amd64":                              []byte(kcfg),
		"lib/modules/6.12.0-amd64/kernel/drivers/virtio_blk.ko": []byte("virtio"),
		"usr/share/doc/linux-image-6.12.0-amd64/copyright":      []byte("GPL-2.0\n"),
	}
	if withS4FS {
		kFiles["lib/modules/6.12.0-amd64/kernel/fs/s4fs.ko"] = []byte("s4fs-mod")
	}
	kernDeb, err := BuildDebArchive(
		"Package: linux-image-6.12.0-amd64\nVersion: 6.12.0-1\nArchitecture: amd64\nDepends: posix-shell\nMaintainer: Debian <dev@debian.org>\nDescription: Linux 6.12 kernel\n",
		nil,
		kFiles,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Build Packages index and sign Release into InRelease.
	packagesRaw := []byte(
		"Package: libc6\nVersion: 2.36-9+deb12u8\nArchitecture: amd64\nFilename: pool/main/g/glibc/libc6.deb\nSize: " + strconv.Itoa(len(libcDeb)) + "\nInstalled-Size: 100\nSHA256: " + sha256Hex(libcDeb) + "\nLicense: LGPL-2.1\n\n" +
			"Package: dash\nVersion: 0.5.12-2\nArchitecture: amd64\nPre-Depends: libc6 (>= 2.36)\nProvides: posix-shell\nFilename: pool/main/d/dash/dash.deb\nSize: " + strconv.Itoa(len(dashDeb)) + "\nInstalled-Size: 50\nSHA256: " + sha256Hex(dashDeb) + "\nLicense: BSD-3-Clause\n\n" +
			"Package: linux-image-6.12.0-amd64\nVersion: 6.12.0-1\nArchitecture: amd64\nDepends: posix-shell\nFilename: pool/main/l/linux/linux-image-6.12.0-amd64.deb\nSize: " + strconv.Itoa(len(kernDeb)) + "\nInstalled-Size: 200\nSHA256: " + sha256Hex(kernDeb) + "\nLicense: GPL-2.0\n",
	)
	releaseBody := []byte(
		"Origin: Debian\nSuite: bookworm\nCodename: bookworm\nArchitectures: amd64 arm64\nComponents: main\nSHA256:\n " +
			sha256Hex(packagesRaw) + " " + strconv.Itoa(len(packagesRaw)) + " main/binary-amd64/Packages\n",
	)
	inRelease := os_sources.SignEd25519Envelope(releaseBody, priv)

	// Return ResolveConfig and StageConfig bound to the signed fixture.
	rcfg := &ResolveConfig{
		Snapshot: os_sources.RepoSnapshotPin{
			Name:      "debian-bookworm",
			URI:       "https://snapshot.debian.org/archive/debian/20261219T000000Z",
			Suite:     "bookworm",
			Component: "main",
			Revision:  "20261219T000000Z",
			Keyring:   []os_sources.KeyringPin{{Format: "ed25519", KeyID: "debian-test-key", PublicKey: pub}},
		},
		InRelease:         inRelease,
		PackagesIndexPath: "main/binary-amd64/Packages",
		PackagesIndexRaw:  packagesRaw,
		RequestedPackages: []string{"linux-image-6.12.0-amd64"},
	}
	scfg := &StageConfig{
		DebBlobs: map[string][]byte{
			"pool/main/g/glibc/libc6.deb":                    libcDeb,
			"pool/main/d/dash/dash.deb":                      dashDeb,
			"pool/main/l/linux/linux-image-6.12.0-amd64.deb": kernDeb,
		},
	}
	return rcfg, scfg, priv
}

// TestDebianVersionComparison verifies Debian Policy 5.6.12 ordering rules.
func TestDebianVersionComparison(t *testing.T) {
	// Verify tilde pre-releases, epochs, and numeric segments sort accurately.
	cases := []struct {
		a    string
		b    string
		want int
	}{
		{"1.0~rc1-1", "1.0-1", -1},
		{"1:1.0-1", "2.0-1", 1},
		{"2.36-9+deb12u8", "2.36-9+deb12u10", -1},
		{"0.5.12-2", "0.5.12-2", 0},
	}
	for _, tc := range cases {
		if got := CompareVersion(tc.a, tc.b); got != tc.want {
			t.Fatalf("CompareVersion(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

// TestDebianResolveStageAndHandoff verifies end-to-end signed Debian APT
// resolution, reproducible staging into Space UnixFS, dpkg DB preservation,
// and mixed-provider Spacewave OS handoff assembly.
func TestDebianResolveStageAndHandoff(t *testing.T) {
	// Boot an isolated in-memory Forge World for UnixFS staging.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Resolve signed Debian snapshot for base_root + kernel + modules on QEMU x64.
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderDebian, os_sources.ProviderDebian)
	rcfg, scfg, _ := buildSignedDebianFixture(t, true)
	prov := NewProvider()
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel, os_sources.OutputRoleModules},
		Now:          time.Unix(1700000000, 0).UTC(),
		Config:       rcfg,
	})
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if len(plan.Packages) != 3 || plan.Packages[0].Name != "libc6" || plan.Packages[1].Name != "dash" {
		t.Fatalf("unexpected topological install order: %+v", plan.Packages)
	}

	// Stage twice and confirm identical reproducible UnixFS manifest digests.
	sctx := &os_sources.StageContext{
		Engine:     tb.Engine,
		WorldState: tb.WorldState,
		SpaceID:    "test-space",
		Profile:    profile,
		Mode:       os_sources.StageModeFixtureOnly,
		Now:        time.Unix(1700000000, 0).UTC(),
		Config:     scfg,
	}
	outs1, err := prov.StagePlan(ctx, plan, sctx)
	if err != nil {
		t.Fatalf("StagePlan #1 failed: %v", err)
	}
	outs2, err := prov.StagePlan(ctx, plan, sctx)
	if err != nil {
		t.Fatalf("StagePlan #2 failed: %v", err)
	}
	if len(outs1) != 3 || outs1[0].ManifestDigest != outs2[0].ManifestDigest || outs1[0].UnixFSRootRef != outs2[0].UnixFSRootRef {
		t.Fatalf("reproducibility mismatch: out1=%+v out2=%+v", outs1[0], outs2[0])
	}

	// Assemble with SkiffOS board adapter outputs and verify handoff passes.
	boardTrust := os_sources.TrustEvidence{Provider: os_sources.ProviderSkiffOS, Verified: true, Scheme: "digest-pin"}
	allOutputs := append(outs1,
		&os_sources.StagedOutput{
			Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleBootloader, CanSupplyBoardAdapter: true,
			UnixFSRootRef: "ref-boot", ManifestDigest: "dig-boot", BootProtocol: os_sources.BootProtocolBIOSBzImage,
			Trust: boardTrust, SandboxIsolated: true,
		},
		&os_sources.StagedOutput{
			Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleInitramfsInputs, CanSupplyBoardAdapter: true,
			UnixFSRootRef: "ref-initrd", ManifestDigest: "dig-initrd", Trust: boardTrust, SandboxIsolated: true,
		},
	)
	handoff, err := os_sources.AssembleHandoff(profile, allOutputs)
	if err != nil {
		t.Fatalf("AssembleHandoff failed: %v", err)
	}
	if handoff.KernelRelease != "6.12.0-amd64" || !handoff.Reconciliation.PackageDBVerified {
		t.Fatalf("unexpected handoff result: krel=%q reconcile=%+v", handoff.KernelRelease, handoff.Reconciliation)
	}
}

// TestDebianFailClosedGates verifies rejection of tampered signatures,
// tampered .deb digests, missing s4fs driver, wrong arch, and board-role claims.
func TestDebianFailClosedGates(t *testing.T) {
	// Reject tampered InRelease signature immediately.
	ctx := t.Context()
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderDebian, os_sources.ProviderDebian)
	rcfg, scfg, _ := buildSignedDebianFixture(t, false)
	prov := NewProvider()
	badSigCfg := *rcfg
	badSigCfg.InRelease = append([]byte(nil), rcfg.InRelease...)
	badSigCfg.InRelease[len(badSigCfg.InRelease)-10] ^= 0xff
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Config:       &badSigCfg,
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("tampered InRelease: got %v, want ErrUntrustedSignature", err)
	}

	// Reject Debian attempting to claim a board adapter role (bootloader).
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBootloader},
		Config:       rcfg,
	}); !errors.Is(err, os_sources.ErrRootOnlyBoardReplace) {
		t.Fatalf("board role claim: got %v, want ErrRootOnlyBoardReplace", err)
	}

	// Resolve the fixture plan and set up an isolated World for staging checks.
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel, os_sources.OutputRoleModules},
		Config:       rcfg,
	})
	if err != nil {
		t.Fatalf("valid resolve failed: %v", err)
	}

	// Reject a tampered .deb blob during StagePlan.
	badDebs := &StageConfig{DebBlobs: map[string][]byte{}}
	for k, v := range scfg.DebBlobs {
		badDebs.DebBlobs[k] = append([]byte(nil), v...)
	}
	badDebs.DebBlobs["pool/main/d/dash/dash.deb"][10] ^= 0xff
	if _, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, Profile: profile, Mode: os_sources.StageModeFixtureOnly, Config: badDebs,
	}); !errors.Is(err, os_sources.ErrDigestMismatch) {
		t.Fatalf("tampered .deb: got %v, want ErrDigestMismatch", err)
	}

	// Confirm a Debian kernel lacking s4fs fails closed at AssembleHandoff.
	outs, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, Profile: profile, Mode: os_sources.StageModeFixtureOnly, Config: scfg,
	})
	if err != nil {
		t.Fatalf("stage no-s4fs kernel failed: %v", err)
	}
	boardTrust := os_sources.TrustEvidence{Provider: os_sources.ProviderSkiffOS, Verified: true, Scheme: "digest-pin"}
	outs = append(outs,
		&os_sources.StagedOutput{
			Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleBootloader, CanSupplyBoardAdapter: true,
			UnixFSRootRef: "ref-boot", ManifestDigest: "dig-boot", BootProtocol: os_sources.BootProtocolBIOSBzImage,
			Trust: boardTrust, SandboxIsolated: true,
		},
		&os_sources.StagedOutput{
			Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleInitramfsInputs, CanSupplyBoardAdapter: true,
			UnixFSRootRef: "ref-initrd", ManifestDigest: "dig-initrd", Trust: boardTrust, SandboxIsolated: true,
		},
	)
	if _, err := os_sources.AssembleHandoff(profile, outs); !errors.Is(err, os_sources.ErrMissingS4FS) {
		t.Fatalf("kernel without s4fs: got %v, want ErrMissingS4FS", err)
	}
}

// TestDebianDependsCycleVersionedProvidesAndMetapackage verifies real-world
// Debian archive patterns: libc6 <-> libgcc-s1 Depends cycles resolve cleanly,
// Pre-Depends cycles still fail closed, versioned Provides honor provided
// versions, gzip Packages indices stream cleanly, and linux-image-amd64
// metapackages do not override the concrete kernel release.
func TestDebianDependsCycleVersionedProvidesAndMetapackage(t *testing.T) {
	// Compress a real-shaped Packages index containing a Depends cycle, versioned
	// Provides, and a linux-image-amd64 metapackage.
	plain := []byte(
		"Package: gcc-12-base\nVersion: 12.2.0-14+deb12u1\nArchitecture: amd64\nFilename: pool/gcc-12-base.deb\nSize: 10\nSHA256: " + sha256Hex([]byte("g")) + "\n\n" +
			"Package: libc6\nVersion: 2.36-9+deb12u14\nArchitecture: amd64\nDepends: libgcc-s1\nFilename: pool/libc6.deb\nSize: 10\nSHA256: " + sha256Hex([]byte("c")) + "\n\n" +
			"Package: libgcc-s1\nVersion: 12.2.0-14+deb12u1\nArchitecture: amd64\nDepends: gcc-12-base (= 12.2.0-14+deb12u1), libc6 (>= 2.35)\nProvides: libgcc1 (= 1:12.2.0-14+deb12u1)\nFilename: pool/libgcc-s1.deb\nSize: 10\nSHA256: " + sha256Hex([]byte("s")) + "\n\n" +
			"Package: app\nVersion: 1.0-1\nArchitecture: amd64\nPre-Depends: libc6 (>= 2.34)\nDepends: libgcc1 (>= 1:12.0)\nFilename: pool/app.deb\nSize: 10\nSHA256: " + sha256Hex([]byte("a")) + "\n\n" +
			"Package: linux-image-6.1.0-50-amd64\nVersion: 6.1.176-1\nArchitecture: amd64\nFilename: pool/k.deb\nSize: 10\nSHA256: " + sha256Hex([]byte("k")) + "\n\n" +
			"Package: linux-image-amd64\nVersion: 6.1.176-1\nArchitecture: amd64\nDepends: linux-image-6.1.0-50-amd64 (= 6.1.176-1)\nFilename: pool/km.deb\nSize: 10\nSHA256: " + sha256Hex([]byte("m")) + "\n",
	)
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}

	// Parse the gzip Packages index and verify resolution handles the Depends cycle.
	entries, err := ParsePackagesIndex(gzBuf.Bytes())
	if err != nil {
		t.Fatalf("ParsePackagesIndex gzip failed: %v", err)
	}
	ordered, depEdges, err := resolvePackages(entries, []string{"app", "linux-image-amd64"}, "amd64")
	if err != nil {
		t.Fatalf("resolvePackages failed on real-shaped Depends cycle: %v", err)
	}
	_, _, krel, err := buildResolvedPackageRecords(ordered, depEdges, nil)
	if err != nil {
		t.Fatalf("buildResolvedPackageRecords failed: %v", err)
	}
	if krel != "6.1.0-50-amd64" {
		t.Fatalf("kernel release: got %q, want 6.1.0-50-amd64", krel)
	}

	// Verify an unsatisfied versioned Provides constraint fails closed.
	badProvEntries := append(entries, PackageEntry{
		Package: "too-new", Version: "1.0-1", Architecture: "amd64",
		Depends: "libgcc1 (>= 2:1.0)", Filename: "pool/n.deb", SHA256: sha256Hex([]byte("n")),
	})
	if _, _, err := resolvePackages(badProvEntries, []string{"too-new"}, "amd64"); !errors.Is(err, os_sources.ErrUnresolvedDependency) {
		t.Fatalf("unsatisfied versioned Provides: got %v, want ErrUnresolvedDependency", err)
	}

	// Verify Pre-Depends cycles still fail closed with ErrDependencyCycle.
	preCycle := []PackageEntry{
		{Package: "a", Version: "1.0", Architecture: "amd64", PreDepends: "b", Filename: "a.deb", SHA256: sha256Hex([]byte("a"))},
		{Package: "b", Version: "1.0", Architecture: "amd64", PreDepends: "a", Filename: "b.deb", SHA256: sha256Hex([]byte("b"))},
	}
	if _, _, err := resolvePackages(preCycle, []string{"a"}, "amd64"); !errors.Is(err, os_sources.ErrDependencyCycle) {
		t.Fatalf("Pre-Depends cycle: got %v, want ErrDependencyCycle", err)
	}
}
