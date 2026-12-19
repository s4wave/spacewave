package os_sources_all_test

import (
	"archive/tar"
	"bytes"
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
	os_sources_all "github.com/s4wave/spacewave/os/sources/all"
	os_sources_arch "github.com/s4wave/spacewave/os/sources/arch"
	os_sources_buildroot "github.com/s4wave/spacewave/os/sources/buildroot"
	os_sources_debian "github.com/s4wave/spacewave/os/sources/debian"
	os_sources_gentoo "github.com/s4wave/spacewave/os/sources/gentoo"
	os_sources_skiffos "github.com/s4wave/spacewave/os/sources/skiffos"
)

// shaHex returns the lowercase SHA-256 hex digest of b.
func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// buildELF constructs a minimal valid ELF64 executable for machine and PT_INTERP.
func buildELF(machine elf.Machine, interp string) []byte {
	// Populate ELF64 header fields.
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

	// Populate PT_INTERP header and copy interpreter string.
	ph := buf[ehdr : ehdr+phdr]
	binary.LittleEndian.PutUint32(ph[0:4], uint32(elf.PT_INTERP))
	binary.LittleEndian.PutUint32(ph[4:8], uint32(elf.PF_R))
	binary.LittleEndian.PutUint64(ph[8:16], ehdr+phdr)
	binary.LittleEndian.PutUint64(ph[32:40], uint64(len(ib)))
	binary.LittleEndian.PutUint64(ph[40:48], uint64(len(ib)))
	copy(buf[ehdr+phdr:], ib)
	return buf
}

