package os_sources_arch

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"debug/elf"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// makeELF constructs a minimal ELF64 binary with the requested arch and PT_INTERP.
func makeELF(machine elf.Machine, interp string) []byte {
	// Allocate ELF64 header, PT_INTERP header, and interpreter string.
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

// TestArchSyncDBCoherentTransactionAndHandoff verifies ALPM vercmp, signed
// pacman sync DB parsing, coherent transaction resolution, zstd .pkg.tar.zst
// staging with /var/lib/pacman/local DB, Arch kernel layout, and fail-closed gates.
func TestArchSyncDBCoherentTransactionAndHandoff(t *testing.T) {
	// Verify ALPM vercmp ordering rules.
	if CompareVersion("6.12.1.arch1-1", "6.12.2.arch1-1") >= 0 || CompareVersion("1:1.0-1", "2.0-1") <= 0 {
		t.Fatal("ALPM CompareVersion failed")
	}

	// Build signed Arch sync DB and real zstd .pkg.tar.zst packages.
	ctx := t.Context()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	glibcBin := makeELF(elf.EM_X86_64, "/usr/lib64/ld-linux-x86-64.so.2")
	glibcPkg, err := BuildPkgArchive(
		"pkgname = glibc\npkgver = 2.40-1\narch = x86_64\nlicense = GPL-2.0-or-later\n",
		nil,
		map[string][]byte{"usr/lib/libc.so.6": glibcBin},
		map[string]string{"lib64": "usr/lib"},
	)
	if err != nil {
		t.Fatal(err)
	}
	bashPkg, err := BuildPkgArchive(
		"pkgname = bash\npkgver = 5.2.037-1\narch = x86_64\nlicense = GPL-3.0-or-later\n",
		[]byte("post_install() { :; }\n"),
		map[string][]byte{"usr/bin/bash": glibcBin},
		map[string]string{"usr/bin/sh": "bash"},
	)
	if err != nil {
		t.Fatal(err)
	}
	linuxPkg, err := BuildPkgArchive(
		"pkgname = linux\npkgver = 6.12.1.arch1-1\narch = x86_64\nlicense = GPL-2.0-only\n",
		nil,
		map[string][]byte{
			"usr/lib/modules/6.12.1-arch1-1/vmlinuz":               []byte("ARCH-VMLINUZ"),
			"boot/config-6.12.1-arch1-1":                           []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"),
			"usr/lib/modules/6.12.1-arch1-1/kernel/fs/s4fs.ko.zst": []byte("zst-s4fs"),
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Build and sign pacman sync DB tarball.
	syncDB, err := BuildSyncDBTar(map[string][]byte{
		"glibc-2.40-1/desc": []byte(
			"%NAME%\nglibc\n\n%VERSION%\n2.40-1\n\n%FILENAME%\nglibc-2.40-1-x86_64.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + shaHex(glibcPkg) + "\n\n%ISIZE%\n" + strconv.Itoa(len(glibcPkg)) + "\n\n%LICENSE%\nGPL-2.0-or-later\n",
		),
		"bash-5.2.037-1/desc": []byte(
			"%NAME%\nbash\n\n%VERSION%\n5.2.037-1\n\n%FILENAME%\nbash-5.2.037-1-x86_64.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + shaHex(bashPkg) + "\n\n%DEPENDS%\nglibc>=2.40\n\n%PROVIDES%\nsh\n\n%ISIZE%\n" + strconv.Itoa(len(bashPkg)) + "\n\n%LICENSE%\nGPL-3.0-or-later\n",
		),
		"linux-6.12.1.arch1-1/desc": []byte(
			"%NAME%\nlinux\n\n%VERSION%\n6.12.1.arch1-1\n\n%FILENAME%\nlinux-6.12.1.arch1-1-x86_64.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + shaHex(linuxPkg) + "\n\n%DEPENDS%\nsh\n\n%ISIZE%\n" + strconv.Itoa(len(linuxPkg)) + "\n\n%LICENSE%\nGPL-2.0-only\n",
		),
	})
	if err != nil {
		t.Fatal(err)
	}
	syncSig := ed25519.Sign(priv, syncDB)
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderArch, os_sources.ProviderArch)
	rcfg := &ResolveConfig{
		Snapshot: os_sources.RepoSnapshotPin{
			Name:     "arch-core",
			Suite:    "core",
			Revision: "2026-12-19",
			Keyring:  []os_sources.KeyringPin{{Format: "ed25519", KeyID: "arch-key-1", PublicKey: pub}},
		},
		SyncDBRaw:         syncDB,
		SyncDBSig:         syncSig,
		RequestedPackages: []string{"linux"},
	}

	// Resolve the coherent pacman transaction and verify topological install order.
	prov := NewProvider()
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel, os_sources.OutputRoleModules},
		Now:          time.Unix(1700000000, 0).UTC(),
		Config:       rcfg,
	})
	if err != nil {
		t.Fatalf("Arch Resolve failed: %v", err)
	}
	if len(plan.Packages) != 3 || plan.Packages[0].Name != "glibc" || plan.Packages[1].Name != "bash" {
		t.Fatalf("unexpected Arch transaction order: %+v", plan.Packages)
	}

	// Stage into Space UnixFS and verify Arch+SkiffOS handoff succeeds.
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
				"glibc-2.40-1-x86_64.pkg.tar.zst":         glibcPkg,
				"bash-5.2.037-1-x86_64.pkg.tar.zst":       bashPkg,
				"linux-6.12.1.arch1-1-x86_64.pkg.tar.zst": linuxPkg,
			},
			PackageSigs: map[string][]byte{
				"linux-6.12.1.arch1-1-x86_64.pkg.tar.zst": ed25519.Sign(priv, linuxPkg),
			},
		},
	})
	if err != nil {
		t.Fatalf("Arch StagePlan failed: %v", err)
	}
	boardTrust := os_sources.TrustEvidence{Provider: os_sources.ProviderSkiffOS, Verified: true, Scheme: "digest-pin"}
	all := append(outs,
		&os_sources.StagedOutput{Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleBootloader, CanSupplyBoardAdapter: true, UnixFSRootRef: "ref-boot", ManifestDigest: "dig-boot", BootProtocol: os_sources.BootProtocolBIOSBzImage, Trust: boardTrust, SandboxIsolated: true},
		&os_sources.StagedOutput{Provider: os_sources.ProviderSkiffOS, Role: os_sources.OutputRoleInitramfsInputs, CanSupplyBoardAdapter: true, UnixFSRootRef: "ref-initrd", ManifestDigest: "dig-initrd", Trust: boardTrust, SandboxIsolated: true},
	)
	if _, err := os_sources.AssembleHandoff(profile, all); err != nil {
		t.Fatalf("Arch+SkiffOS AssembleHandoff failed: %v", err)
	}

	// Fail closed on tampered sync DB signature and foreign arm64 profile.
	badSigCfg := *rcfg
	badSigCfg.SyncDBSig = append([]byte(nil), syncSig...)
	badSigCfg.SyncDBSig[0] ^= 0xff
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: &badSigCfg,
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("tampered sync DB sig: got %v, want ErrUntrustedSignature", err)
	}
	armProfile := *profile
	armProfile.Arch = os_sources.ArchARM64
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: &armProfile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot}, Config: rcfg,
	}); !errors.Is(err, os_sources.ErrArchMismatch) {
		t.Fatalf("foreign arch: got %v, want ErrArchMismatch", err)
	}
}