// packTar builds a deterministic uncompressed tar archive.
func packTar(t *testing.T, files map[string][]byte) []byte {
	// Write regular files with fixed mtime.
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	ts := time.Unix(1700000000, 0).UTC()
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), ModTime: ts}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestAllFiveProvidersQEMUSubstitutionMatrix exercises all five system source
// providers on one fixed QEMU x86_64 Spacewave OS profile:
//  1. SkiffOS baseline (boot + kernel + modules + root)
//  2. SkiffOS boot/kernel + Debian root (with CompareOutputs diff)
//  3. SkiffOS boot + Debian root + Debian kernel/modules
//  4. SkiffOS boot + Gentoo root + Gentoo kernel/modules
//  5. SkiffOS boot + Arch root + Arch kernel/modules
func TestAllFiveProvidersQEMUSubstitutionMatrix(t *testing.T) {
	// Verify default registry contains all five providers.
	ctx := t.Context()
	reg, err := os_sources_all.NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if len(reg.Kinds()) != 5 {
		t.Fatalf("expected 5 registered providers, got %v", reg.Kinds())
	}

	// Boot an isolated Forge testbed and generate shared Ed25519 test keys.
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	amd64Glibc := buildELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")

	// 1. Stage SkiffOS full stack (board boot + source kernel/modules + base root).
	skiffOuts := stageSkiffOSFixture(t, tb, reg, amd64Glibc)
	skiffProfile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderSkiffOS, os_sources.ProviderSkiffOS)
	if _, err := os_sources.AssembleHandoff(skiffProfile, skiffOuts); err != nil {
		t.Fatalf("SkiffOS full handoff failed: %v", err)
	}
	skiffByRole := indexByRole(skiffOuts)

	// 2 & 3. Stage Debian root + kernel/modules and test both root-only and root+kernel substitution.
	debOuts := stageDebianFixture(t, tb, reg, pub, priv, amd64Glibc)
	debByRole := indexByRole(debOuts)
	debRootProfile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderDebian, os_sources.ProviderSkiffOS)
	if _, err := os_sources.AssembleHandoff(debRootProfile, []*os_sources.StagedOutput{
		debByRole[os_sources.OutputRoleBaseRoot],
		skiffByRole[os_sources.OutputRoleKernel],
		skiffByRole[os_sources.OutputRoleModules],
		skiffByRole[os_sources.OutputRoleBootloader],
		skiffByRole[os_sources.OutputRoleInitramfsInputs],
	}); err != nil {
		t.Fatalf("SkiffOS boot/kernel + Debian root handoff failed: %v", err)
	}
	comp := os_sources.CompareOutputs(skiffByRole[os_sources.OutputRoleBaseRoot], debByRole[os_sources.OutputRoleBaseRoot])
	if len(comp.AddedPackages) == 0 || !comp.OfferSwitchToSourceKernel || comp.ShowLinuxKconfig {
		t.Fatalf("unexpected SkiffOS->Debian comparison: %+v", comp)
	}
	debFullProfile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderDebian, os_sources.ProviderDebian)
	if _, err := os_sources.AssembleHandoff(debFullProfile, []*os_sources.StagedOutput{
		debByRole[os_sources.OutputRoleBaseRoot],
		debByRole[os_sources.OutputRoleKernel],
		debByRole[os_sources.OutputRoleModules],
		skiffByRole[os_sources.OutputRoleBootloader],
		skiffByRole[os_sources.OutputRoleInitramfsInputs],
	}); err != nil {
		t.Fatalf("SkiffOS boot + Debian root/kernel handoff failed: %v", err)
	}

	// 4. Stage Gentoo root + kernel/modules on the same fixed QEMU board adapter.
	gentooOuts := stageGentooFixture(t, tb, reg, pub, priv, amd64Glibc)
	gentooByRole := indexByRole(gentooOuts)
	gentooProfile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderGentoo, os_sources.ProviderGentoo)
	if _, err := os_sources.AssembleHandoff(gentooProfile, []*os_sources.StagedOutput{
		gentooByRole[os_sources.OutputRoleBaseRoot],
		gentooByRole[os_sources.OutputRoleKernel],
		gentooByRole[os_sources.OutputRoleModules],
		skiffByRole[os_sources.OutputRoleBootloader],
		skiffByRole[os_sources.OutputRoleInitramfsInputs],
	}); err != nil {
		t.Fatalf("SkiffOS boot + Gentoo root/kernel handoff failed: %v", err)
	}

	// 5. Stage Arch root + kernel/modules on the same fixed QEMU board adapter.
	archOuts := stageArchFixture(t, tb, reg, pub, priv, amd64Glibc)
	archByRole := indexByRole(archOuts)
	archProfile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderArch, os_sources.ProviderArch)
	if _, err := os_sources.AssembleHandoff(archProfile, []*os_sources.StagedOutput{
		archByRole[os_sources.OutputRoleBaseRoot],
		archByRole[os_sources.OutputRoleKernel],
		archByRole[os_sources.OutputRoleModules],
		skiffByRole[os_sources.OutputRoleBootloader],
		skiffByRole[os_sources.OutputRoleInitramfsInputs],
	}); err != nil {
		t.Fatalf("SkiffOS boot + Arch root/kernel handoff failed: %v", err)
	}
}

// indexByRole maps staged outputs by OutputRole.
func indexByRole(outs []*os_sources.StagedOutput) map[os_sources.OutputRole]*os_sources.StagedOutput {
	m := make(map[os_sources.OutputRole]*os_sources.StagedOutput, len(outs))
	for _, o := range outs {
		m[o.Role] = o
	}
	return m
}

// stageSkiffOSFixture resolves and stages a full SkiffOS QEMU x64 fixture.
func stageSkiffOSFixture(t *testing.T, tb *forge_testbed.Testbed, reg *os_sources.Registry, elfBin []byte) []*os_sources.StagedOutput {
	// Resolve SkiffOS layers with source-built s4fs + early storage drivers.
	t.Helper()
	ctx := t.Context()
	prov, err := reg.Get(os_sources.ProviderSkiffOS)
	if err != nil {
		t.Fatal(err)
	}
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderSkiffOS, os_sources.ProviderSkiffOS)
	showInfo := []byte("{\"busybox\":{\"type\":\"target\",\"version\":\"1.38.0\",\"licenses\":\"GPL-2.0\",\"dependencies\":[]}}")
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS,
		Profile:    profile,
		OwnedOutputs: []os_sources.OutputRole{
			os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel, os_sources.OutputRoleModules,
			os_sources.OutputRoleBootloader, os_sources.OutputRoleInitramfsInputs,
		},
		Config: &os_sources_skiffos.ResolveConfig{
			SkiffOSSnapshot: os_sources.RepoSnapshotPin{Name: "skiffos", Revision: "88fedcca"},
			Layers: []os_sources_skiffos.LayerSpec{{
				Name: "intel/x64", Revision: "88fedcca", IsBoardLayer: true, BootProtocol: os_sources.BootProtocolBIOSBzImage,
				BuildrootFragments: map[string][]byte{"br": []byte("BR2_x86_64=y\nBR2_TOOLCHAIN_USES_GLIBC=y\n")},
				KernelFragments:    map[string][]byte{"k": []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n")},
			}},
			Buildroot: os_sources_buildroot.ResolveConfig{
				BuildrootSnapshot: os_sources.RepoSnapshotPin{Name: "buildroot", Revision: "d5e940f5"},
				ToolchainPin:      "x86_64-buildroot-linux-gnu",
				KernelRelease:     "7.3.4-skiff",
				ShowInfoJSON:      showInfo,
				ShowInfoDigest:    shaHex(showInfo),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Stage SkiffOS archives into Space UnixFS.
	rootTar := packTar(t, map[string][]byte{"workload": elfBin, "bin/busybox": elfBin})
	kernTar := packTar(t, map[string][]byte{"boot/bzImage": []byte("SKIFF-BZIMAGE")})
	modTar := packTar(t, map[string][]byte{"lib/modules/7.3.4-skiff/kernel/fs/s4fs.ko": []byte("s4fs")})
	bootTar := packTar(t, map[string][]byte{"boot/extlinux.conf": []byte("DEFAULT sw\n")})
	initrdTar := packTar(t, map[string][]byte{"initramfs.cpio": []byte("initrd")})
	outs, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, Profile: profile, Mode: os_sources.StageModeFixtureOnly,
		Config: &os_sources_skiffos.StageConfig{
			Buildroot: os_sources_buildroot.StageConfig{
				RoleArchives: map[os_sources.OutputRole][]byte{
					os_sources.OutputRoleBaseRoot: rootTar, os_sources.OutputRoleKernel: kernTar,
					os_sources.OutputRoleModules: modTar, os_sources.OutputRoleBootloader: bootTar,
					os_sources.OutputRoleInitramfsInputs: initrdTar,
				},
				RoleArchiveDigests: map[os_sources.OutputRole]string{
					os_sources.OutputRoleBaseRoot: shaHex(rootTar), os_sources.OutputRoleKernel: shaHex(kernTar),
					os_sources.OutputRoleModules: shaHex(modTar), os_sources.OutputRoleBootloader: shaHex(bootTar),
					os_sources.OutputRoleInitramfsInputs: shaHex(initrdTar),
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return outs
}

// stageDebianFixture resolves and stages a signed Debian root + kernel fixture.
func stageDebianFixture(t *testing.T, tb *forge_testbed.Testbed, reg *os_sources.Registry, pub ed25519.PublicKey, priv ed25519.PrivateKey, elfBin []byte) []*os_sources.StagedOutput {
	// Look up the Debian provider from the default registry.
	t.Helper()
	ctx := t.Context()
	prov, err := reg.Get(os_sources.ProviderDebian)
	if err != nil {
		t.Fatal(err)
	}

	// Build signed Debian .deb fixture and InRelease.
	deb, err := os_sources_debian.BuildDebArchive(
		"Package: linux-image-6.12.0-deb\nVersion: 6.12.0-1\nArchitecture: amd64\nDescription: deb\n",
		nil,
		map[string][]byte{
			"usr/bin/dash":                             elfBin,
			"boot/vmlinuz-6.12.0-deb":                  []byte("DEB-VMLINUZ"),
			"boot/config-6.12.0-deb":                   []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"),
			"lib/modules/6.12.0-deb/kernel/fs/s4fs.ko": []byte("s4fs"),
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	pkgs := []byte("Package: linux-image-6.12.0-deb\nVersion: 6.12.0-1\nArchitecture: amd64\nFilename: pool/main/linux.deb\nSize: " + strconv.Itoa(len(deb)) + "\nSHA256: " + shaHex(deb) + "\nLicense: GPL-2.0\n")
	rel := []byte("Suite: bookworm\nArchitectures: amd64\nComponents: main\nSHA256:\n " + shaHex(pkgs) + " " + strconv.Itoa(len(pkgs)) + " main/binary-amd64/Packages\n")
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderDebian, os_sources.ProviderDebian)

	// Resolve and stage Debian outputs into Space UnixFS.
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel, os_sources.OutputRoleModules},
		Config: &os_sources_debian.ResolveConfig{
			Snapshot:          os_sources.RepoSnapshotPin{Name: "deb", Suite: "bookworm", Keyring: []os_sources.KeyringPin{{Format: "ed25519", KeyID: "k1", PublicKey: pub}}},
			InRelease:         os_sources.SignEd25519Envelope(rel, priv),
			PackagesIndexPath: "main/binary-amd64/Packages",
			PackagesIndexRaw:  pkgs,
			RequestedPackages: []string{"linux-image-6.12.0-deb"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	outs, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, Profile: profile, Mode: os_sources.StageModeFixtureOnly,
		Config: &os_sources_debian.StageConfig{DebBlobs: map[string][]byte{"pool/main/linux.deb": deb}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return outs
}

// stageGentooFixture resolves and stages a signed Gentoo root + kernel fixture.
func stageGentooFixture(t *testing.T, tb *forge_testbed.Testbed, reg *os_sources.Registry, pub ed25519.PublicKey, priv ed25519.PrivateKey, elfBin []byte) []*os_sources.StagedOutput {
	// Build signed Gentoo GPKG and binhost Packages index.
	t.Helper()
	ctx := t.Context()
	prov, err := reg.Get(os_sources.ProviderGentoo)
	if err != nil {
		t.Fatal(err)
	}
	gpkg, err := os_sources_gentoo.BuildGPKGArchive(
		"gentoo-kernel-bin-6.12.0",
		map[string][]byte{"CHOST": []byte("x86_64-pc-linux-gnu\n")},
		map[string][]byte{
			"usr/bin/sh":                                  elfBin,
			"boot/vmlinuz-6.12.0-gentoo":                  []byte("GENTOO-VMLINUZ"),
			"boot/config-6.12.0-gentoo":                   []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"),
			"lib/modules/6.12.0-gentoo/kernel/fs/s4fs.ko": []byte("s4fs"),
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	idx := []byte("ARCH: amd64\n\nCPV: sys-kernel/gentoo-kernel-bin-6.12.0\nCHOST: x86_64-pc-linux-gnu\nPATH: kern.gpkg.tar\nSHA256: " + shaHex(gpkg) + "\nLICENSE: GPL-2\n")
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderGentoo, os_sources.ProviderGentoo)

	// Resolve and stage Gentoo outputs into Space UnixFS.
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel, os_sources.OutputRoleModules},
		Config: &os_sources_gentoo.ResolveConfig{
			Snapshot:         os_sources.RepoSnapshotPin{Name: "gentoo", Keyring: []os_sources.KeyringPin{{Format: "ed25519", KeyID: "k1", PublicKey: pub}}},
			ProfilePath:      "default/linux/amd64/23.0",
			CHOST:            "x86_64-pc-linux-gnu",
			PackagesIndexRaw: idx,
			PackagesIndexSig: ed25519.Sign(priv, idx),
			RequestedAtoms:   []string{"sys-kernel/gentoo-kernel-bin"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	outs, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, Profile: profile, Mode: os_sources.StageModeFixtureOnly,
		Config: &os_sources_gentoo.StageConfig{PackageBlobs: map[string][]byte{"kern.gpkg.tar": gpkg}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return outs
}

// stageArchFixture resolves and stages a signed Arch root + kernel fixture.
func stageArchFixture(t *testing.T, tb *forge_testbed.Testbed, reg *os_sources.Registry, pub ed25519.PublicKey, priv ed25519.PrivateKey, elfBin []byte) []*os_sources.StagedOutput {
	// Build signed Arch pacman sync DB and .pkg.tar.zst package.
	t.Helper()
	ctx := t.Context()
	prov, err := reg.Get(os_sources.ProviderArch)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := os_sources_arch.BuildPkgArchive(
		"pkgname = linux\npkgver = 6.12.1.arch1-1\narch = x86_64\n",
		nil,
		map[string][]byte{
			"usr/bin/bash":                                         elfBin,
			"usr/lib/modules/6.12.1-arch1-1/vmlinuz":               []byte("ARCH-VMLINUZ"),
			"boot/config-6.12.1-arch1-1":                           []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"),
			"usr/lib/modules/6.12.1-arch1-1/kernel/fs/s4fs.ko.zst": []byte("s4fs"),
		},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	db, err := os_sources_arch.BuildSyncDBTar(map[string][]byte{
		"linux-6.12.1.arch1-1/desc": []byte("%NAME%\nlinux\n\n%VERSION%\n6.12.1.arch1-1\n\n%FILENAME%\nlinux.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" + shaHex(pkg) + "\n\n%LICENSE%\nGPL-2.0\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderArch, os_sources.ProviderArch)

	// Resolve and stage Arch outputs into Space UnixFS.
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS, Profile: profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot, os_sources.OutputRoleKernel, os_sources.OutputRoleModules},
		Config: &os_sources_arch.ResolveConfig{
			Snapshot:          os_sources.RepoSnapshotPin{Name: "arch", Keyring: []os_sources.KeyringPin{{Format: "ed25519", KeyID: "k1", PublicKey: pub}}},
			SyncDBRaw:         db,
			SyncDBSig:         ed25519.Sign(priv, db),
			RequestedPackages: []string{"linux"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	outs, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine: tb.Engine, WorldState: tb.WorldState, Profile: profile, Mode: os_sources.StageModeFixtureOnly,
		Config: &os_sources_arch.StageConfig{PackageBlobs: map[string][]byte{"linux.pkg.tar.zst": pkg}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return outs
}

// TestAllProvidersFailClosedWithoutSandboxRunner verifies that in default
// production mode (StageModeSandbox), all five providers fail closed when
// SandboxRunner or ToolRoot is absent rather than silently falling back.
func TestAllProvidersFailClosedWithoutSandboxRunner(t *testing.T) {
	// Boot an isolated World and prepare default production StageContext (no runner).
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderDebian, os_sources.ProviderSkiffOS)
	prodCtx := func(cfg any) *os_sources.StageContext {
		return &os_sources.StageContext{
			Engine: tb.Engine, WorldState: tb.WorldState, Profile: profile, Config: cfg,
		}
	}

	// Build minimal valid LockedPlans for each provider and verify StagePlan fails closed.
	makePlan := func(p os_sources.ProviderKind) *os_sources.LockedPlan {
		lp := &os_sources.LockedPlan{
			Provider:     p,
			EntryLevel:   os_sources.EntryLevelSpacewaveOS,
			TargetArch:   os_sources.ArchAMD64,
			TargetABI:    os_sources.ABIGlibc,
			OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
			Trust:        os_sources.TrustEvidence{Provider: p, Verified: true, Scheme: "ed25519"},
		}
		lp.PlanDigest = lp.ComputeDigest()
		return lp
	}
	cases := []struct {
		name string
		prov os_sources.Provider
		cfg  any
	}{
		{"debian", os_sources_debian.NewProvider(), &os_sources_debian.StageConfig{}},
		{"buildroot", os_sources_buildroot.NewProvider(), &os_sources_buildroot.StageConfig{}},
		{"skiffos", os_sources_skiffos.NewProvider(), &os_sources_skiffos.StageConfig{}},
		{"gentoo", os_sources_gentoo.NewProvider(), &os_sources_gentoo.StageConfig{}},
		{"arch", os_sources_arch.NewProvider(), &os_sources_arch.StageConfig{}},
	}
	for _, tc := range cases {
		if _, err := tc.prov.StagePlan(ctx, makePlan(tc.prov.Kind()), prodCtx(tc.cfg)); !errors.Is(err, os_sources.ErrSandboxFailed) {
			t.Fatalf("provider %s production StagePlan without runner: got %v, want ErrSandboxFailed", tc.name, err)
		}
	}
}