// TestArchVersionedSonameProvidesAndCycleBreak verifies versioned soname
// %PROVIDES% matching, already-selected provider preference, deterministic
// cycle breaking, and sandbox tar flags.
func TestArchVersionedSonameProvidesAndCycleBreak(t *testing.T) {
	// Resolve versioned sonames (libreadline.so=8-64, libncursesw.so=6-64) and unversioned sh.
	entries := []PackageEntry{
		{Name: "ncurses", Version: "6.5-3", Arch: "x86_64", SHA256: "a", Provides: []string{"libncursesw.so=6-64"}},
		{Name: "readline", Version: "8.2.013-1", Arch: "x86_64", SHA256: "b", Depends: []string{"libncursesw.so=6-64"}, Provides: []string{"libreadline.so=8-64"}},
		{Name: "bash", Version: "5.2.037-1", Arch: "x86_64", SHA256: "c", Depends: []string{"libreadline.so=8-64", "libncursesw.so=6-64"}, Provides: []string{"sh"}},
		{Name: "dash", Version: "0.5.12-1", Arch: "x86_64", SHA256: "d", Provides: []string{"sh"}},
		{Name: "app", Version: "1.0-1", Arch: "x86_64", SHA256: "e", Depends: []string{"bash", "sh"}},
	}
	ordered, _, err := resolveTransaction(entries, []string{"app"}, "x86_64")
	if err != nil {
		t.Fatalf("resolveTransaction soname provides failed: %v", err)
	}
	names := make([]string, 0, len(ordered))
	for _, e := range ordered {
		names = append(names, e.Name)
	}
	wantNames := []string{"ncurses", "readline", "bash", "app"}
	if !slices.Equal(names, wantNames) {
		t.Fatalf("soname transaction order: got %v, want %v", names, wantNames)
	}

	// Reject a mismatched soname version constraint.
	badSoname := append(slices.Clone(entries), PackageEntry{
		Name: "needs-old-rl", Version: "1.0-1", Arch: "x86_64", SHA256: "f",
		Depends: []string{"libreadline.so=7-64"},
	})
	if _, _, err := resolveTransaction(badSoname, []string{"needs-old-rl"}, "x86_64"); !errors.Is(err, os_sources.ErrUnresolvedDependency) {
		t.Fatalf("mismatched soname: got %v, want ErrUnresolvedDependency", err)
	}

	// Break a real Arch runtime cycle deterministically after draining zero-indegree roots.
	cyclic := []PackageEntry{
		{Name: "tzdata", Version: "2025a-1", Arch: "any", SHA256: "1"},
		{Name: "glibc", Version: "2.40-1", Arch: "x86_64", SHA256: "2", Depends: []string{"tzdata", "libxcrypt"}},
		{Name: "libxcrypt", Version: "4.4.38-1", Arch: "x86_64", SHA256: "3", Depends: []string{"glibc"}},
		{Name: "coreutils", Version: "9.5-1", Arch: "x86_64", SHA256: "4", Depends: []string{"glibc", "libxcrypt"}},
	}
	cycOrdered, _, err := resolveTransaction(cyclic, []string{"coreutils"}, "x86_64")
	if err != nil {
		t.Fatalf("resolveTransaction cycle failed: %v", err)
	}
	cycNames := make([]string, 0, len(cycOrdered))
	for _, e := range cycOrdered {
		cycNames = append(cycNames, e.Name)
	}
	wantCyc := []string{"tzdata", "glibc", "libxcrypt", "coreutils"}
	if !slices.Equal(cycNames, wantCyc) {
		t.Fatalf("cycle-broken order: got %v, want %v", cycNames, wantCyc)
	}

	// Verify sandbox script preserves directory symlinks and dereferences hardlinks.
	script := buildArchSandboxScript(true)
	if !strings.Contains(script, "--keep-directory-symlink") || !strings.Contains(script, "--hard-dereference") {
		t.Fatalf("sandbox script missing required tar flags: %s", script)
	}
}

// TestArchUnsignedSyncDBWithSignedPackages verifies AllowUnsignedSyncDBWithSignedPackages
// pass and fail-closed paths (flag false, missing %PGPSIG%, tampered sig, bad SHA-256).
func TestArchUnsignedSyncDBWithSignedPackages(t *testing.T) {
	// Build signed Arch packages and an unsigned sync DB carrying base64 %PGPSIG%.
	ctx := t.Context()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	elfBin := makeELF(elf.EM_X86_64, "/usr/lib64/ld-linux-x86-64.so.2")
	glibcPkg, err := BuildPkgArchive(
		"pkgname = glibc\npkgver = 2.40-1\narch = x86_64\nlicense = GPL-2.0-or-later\n",
		nil,
		map[string][]byte{"usr/lib/libc.so.6": elfBin},
		map[string]string{"lib64": "usr/lib"},
	)
	if err != nil {
		t.Fatal(err)
	}
	linuxPkg, err := BuildPkgArchive(
		"pkgname = linux\npkgver = 7.3.9.arch1-1\narch = x86_64\nlicense = GPL-2.0-only\n",
		nil,
		map[string][]byte{"usr/lib/modules/7.3.9-arch1-1/vmlinuz": []byte("VMLINUZ")},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	glibcSigB64 := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, glibcPkg))
	linuxSigB64 := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, linuxPkg))
	syncDB, err := BuildSyncDBTar(map[string][]byte{
		"glibc-2.40-1/desc": []byte(
			"%NAME%\nglibc\n\n%VERSION%\n2.40-1\n\n%FILENAME%\nglibc-2.40-1-x86_64.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + shaHex(glibcPkg) + "\n\n%PGPSIG%\n" + glibcSigB64 + "\n",
		),
		"linux-7.3.9.arch1-1/desc": []byte(
			"%NAME%\nlinux\n\n%VERSION%\n7.3.9.arch1-1\n\n%FILENAME%\nlinux-7.3.9.arch1-1-x86_64.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + shaHex(linuxPkg) + "\n\n%PGPSIG%\n" + linuxSigB64 + "\n\n%DEPENDS%\nglibc\n",
		),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Fail closed when SyncDBSig is empty and AllowUnsignedSyncDBWithSignedPackages is false.
	prov := NewProvider()
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderArch, os_sources.ProviderArch)
	snap := os_sources.RepoSnapshotPin{
		Name:     "arch-core",
		Suite:    "core",
		Revision: "2026-12-19",
		Keyring:  []os_sources.KeyringPin{{Format: "ed25519", KeyID: "arch-pkg-key", PublicKey: pub}},
	}
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel},
		Config: &ResolveConfig{
			Snapshot:          snap,
			SyncDBRaw:         syncDB,
			RequestedPackages: []string{"linux"},
		},
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("unsigned sync DB with flag false: got %v, want ErrUntrustedSignature", err)
	}

	// Fail closed when SyncDBSHA256 pin mismatches.
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Config: &ResolveConfig{
			Snapshot:                              snap,
			SyncDBRaw:                             syncDB,
			AllowUnsignedSyncDBWithSignedPackages: true,
			SyncDBSHA256:                          strings.Repeat("0", 64),
			RequestedPackages:                     []string{"glibc"},
		},
	}); !errors.Is(err, os_sources.ErrDigestMismatch) {
		t.Fatalf("bad SyncDBSHA256: got %v, want ErrDigestMismatch", err)
	}

	// Fail closed when any resolved package lacks %PGPSIG%.
	missingSigDB, err := BuildSyncDBTar(map[string][]byte{
		"glibc-2.40-1/desc": []byte(
			"%NAME%\nglibc\n\n%VERSION%\n2.40-1\n\n%FILENAME%\nglibc-2.40-1-x86_64.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + shaHex(glibcPkg) + "\n",
		),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Config: &ResolveConfig{
			Snapshot:                              snap,
			SyncDBRaw:                             missingSigDB,
			AllowUnsignedSyncDBWithSignedPackages: true,
			RequestedPackages:                     []string{"glibc"},
		},
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("missing PGPSIG: got %v, want ErrUntrustedSignature", err)
	}

	// Resolve and stage cleanly using %PGPSIG% from sync DB, checking kernelRel normalization.
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel},
		Now:          time.Unix(1700000000, 0).UTC(),
		Config: &ResolveConfig{
			Snapshot:                              snap,
			SyncDBRaw:                             syncDB,
			AllowUnsignedSyncDBWithSignedPackages: true,
			SyncDBSHA256:                          shaHex(syncDB),
			RequestedPackages:                     []string{"linux"},
		},
	})
	if err != nil {
		t.Fatalf("unsigned sync DB Resolve failed: %v", err)
	}
	if plan.Trust.Scheme != schemeArchPackageOpenPGP || !slices.Equal(plan.Trust.KeyIDs, []string{"arch-pkg-key"}) {
		t.Fatalf("unexpected trust evidence: %+v", plan.Trust)
	}
	if plan.KernelRelease != "7.3.9-arch1-1" {
		t.Fatalf("unexpected KernelRelease: got %q, want %q", plan.KernelRelease, "7.3.9-arch1-1")
	}
	if plan.Trust.MetadataDigests["pgpsig:glibc"] != glibcSigB64 || plan.Trust.MetadataDigests["pgpsig:linux"] != linuxSigB64 {
		t.Fatalf("missing pgpsig entries in MetadataDigests: %+v", plan.Trust.MetadataDigests)
	}

	// Stage using plan MetadataDigests fallback signatures, then reject a tampered signature.
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	blobs := map[string][]byte{
		"glibc-2.40-1-x86_64.pkg.tar.zst":        glibcPkg,
		"linux-7.3.9.arch1-1-x86_64.pkg.tar.zst": linuxPkg,
	}
	if _, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, Profile: profile,
		Mode:   os_sources.StageModeFixtureOnly,
		Config: &StageConfig{PackageBlobs: blobs},
	}); err != nil {
		t.Fatalf("StagePlan with PGPSIG fallback failed: %v", err)
	}
	badSig := ed25519.Sign(priv, glibcPkg)
	badSig[0] ^= 0xff
	if _, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, Profile: profile,
		Mode: os_sources.StageModeFixtureOnly,
		Config: &StageConfig{
			PackageBlobs: blobs,
			PackageSigs:  map[string][]byte{"glibc-2.40-1-x86_64.pkg.tar.zst": badSig},
		},
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("tampered package sig: got %v, want ErrUntrustedSignature", err)
	}
}
